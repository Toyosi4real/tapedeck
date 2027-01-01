"""The pytest plugin. Ask for the `tape` fixture and each test gets a tape of its own."""

from __future__ import annotations

import hashlib
import re
from pathlib import Path
from typing import Iterator

import pytest

from ._client import MODES, SCENARIOS, Session, Tapedeck, TapedeckError, default_mode

_failed = pytest.StashKey[bool]()


def pytest_addoption(parser: pytest.Parser) -> None:
    group = parser.getgroup("tapedeck")
    group.addoption("--tapedeck-mode", choices=MODES, help="override how tapes are used in this run")
    group.addoption("--tapedeck-faults", choices=SCENARIOS, help="make replayed calls fail the way providers do, in every test that uses a tape")
    group.addoption("--tapedeck-seed", type=int, help="number that decides the faults, to repeat a run exactly")
    parser.addini("tapedeck_tapes", "folder that holds the tapes", default="tapes")
    parser.addini("tapedeck_ignore", "body fields to ignore when matching requests", type="linelist", default=[])
    parser.addini("tapedeck_upstreams", "extra providers, one name=url on each line", type="linelist", default=[])
    parser.addini("tapedeck_budget", "most to spend in dollars before calls are refused", default="")
    parser.addini("tapedeck_prices", "JSON file with the prices of more models, for the spending limit", default="")
    parser.addini("tapedeck_speed", "how fast streams are replayed: 1 is as recorded, and 0 does not wait", default="")


def pytest_configure(config: pytest.Config) -> None:
    config.addinivalue_line("markers", "tape(name, mode=None, faults=None, seed=None, all_used=False): choose the tape of a test, how it is used, the faults it is replayed with, and whether every recording on it must be asked for")


@pytest.hookimpl(wrapper=True)
def pytest_runtest_makereport(item: pytest.Item, call: "pytest.CallInfo[None]") -> Iterator[None]:
    report = yield
    # A test that is skipped half way, or that fails as expected, is no failure to pytest, but what it
    # recorded is not whole either.
    if report.failed or call.excinfo is not None:
        item.stash[_failed] = True
    return report


def _number(config: pytest.Config, setting: str, needed: str) -> "float | None":
    text = config.getini(setting)
    try:
        return float(text) if text else None
    except ValueError:
        raise pytest.UsageError(f"{setting} needs {needed}, not {text!r}") from None


@pytest.fixture(scope="session")
def tapedeck(pytestconfig: pytest.Config) -> Iterator[Tapedeck]:
    """The proxy, shared by the whole test run."""
    folder = Path(pytestconfig.rootpath, pytestconfig.getini("tapedeck_tapes"))
    upstreams = {}
    for line in pytestconfig.getini("tapedeck_upstreams"):
        name, found, url = line.partition("=")
        if not found:
            raise pytest.UsageError(f"tapedeck_upstreams needs name=url on each line, not {line!r}")
        upstreams[name.strip()] = url.strip()
    budget_usd = _number(pytestconfig, "tapedeck_budget", "a number of dollars")
    speed = _number(pytestconfig, "tapedeck_speed", "a number, such as 1 for as recorded")
    prices = pytestconfig.getini("tapedeck_prices")
    if prices:
        prices = str(Path(pytestconfig.rootpath, prices))
        if not Path(prices).is_file():
            raise pytest.UsageError(f"tapedeck_prices names a file that does not exist: {prices}")
    try:
        deck = Tapedeck(str(folder), ignore=pytestconfig.getini("tapedeck_ignore"), upstreams=upstreams, budget_usd=budget_usd, prices=prices or None, speed=speed)
    except TapedeckError as error:
        raise pytest.UsageError(str(error)) from None
    with deck:
        yield deck


_LONGEST = 200  # as in proxy/internal/tape/tape.go


def _tape_name(nodeid: str) -> str:
    """tests/test_chat.py::TestA::test_b[x y] becomes tests/test_chat/TestA/test_b-x-y."""
    parts = re.sub(r"\.py(?=::)", "", nodeid).replace("::", "/").split("/")
    name = "/".join(_tape_part(part) for part in parts)
    if len(name) <= _LONGEST:
        return name
    # A test that is given whole prompts has them in its name. The proxy refuses a name that long, and
    # cut off alone, two prompts that start the same would share a tape.
    return f"{name[:_LONGEST - 9].rstrip('/-')}-{hashlib.sha256(nodeid.encode()).hexdigest()[:8]}"


