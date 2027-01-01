from __future__ import annotations

import json
import threading
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import pytest

from tapedeck import Tapedeck, TapedeckError, default_mode
from tapedeck._client import fault_plan
from tapedeck.plugin import _tape_name

BINARY = str(Path(__file__).parents[2] / "bin" / "tapedeck")


class Provider(ThreadingHTTPServer):
    calls = 0


class Handler(BaseHTTPRequestHandler):
    def do_POST(self) -> None:
        self.rfile.read(int(self.headers["Content-Length"]))
        self.server.calls += 1
        body = json.dumps({"answer": self.server.calls}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *_: object) -> None:
        pass


@pytest.fixture
def provider():
    server = Provider(("127.0.0.1", 0), Handler)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    yield server
    server.shutdown()
    server.server_close()


@pytest.fixture
def project(pytester: pytest.Pytester, provider: Provider, monkeypatch: pytest.MonkeyPatch):
    monkeypatch.setenv("TAPEDECK_BIN", BINARY)
    # These tests rewrite one file several times a second, which Python's bytecode cache can miss.
    monkeypatch.setenv("PYTHONDONTWRITEBYTECODE", "1")
    monkeypatch.setenv("PYTHONPATH", str(Path(__file__).parents[1] / "src"))
    monkeypatch.delenv("CI", raising=False)
    monkeypatch.delenv("TAPEDECK_MODE", raising=False)
    pytester.makeini(f"[pytest]\ntapedeck_upstreams = anthropic=http://127.0.0.1:{provider.server_port}\n")
    pytester.makeconftest(
        """
        import json, urllib.request, pytest

        @pytest.fixture
        def ask(tape):
            def ask(text="hi"):
                request = urllib.request.Request(tape.url("anthropic") + "/v1/messages", json.dumps({"text": text}).encode())
                with urllib.request.urlopen(request) as response:
                    return json.load(response)["answer"]
            return ask
        """
    )

    def run(code: str, *args: str) -> pytest.RunResult:
        pytester.makepyfile(test_app=code)
        return pytester.runpytest_subprocess("-p", "tapedeck.plugin", *args)

    return run


def test_records_once_then_replays(project, provider, pytester):
    code = "def test_a(ask): assert ask() == 1\ndef test_b(ask): assert ask() == 2"
    project(code).assert_outcomes(passed=2)
    project(code, "--tapedeck-mode=replay").assert_outcomes(passed=2)
    assert provider.calls == 2
    assert sorted(p.name for p in pytester.path.joinpath("tapes/test_app").iterdir()) == ["test_a.tape.json", "test_b.tape.json"]


def test_ci_never_calls_out(project, provider, monkeypatch):
    monkeypatch.setenv("CI", "true")
    result = project("def test_a(ask): ask()")
    result.assert_outcomes(failed=1)
    assert provider.calls == 0


def test_a_failed_test_keeps_the_old_tape(project, provider):
    project("def test_a(ask): assert ask() == 1").assert_outcomes(passed=1)
    project("def test_a(ask): assert ask() == 'never'", "--tapedeck-mode=record").assert_outcomes(failed=1)
    assert provider.calls == 2
    project("def test_a(ask): assert ask() == 1").assert_outcomes(passed=1)
    project("def test_a(ask): assert ask() == 3", "--tapedeck-mode=record").assert_outcomes(passed=1)
    project("def test_a(ask): assert ask() == 3").assert_outcomes(passed=1)


def test_a_test_that_did_not_get_to_its_end_keeps_the_old_tape(project, provider):
    project("def test_a(ask): assert [ask('one'), ask('two')] == [1, 2]").assert_outcomes(passed=1)
    # Neither is a failure to pytest, but both stop part way with half a recording.
    project("import pytest\ndef test_a(ask):\n    ask('one')\n    pytest.skip('not today')", "--tapedeck-mode=record").assert_outcomes(skipped=1)
    project("import pytest\n@pytest.mark.xfail\ndef test_a(ask):\n    assert ask('one') == 'never'", "--tapedeck-mode=record").assert_outcomes(xfailed=1)
    project("def test_a(ask): assert [ask('one'), ask('two')] == [1, 2]", "--tapedeck-mode=replay").assert_outcomes(passed=1)
    assert provider.calls == 4


