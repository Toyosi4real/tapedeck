"""Record calls to AI models once, then replay them in tests."""

from ._client import Session, Tapedeck, TapedeckError, default_mode

__all__ = ["Session", "Tapedeck", "TapedeckError", "default_mode"]
