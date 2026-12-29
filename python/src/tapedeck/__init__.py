"""Record calls to AI models once, then replay them in tests."""

from ._client import SCENARIOS, Session, Tapedeck, TapedeckError, default_mode

__all__ = ["SCENARIOS", "Session", "Tapedeck", "TapedeckError", "default_mode"]