def test_a_test_that_passes_when_it_is_run_again_keeps_its_recording(project, provider, pytester):
    conftest = pytester.path / "conftest.py"
    conftest.write_text(
        conftest.read_text()
        + """
from _pytest.runner import runtestprotocol

def pytest_runtest_protocol(item, nextitem):
    # What plugins such as pytest-rerunfailures do.
    for _ in range(2):
        item._initrequest()
        reports = runtestprotocol(item, nextitem=nextitem, log=False)
        if not any(r.failed for r in reports):
            break
    for report in reports:
        item.ihook.pytest_runtest_logreport(report=report)
    return True
"""
    )
    project("def test_a(ask): assert ask() == 2", "--tapedeck-mode=record").assert_outcomes(passed=1)
    project("def test_a(ask): assert ask() == 2", "--tapedeck-mode=replay").assert_outcomes(passed=1)
    assert provider.calls == 2


def test_tests_can_share_a_named_tape(project, provider):
    project(
        """
        import pytest

        @pytest.mark.tape("shared/greeting")
        @pytest.mark.parametrize("n", [1, 2])
        def test_a(ask, n): assert ask() == 1
        """
    ).assert_outcomes(passed=2)
    assert provider.calls == 1


def test_a_test_can_insist_that_every_recording_is_used(project, provider):
    marked = "import pytest\n@pytest.mark.tape('shared/pair', all_used=True)\n"
    project(marked + "def test_a(ask): assert [ask('one'), ask('two')] == [1, 2]").assert_outcomes(passed=1)
    project(marked + "def test_a(ask): assert [ask('one'), ask('two')] == [1, 2]", "--tapedeck-mode=replay").assert_outcomes(passed=1)
    result = project(marked + "def test_a(ask): assert ask('one') == 1", "--tapedeck-mode=replay")
    result.assert_outcomes(passed=1, errors=1)
    result.stdout.fnmatch_lines(["*1 recorded call was never made. Record tape 'shared/pair' again if that is intended.*"])
    # A test that fails for its own reasons is not blamed for the tape as well.
    project(marked + "def test_a(ask): assert ask('one') == 5", "--tapedeck-mode=replay").assert_outcomes(failed=1)
    assert provider.calls == 2


@pytest.mark.parametrize(
    "setting, message",
    [
        ("tapedeck_upstreams = anthropic", "tapedeck_upstreams needs name=url on each line, not 'anthropic'"),
        ("tapedeck_budget = five", "tapedeck_budget needs a number of dollars, not 'five'"),
        ("tapedeck_speed = fast", "tapedeck_speed needs a number, such as 1 for as recorded, not 'fast'"),
        ("tapedeck_speed = -1", "--budget and --speed cannot be negative"),
    ],
)
def test_settings_with_mistakes_are_explained(project, provider, pytester, setting, message):
    pytester.makeini(f"[pytest]\n{setting}\n")
    result = project("def test_a(tape): pass")
    result.assert_outcomes(errors=1)
    result.stdout.fnmatch_lines([f"*{message}*"])
    assert provider.calls == 0


def test_a_spending_limit_can_be_given_the_prices_of_more_models(project, provider, pytester):
    code = """
import json, urllib.error, urllib.request

def test_a(tape):
    body = json.dumps({"model": "my-model", "max_tokens": 10}).encode()
    try:
        urllib.request.urlopen(urllib.request.Request(tape.url("anthropic") + "/v1/messages", body))
    except urllib.error.HTTPError as error:
        raise AssertionError(json.load(error)["error"]["message"]) from None
"""
    ini = f"[pytest]\ntapedeck_upstreams = anthropic=http://127.0.0.1:{provider.server_port}\ntapedeck_budget = 1\n"
    pytester.makeini(ini)
    refused = project(code)
    refused.assert_outcomes(failed=1)
    refused.stdout.fnmatch_lines(['*the price of "my-model" is not known*'])
    pytester.makeini(ini + "tapedeck_prices = prices.json\n")
    missing = project(code)
    missing.assert_outcomes(errors=1)
    missing.stdout.fnmatch_lines(["*tapedeck_prices names a file that does not exist: *prices.json*"])
    pytester.path.joinpath("prices.json").write_text('{"my-model": {"input": 1, "ouput": 2}}')
    project(code).stdout.fnmatch_lines(['*unknown field "ouput"*'])
    assert provider.calls == 0
    pytester.path.joinpath("prices.json").write_text('{"my-model": {"input": 1, "output": 2}}')
    project(code).assert_outcomes(passed=1)
    assert provider.calls == 1


