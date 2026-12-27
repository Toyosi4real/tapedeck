from __future__ import annotations

import json
import os
import subprocess
import tempfile
import urllib.error
import urllib.request
from typing import Any, Mapping, Sequence

MODES = ("auto", "replay", "record", "pass")

# The proxy is on this computer, so proxy settings meant for the internet must not apply.
_opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))


class TapedeckError(Exception):
    pass


def default_mode(env: Mapping[str, str] = os.environ) -> str:
    """`$TAPEDECK_MODE` if set, otherwise `replay` in CI and `auto` elsewhere."""
    mode = env.get("TAPEDECK_MODE") or ("replay" if env.get("CI") else "auto")
    if mode not in MODES:
        raise TapedeckError(f"TAPEDECK_MODE is {mode!r}. Use auto, replay, record or pass.")
    return mode


class Session:
    """One use of a tape, usually by one test."""

    def __init__(self, deck: "Tapedeck", tape: str, mode: str) -> None:
        self.tape = tape
        self.mode = mode
        self._deck = deck
        answer = deck._post("sessions", {"tape": tape, "mode": mode})
        self._id = answer["id"]
        self._urls = answer["urls"]

    def url(self, provider: str) -> str:
        """Address to give the provider's library, as in `Anthropic(base_url=tape.url("anthropic"))`."""
        try:
            url = self._urls[provider]
        except KeyError:
            raise TapedeckError(f"Tapedeck has no provider called {provider!r}. It knows {', '.join(sorted(self._urls))}.") from None
        return url + "/v1" if provider == "openai" else url

    def finish(self, ok: bool) -> dict[str, int]:
        """End the session. In record mode the new tape is only saved when `ok` is true."""
        return self._deck._post(f"sessions/{self._id}/finish", {"ok": ok})


class Tapedeck:
    """Runs the proxy on a free port. It stops by itself if this program ends."""

    def __init__(self, tapes: str = "tapes", *, budget_usd: float | None = None, ignore: Sequence[str] = (), upstreams: Mapping[str, str] | None = None, binary: str | None = None) -> None:
        binary = binary or os.environ.get("TAPEDECK_BIN") or "tapedeck"
        args = [binary, "--child", "--port", "0", "--tapes", tapes]
        if budget_usd is not None:
            args += ["--budget", str(budget_usd)]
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
        assert self._process.stdout is not None
        line = self._process.stdout.readline()
        if not line:
            self._process.wait()
            self._errors.seek(0)
            message = self._errors.read().decode(errors="replace").strip()
            self.close()
            raise TapedeckError(message or "The Tapedeck proxy did not start")
        self.url: str = json.loads(line)["url"]

    def _post(self, path: str, body: Mapping[str, Any]) -> Any:
        request = urllib.request.Request(f"{self.url}/_tapedeck/{path}", json.dumps(body).encode(), {"Content-Type": "application/json"})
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

    def session(self, tape: str, mode: str | None = None) -> Session:
        return Session(self, tape, mode or default_mode())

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
