"""The pytest plugin. Ask for the `tape` fixture and each test gets a tape of its own."""

from __future__ import annotations

import re
from pathlib import Path
from typing import Iterator

import pytest

from ._client import MODES, Session, Tapedeck, TapedeckError, default_mode

_failed = pytest.StashKey[bool]()


def pytest_addoption(parser: pytest.Parser) -> None:
    group = parser.getgroup("tapedeck")
    group.addoption("--tapedeck-mode", choices=MODES, help="override how tapes are used in this run")
    parser.addini("tapedeck_tapes", "folder that holds the tapes", default="tapes")
    parser.addini("tapedeck_ignore", "body fields to ignore when matching requests", type="linelist", default=[])
    parser.addini("tapedeck_upstreams", "extra providers, one name=url on each line", type="linelist", default=[])
    parser.addini("tapedeck_budget", "most to spend in dollars before calls are refused", default="")


def pytest_configure(config: pytest.Config) -> None:
    config.addinivalue_line("markers", "tape(name, mode=None): choose the tape of a test, and how it is used")


@pytest.hookimpl(wrapper=True)
def pytest_runtest_makereport(item: pytest.Item, call: "pytest.CallInfo[None]") -> Iterator[None]:
    report = yield
    if report.failed:
        item.stash[_failed] = True
    return report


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
    budget = pytestconfig.getini("tapedeck_budget")
    try:
        budget_usd = float(budget) if budget else None
    except ValueError:
        raise pytest.UsageError(f"tapedeck_budget needs a number of dollars, not {budget!r}") from None
    with Tapedeck(str(folder), ignore=pytestconfig.getini("tapedeck_ignore"), upstreams=upstreams, budget_usd=budget_usd) as deck:
        yield deck


def _tape_name(nodeid: str) -> str:
    """tests/test_chat.py::TestA::test_b[x y] becomes tests/test_chat/TestA/test_b-x-y."""
    parts = re.sub(r"\.py(?=::)", "", nodeid).replace("::", "/").split("/")
    return "/".join(re.sub(r"[^A-Za-z0-9_-]+", "-", part).strip("-") or "_" for part in parts)


@pytest.fixture
def tape(request: pytest.FixtureRequest, tapedeck: Tapedeck) -> Iterator[Session]:
    """A tape for this test. A new recording is only kept if the test passes."""
    marker = request.node.get_closest_marker("tape")
    name = (marker.args[0] if marker and marker.args else None) or _tape_name(request.node.nodeid)
    mode = request.config.getoption("--tapedeck-mode") or (marker.kwargs.get("mode") if marker else None) or default_mode()
    session = tapedeck.session(name, mode)
    yield session
    session.finish(not request.node.stash.get(_failed, False))


__all__ = ["tape", "tapedeck", "TapedeckError"]