def test_streams_can_be_replayed_at_the_speed_they_were_recorded(project, provider, pytester):
    code = "import time\ndef test_a(ask):\n    started = time.monotonic()\n    assert ask() == 1\n    assert {}"
    project(code.format("True")).assert_outcomes(passed=1)
    file = pytester.path / "tapes/test_app/test_a.tape.json"
    recording = json.loads(file.read_text())
    recording["calls"][0]["response"]["chunks"][0]["atMs"] = 800
    file.write_text(json.dumps(recording))
    project(code.format("time.monotonic() - started < 0.4")).assert_outcomes(passed=1)
    pytester.makeini(f"[pytest]\ntapedeck_upstreams = anthropic=http://127.0.0.1:{provider.server_port}\ntapedeck_speed = 2\n")
    project(code.format("0.4 <= time.monotonic() - started < 0.8")).assert_outcomes(passed=1)
    assert provider.calls == 1


@pytest.mark.parametrize(
    "marker, message",
    [
        ("tape('a', mod='replay')", "the tape marker takes one name, mode=, faults=, seed= and all_used=*, not mod"),
        ("tape('a', all_used='yes')", "the tape marker has all_used='yes'. Use True or False."),
        ("tape('a', 'replay')", "the tape marker takes one name, mode=, faults=, seed= and all_used=*, not 2 names"),
        ("tape('a', faults='rate-limits')", "the tape marker has faults='rate-limits'. Use rate-limit, overloaded, outage, *"),
        ("tape('a', faults='bad-day', seed='7')", "the tape marker has seed='7'. Use a whole number from 0 up."),
        ("tape('a', seed=7)", "the tape marker has seed= but no faults=. A seed only decides faults."),
        ("tape('a', mode='reply')", "the tape marker has mode='reply'. Use auto, replay, record or pass."),
        ("tape(mode)", "the tape marker needs the name of a tape, not *"),
    ],
)
def test_marker_mistakes_are_explained(project, provider, marker, message):
    result = project(f"import pytest\nmode = object()\n@pytest.mark.{marker}\ndef test_a(ask): ask()")
    result.assert_outcomes(errors=1)
    result.stdout.fnmatch_lines([f"*{message}*"])
    assert provider.calls == 0


RETRYING = """
import urllib.error, pytest

def patient(ask, tries=4):
    errors = []
    for _ in range(tries):
        try:
            return ask(), errors
        except urllib.error.HTTPError as error:
            errors.append((error.code, error.headers["Retry-After"]))
    return None, errors
"""


def test_a_marked_test_rehearses_a_rate_limit(project, provider):
    record = "import pytest\n@pytest.mark.tape('shared')\ndef test_a(ask): assert ask() == 1"
    project(record).assert_outcomes(passed=1)
    result = project(
        RETRYING
        + """
@pytest.mark.tape("shared", mode="replay", faults={"scenario": "rate-limit", "retryAfter": 0}, seed=9)
def test_a(ask, tape):
    assert tape.faults == {"scenario": "rate-limit", "seed": 9}
    assert patient(ask) == (1, [(429, "0"), (429, "0")])
    report = tape.resilience()
    assert (report["injected"], report["recovered"], report["retries"], report["gaveUp"]) == (2, 1, 2, 0)
    assert [a["http"] for a in report["faulted"][0]["attempts"]] == [429, 429, 200]
"""
    )
    result.assert_outcomes(passed=1)
    assert provider.calls == 1


def test_a_whole_run_can_have_a_bad_day_and_be_repeated(project, provider):
    project("def test_a(ask): assert ask() == 1\ndef test_b(ask): assert ask() == 2").assert_outcomes(passed=2)
    fragile = "def test_a(ask): assert ask() == 1\ndef test_b(ask): assert ask() == 2"
    result = project(fragile, "--tapedeck-faults=outage", "--tapedeck-seed=5")
    result.assert_outcomes(failed=2)
    result.stdout.fnmatch_lines(["*Faults were injected (outage) with seed 5. Repeat them with --tapedeck-seed=5*"])
    sturdy = RETRYING + "def test_a(ask):\n    answer, errors = patient(ask, 9)\n    assert answer == 1, errors"
    outcomes = [project(sturdy, "--tapedeck-faults=bad-day", "--tapedeck-seed=1", "-rA").stdout.str() for _ in range(2)]
    assert "1 passed" in outcomes[0] and "1 passed" in outcomes[1]
    assert provider.calls == 2


def test_the_seed_can_come_from_the_environment():
    assert fault_plan("bad-day", env={}) == {"scenario": "bad-day"}
    assert fault_plan("bad-day", env={"TAPEDECK_SEED": "12"}) == {"scenario": "bad-day", "seed": 12}
    assert fault_plan({"rules": [{"fault": "cut"}], "seed": 3}, env={"TAPEDECK_SEED": "12"})["seed"] == 3
    assert fault_plan("bad-day", 4, env={"TAPEDECK_SEED": "12"})["seed"] == 4
    with pytest.raises(TapedeckError, match="TAPEDECK_SEED is 'soon'"):
        fault_plan("bad-day", env={"TAPEDECK_SEED": "soon"})