def _tape_part(part: str) -> str:
    name = re.sub(r"[^A-Za-z0-9_-]+", "-", part).strip("-") or "_"
    if part.isascii():
        return name
    # Letters a tape name cannot hold are left out, so test_日本語 and test_中文 would share one
    # tape, and recording one would wipe the other. A few characters made from the whole name keep them apart.
    return f"{name}-{hashlib.sha256(part.encode()).hexdigest()[:8]}"


def _read_marker(marker: pytest.Mark) -> "tuple[str | None, str | None, object, int | None, bool]":
    """What a test asked for. A mistyped `mode=` would otherwise be ignored without a word."""
    extra = sorted(set(marker.kwargs) - {"mode", "faults", "seed", "all_used"})
    if len(marker.args) > 1 or extra:
        found = ", ".join(extra) or f"{len(marker.args)} names"
        raise pytest.UsageError(f"the tape marker takes one name, mode=, faults=, seed= and all_used=, as in tape('shared/greeting', mode='replay'), not {found}")
    name = marker.args[0] if marker.args else None
    mode = marker.kwargs.get("mode")
    faults = marker.kwargs.get("faults")
    seed = marker.kwargs.get("seed")
    if name is not None and not isinstance(name, str):
        raise pytest.UsageError(f"the tape marker needs the name of a tape, not {name!r}")
    if mode is not None and mode not in MODES:
        raise pytest.UsageError(f"the tape marker has mode={mode!r}. Use auto, replay, record or pass.")
    if faults is not None and not isinstance(faults, dict) and faults not in SCENARIOS:
        raise pytest.UsageError(f"the tape marker has faults={faults!r}. Use {', '.join(SCENARIOS)}, or a plan such as {{'rules': [...]}}.")
    if seed is not None and (isinstance(seed, bool) or not isinstance(seed, int) or seed < 0):
        raise pytest.UsageError(f"the tape marker has seed={seed!r}. Use a whole number from 0 up.")
    if seed is not None and faults is None:
        raise pytest.UsageError("the tape marker has seed= but no faults=. A seed only decides faults.")
    all_used = marker.kwargs.get("all_used", False)
    if not isinstance(all_used, bool):
        raise pytest.UsageError(f"the tape marker has all_used={all_used!r}. Use True or False.")
    return name, mode, faults, seed, all_used


@pytest.fixture
def tape(request: pytest.FixtureRequest, tapedeck: Tapedeck) -> Iterator[Session]:
    """A tape for this test. When it is recorded again, the new tape is only kept if the test passes."""
    marker = request.node.get_closest_marker("tape")
    marked_name, marked_mode, marked_faults, marked_seed, all_used = _read_marker(marker) if marker else (None, None, None, None, False)
    name = marked_name or _tape_name(request.node.nodeid)
    mode = request.config.getoption("--tapedeck-mode") or marked_mode or default_mode()
    faults = marked_faults or request.config.getoption("--tapedeck-faults")
    seed = request.config.getoption("--tapedeck-seed")
    request.node.stash[_failed] = False  # a plugin that runs failed tests again uses the same test twice
    session = tapedeck.session(name, mode, faults, marked_seed if seed is None else seed)
    if session.faults:
        # Shown with a failure, so that a test that only fails on some days can be run again as it was.
        scenario = f" ({session.faults['scenario']})" if session.faults.get("scenario") else ""
        request.node.add_report_section("setup", "tapedeck", f"Faults were injected{scenario} with seed {session.faults['seed']}. Repeat them with --tapedeck-seed={session.faults['seed']}")
    yield session
    passed = not request.node.stash.get(_failed, False)
    unused = session.finish(passed)["unused"]
    if all_used and passed and unused:
        # A recording nobody asks for means the test no longer does what it did when it was recorded.
        pytest.fail(f"{unused} recorded call{' was' if unused == 1 else 's were'} never made. Record tape {name!r} again if that is intended.", pytrace=False)


__all__ = ["tape", "tapedeck", "TapedeckError"]
