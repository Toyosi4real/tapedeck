from __future__ import annotations

import json
import os
import subprocess
import tempfile
import urllib.error
import urllib.request
from typing import Any, Mapping, Sequence

MODES = ("auto", "replay", "record", "pass")
SCENARIOS = ("rate-limit", "overloaded", "outage", "slow-start", "stalled-stream", "cut-stream", "bad-day")

# The proxy is on this computer, so proxy settings meant for the internet must not apply.
_opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))


class TapedeckError(Exception):
    pass


def default_mode(env: Mapping[str, str] = os.environ) -> str:
    """`$TAPEDECK_MODE` if set, otherwise `replay` in CI and `auto` elsewhere."""
    # Some tools set CI=false or CI=0 on a developer's machine, and that is not a CI run.
    in_ci = env.get("CI", "").lower() not in ("", "0", "false")
    mode = env.get("TAPEDECK_MODE") or ("replay" if in_ci else "auto")
    if mode not in MODES:
        raise TapedeckError(f"TAPEDECK_MODE is {mode!r}. Use auto, replay, record or pass.")
    return mode


def fault_plan(faults: "str | Mapping[str, Any]", seed: int | None = None, env: Mapping[str, str] = os.environ) -> dict[str, Any]:
    """The plan to send to the proxy. `$TAPEDECK_SEED` is used when the test did not choose a seed."""
    plan = {"scenario": faults} if isinstance(faults, str) else dict(faults)
    if seed is not None:
        plan["seed"] = seed
    if "seed" not in plan and env.get("TAPEDECK_SEED"):
        try:
            plan["seed"] = int(env["TAPEDECK_SEED"])
        except ValueError:
            raise TapedeckError(f"TAPEDECK_SEED is {env['TAPEDECK_SEED']!r}. Use a whole number from 0 up.") from None
    return plan


class Session:
    """One use of a tape, usually by one test."""

    def __init__(self, deck: "Tapedeck", tape: str, mode: str, faults: "str | Mapping[str, Any] | None" = None, seed: int | None = None) -> None:
        self.tape = tape
        self.mode = mode
        self._deck = deck
        body: dict[str, Any] = {"tape": tape, "mode": mode}
        if faults:
            body["faults"] = fault_plan(faults, seed)
        answer = deck._post("sessions", body)
        self._id = answer["id"]
        self._urls = answer["urls"]
        #: The faults of this session and the seed that decides them, or None.
        self.faults: dict[str, Any] | None = answer.get("faults")

    def url(self, provider: str) -> str:
        """Address to give the provider's library, as in `Anthropic(base_url=tape.url("anthropic"))`."""
        try:
            url = self._urls[provider]
        except KeyError:
            raise TapedeckError(f"Tapedeck has no provider called {provider!r}. It knows {', '.join(sorted(self._urls))}.") from None
        return url + "/v1" if provider == "openai" else url

    def resilience(self) -> dict[str, Any]:
        """How the app has coped with the faults so far: what was injected, and whether it retried, waited or gave up."""
        return self._deck._get(f"sessions/{self._id}/faults")

    def finish(self, ok: bool) -> dict[str, Any]:
        """End the session. In record mode the new tape is only saved when `ok` is true."""
        return self._deck._post(f"sessions/{self._id}/finish", {"ok": ok})

    def __enter__(self) -> "Session":
        return self

    def __exit__(self, kind: object, *_: object) -> None:
        """Ends the session. If the block failed, a new recording is thrown away and the old tape stays."""
        try:
            self.finish(kind is None)
        except TapedeckError:
            if kind is None:  # otherwise the first error matters more
                raise


class Tapedeck:
    """Runs the proxy on a free port. It stops by itself if this program ends.

    `prices` is a JSON file with the prices of more models, which a spending limit needs for
    every model it is to let through. `speed` replays streams with their recorded timing: 1 is as
    recorded, and 0, the default, does not wait.
    """

    def __init__(self, tapes: str = "tapes", *, budget_usd: float | None = None, ignore: Sequence[str] = (), upstreams: Mapping[str, str] | None = None, prices: str | None = None, speed: float | None = None, binary: str | None = None) -> None:
        binary = binary or os.environ.get("TAPEDECK_BIN") or "tapedeck"
        args = [binary, "--child", "--port", "0", "--tapes", tapes]
        if budget_usd is not None:
            args += ["--budget", str(budget_usd)]
        if prices:
            args += ["--prices", prices]
        if speed is not None:
            args += ["--speed", str(speed)]
        for field in ignore:
            args += ["--ignore", field]
        for name, url in (upstreams or {}).items():
            args += ["--upstream", f"{name}={url}"]
        # A file, not a pipe: nobody reads it while the proxy runs, and a full pipe would block it.
        self._errors = tempfile.TemporaryFile()
        try:
            self._process = subprocess.Popen(args, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=self._errors)
        except FileNotFoundError:
            self._errors.close()
            raise TapedeckError(f"Could not find the Tapedeck proxy at {binary!r}. Build it, then set TAPEDECK_BIN to its path.") from None
        except OSError as error:  # a folder, or a file that is not a program
            self._errors.close()
            raise TapedeckError(f"Could not start the Tapedeck proxy at {binary!r}: {error.strerror}. TAPEDECK_BIN needs the path of the program itself.") from None
        assert self._process.stdout is not None
        line = self._process.stdout.readline()
        if not line:
            self._process.wait()
            self._errors.seek(0)
            message = self._errors.read().decode(errors="replace").strip()
            self.close()
            raise TapedeckError(message or "The Tapedeck proxy did not start")
        try:
            self.url: str = json.loads(line)["url"]
        except (ValueError, KeyError, TypeError):
            self.close()
            raise TapedeckError(f"{binary!r} is not the Tapedeck proxy. It printed {line.decode(errors='replace').strip()!r}") from None

    def _get(self, path: str) -> Any:
        return self._send(urllib.request.Request(f"{self.url}/_tapedeck/{path}"))

    def _post(self, path: str, body: Mapping[str, Any]) -> Any:
        return self._send(urllib.request.Request(f"{self.url}/_tapedeck/{path}", json.dumps(body).encode(), {"Content-Type": "application/json"}))

    def _send(self, request: urllib.request.Request) -> Any:
        try:
            with _opener.open(request, timeout=30) as response:
                return json.load(response)
        except urllib.error.HTTPError as error:
            with error:
                try:
                    message = json.load(error)["error"]["message"]
                except (ValueError, KeyError, TypeError):
                    message = f"Tapedeck answered with HTTP {error.code}"
            raise TapedeckError(message) from None
        except OSError as error:
            raise TapedeckError(f"The Tapedeck proxy at {self.url} is not answering. It may have stopped. ({error})") from None

    def session(self, tape: str, mode: str | None = None, faults: "str | Mapping[str, Any] | None" = None, seed: int | None = None) -> Session:
        """Open a tape. `faults` makes replayed calls fail the way providers do: the name of a scenario, or a plan with rules."""
        return Session(self, tape, mode or default_mode(), faults, seed)

    def close(self) -> None:
        for pipe in (self._process.stdin, self._process.stdout):
            if pipe:
                pipe.close()
        try:
            self._process.wait(timeout=5)
        except subprocess.TimeoutExpired:
            self._process.kill()
            self._process.wait()
        self._errors.close()

    def __enter__(self) -> "Tapedeck":
        return self

    def __exit__(self, *_: object) -> None:
        self.close()