@pytest.mark.parametrize(
    "nodeid, name",
    [
        ("tests/test_chat.py::TestA::test_b", "tests/test_chat/TestA/test_b"),
        ("test_x.py::test_y[a/../b c]", "test_x/test_y-a/_/b-c"),
        ("test_x.py::test_y[\u00e9]", "test_x/test_y-a9302656"),
    ],
)
def test_tape_names(nodeid, name):
    assert _tape_name(nodeid) == name


def test_names_in_other_alphabets_get_tapes_of_their_own(project, provider, pytester):
    code = "def test_\u65e5\u672c\u8a9e(ask): ask('one')\ndef test_\u4e2d\u6587(ask): ask('two')"
    project(code, "--tapedeck-mode=record").assert_outcomes(passed=2)
    # Recording the second one used to replace the tape of the first.
    project(code, "--tapedeck-mode=replay").assert_outcomes(passed=2)
    assert provider.calls == 2
    names = {_tape_name(f"test_x.py::test_y[{word}]") for word in ("\u65e5\u672c\u8a9e", "\u4e2d\u6587", "\u00e9", "")}
    assert len(names) == 4 and all(name.isascii() for name in names)


def test_a_test_given_a_whole_prompt_still_gets_a_tape(project, provider):
    code = "import pytest\n@pytest.mark.parametrize('q', ['Tell me more. ' * 40 + end for end in ('one', 'two')])\ndef test_a(ask, q): ask(q)"
    project(code).assert_outcomes(passed=2)
    project(code, "--tapedeck-mode=replay").assert_outcomes(passed=2)
    assert provider.calls == 2
    names = {_tape_name(f"test_x.py::test_y[{'long ' * 60}{end}]") for end in ("one", "two")}
    assert len(names) == 2 and all(len(name) <= 200 and name.startswith("test_x/test_y-long-long") for name in names)


def test_a_session_can_be_used_without_pytest(provider, tmp_path):
    def ask(session):
        with urllib.request.urlopen(urllib.request.Request(session.url("anthropic") + "/v1/messages", b"{}")) as response:
            return json.load(response)["answer"]

    with Tapedeck(str(tmp_path), binary=BINARY, upstreams={"anthropic": f"http://127.0.0.1:{provider.server_port}"}) as deck:
        with deck.session("a", "record") as session:
            assert ask(session) == 1
        with pytest.raises(RuntimeError, match="went wrong"):
            with deck.session("a", "record") as session:
                assert ask(session) == 2
                raise RuntimeError("went wrong")
        with deck.session("a", "replay") as session:
            assert ask(session) == 1


def test_errors_are_clear(tmp_path):
    with pytest.raises(TapedeckError, match="Could not find the Tapedeck proxy"):
        Tapedeck(binary="/nowhere/tapedeck")
    with pytest.raises(TapedeckError, match="Could not start the Tapedeck proxy at .*: Permission denied"):
        Tapedeck(binary=str(tmp_path))
    with pytest.raises(TapedeckError, match="'echo' is not the Tapedeck proxy. It printed '--child"):
        Tapedeck(binary="echo")
    with pytest.raises(TapedeckError, match="--upstream needs name=url"):
        Tapedeck(str(tmp_path), binary=BINARY, upstreams={"Bad Name": "x"})
    with Tapedeck(str(tmp_path), binary=BINARY) as deck:
        with pytest.raises(TapedeckError, match="tape name may only use"):
            deck.session("../outside", "auto")
        with pytest.raises(TapedeckError, match='unknown fault scenario "rainy-day": use rate-limit'):
            deck.session("a", "replay", "rainy-day")
        with pytest.raises(TapedeckError, match="This session was opened without faults"):
            deck.session("a", "auto").resilience()
        with pytest.raises(TapedeckError, match="no provider called 'gemini'"):
            deck.session("a", "auto").url("gemini")
    with pytest.raises(TapedeckError, match="is not answering. It may have stopped"):
        deck.session("a", "auto")
    assert default_mode({"CI": "1"}) == "replay"
    assert [default_mode({"CI": off}) for off in ("", "0", "false", "False")] == ["auto"] * 4
    assert default_mode({}) == "auto"
    with pytest.raises(TapedeckError, match="Use auto"):
        default_mode({"TAPEDECK_MODE": "reply"})
