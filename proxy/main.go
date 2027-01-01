// Tapedeck records calls to AI models and plays them back.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Toyosi4real/tapedeck/proxy/internal/fault"
	"github.com/Toyosi4real/tapedeck/proxy/internal/meter"
	"github.com/Toyosi4real/tapedeck/proxy/internal/server"
	"github.com/Toyosi4real/tapedeck/proxy/internal/tape"
	"github.com/Toyosi4real/tapedeck/proxy/internal/ui"
)

type list []string

func (l *list) String() string     { return strings.Join(*l, ",") }
func (l *list) Set(s string) error { *l = append(*l, s); return nil }

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "tapedeck:", err)
		os.Exit(1)
	}
}

// checkPlace catches a port or a folder that cannot work, which would otherwise come out as a
// message from the operating system about a file the user never named.
func checkPlace(port int, dir string) error {
	if port < 0 || port > 65535 {
		return fmt.Errorf("--port needs a number from 1 to 65535, or 0 for any free one, not %d", port)
	}
	if info, err := os.Stat(dir); err == nil && !info.IsDir() {
		return fmt.Errorf("--tapes needs a folder, and %s is a file", dir)
	}
	return nil
}

var providerName = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// readUpstreams adds the providers the user named to the two that are built in.
func readUpstreams(own []string) (map[string]*url.URL, error) {
	upstreams := map[string]*url.URL{}
	for _, u := range append([]string{"anthropic=https://api.anthropic.com", "openai=https://api.openai.com"}, own...) {
		key, address, _ := strings.Cut(u, "=")
		parsed, err := url.Parse(address)
		if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
			return nil, fmt.Errorf("--upstream needs name=url, such as local=http://localhost:8000, not %q", u)
		}
		if !providerName.MatchString(key) {
			return nil, fmt.Errorf("--upstream needs name=url, and %q cannot be a name. Use small letters, digits and -, and start with a letter", key)
		}
		// Sessions are reached at /s, and the files of the dashboard at /assets.
		if key == "s" || key == "assets" {
			return nil, fmt.Errorf("--upstream cannot use the name %q, which Tapedeck needs itself. Choose another", key)
		}
		upstreams[key] = parsed
	}
	return upstreams, nil
}

func run() error {
	port := flag.Int("port", 4141, "port on this computer, or 0 for any free one")
	dir := flag.String("tapes", "tapes", "folder that holds the tapes")
	name := flag.String("tape", "default", "tape for apps that do not open a session")
	modeName := flag.String("mode", "auto", "auto, replay, record or pass")
	limit := flag.Float64("budget", 0, "most to spend in dollars before calls are refused (0 means no limit)")
	speed := flag.Float64("speed", 0, "replay speed: 1 is as recorded, 0 is without waiting")
	prices := flag.String("prices", "", "JSON file with more model prices")
	faults := flag.String("faults", "", "make replayed calls fail as providers do: "+strings.Join(fault.Scenarios, ", "))
	seed := flag.Int64("seed", -1, "number that decides the faults, so a run can be repeated exactly")
	child := flag.Bool("child", false, "print the address as JSON, and stop when standard input closes")
	var ignore, upstream list
	flag.Var(&ignore, "ignore", "body field to ignore when matching, such as metadata.user_id (repeatable)")
	flag.Var(&upstream, "upstream", "provider as name=url (repeatable)")
	flag.Parse()

	if flag.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q: options start with --, such as --mode replay", flag.Arg(0))
	}
	mode, err := server.ParseMode(*modeName)
	if err != nil {
		return err
	}
	if *limit < 0 || *speed < 0 {
		return errors.New("--budget and --speed cannot be negative")
	}
	// NaN compares false with everything, so it would pass as "no limit" without a word.
	if math.IsNaN(*limit) || math.IsInf(*limit, 0) || math.IsNaN(*speed) || math.IsInf(*speed, 0) {
		return errors.New("--budget and --speed need ordinary numbers, not NaN or Inf")
	}
	if err := checkPlace(*port, *dir); err != nil {
		return err
	}
	upstreams, err := readUpstreams(upstream)
	if err != nil {
		return err
	}
	priceList, err := meter.LoadPrices(*prices)
	if err != nil {
		return err
	}
	if *seed < -1 || (*seed >= 0 && *faults == "") {
		return errors.New("--seed needs a number from 0 up, together with --faults")
	}
	var chosen *int64
	if *seed >= 0 {
		chosen = seed
	}
	plan, err := fault.Named(*faults, chosen)
	if err != nil {
		return err
	}
	if plan != nil && (mode == server.Record || mode == server.Pass) {
		return fmt.Errorf("--faults only changes calls that are replayed, and %s mode replays none. Use auto or replay", mode)
	}
	srv, err := server.New(server.Config{
		Library: tape.NewLibrary(*dir), Matcher: tape.Matcher{Ignore: ignore}, Prices: priceList, Budget: meter.NewBudget(*limit),
		Upstreams: upstreams, Mode: mode, Tape: *name, Speed: *speed, Faults: plan, UI: ui.Files(),
	})
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", *port))
	if errors.Is(err, syscall.EADDRINUSE) {
		return fmt.Errorf("port %d is already in use, perhaps by another Tapedeck. Choose another with --port, or 0 for any free one", *port)
	}
	if err != nil {
		return err
	}
	address := "http://" + listener.Addr().String()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *child {
		_ = json.NewEncoder(os.Stdout).Encode(map[string]string{"url": address})
		go func() { // the program that started us has ended, however it ended
			_, _ = io.Copy(io.Discard, os.Stdin)
			stop()
		}()
	} else {
		fmt.Printf("Tapedeck is running at %s (%s mode, tapes in %s)\n\n  ANTHROPIC_BASE_URL=%s/anthropic\n  OPENAI_BASE_URL=%s/openai/v1\n", address, mode, *dir, address, address)
		for _, name := range slices.Sorted(maps.Keys(upstreams)) {
			if name != "anthropic" && name != "openai" { // no library reads a variable for these
				fmt.Printf("  %s is at %s/%s\n", name, address, name)
			}
		}
		fmt.Println()
		if plan != nil {
			fmt.Printf("Replayed calls get faults: %s, seed %d. Nothing is sent to a provider for them.\n\n", plan.Scenario, plan.Seed)
		}
	}
	h := &http.Server{Handler: srv, ReadHeaderTimeout: 10 * time.Second}
	done := make(chan error, 1)
	go func() { done <- h.Serve(listener) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	srv.EndEvents()
	grace, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if h.Shutdown(grace) != nil {
		_ = h.Close() // unfinished streams
	}
	return srv.Close()
}
