"""Request limits, read once from the environment.

The embedder sits on a private network, but it is still a CPU-bound service a
single caller could flood: every request is bounded in body size, input count
and input length, and only `concurrency` encodes run at once. A request that
can't get a slot within `queue_timeout` gets 429 with Retry-After, which the
gateway treats like any other embedder failure (it degrades to keyword search)
and the worker treats as a reason to back off.
"""

from __future__ import annotations

import os
from dataclasses import dataclass


def _int(name: str, default: int, low: int = 1) -> int:
    raw = os.environ.get(name, "").strip()
    if not raw:
        return default
    value = int(raw)
    if value < low:
        raise ValueError(f"{name} must be at least {low}, got {value}")
    return value


def _float(name: str, default: float) -> float:
    raw = os.environ.get(name, "").strip()
    value = float(raw) if raw else default
    if value < 0:
        raise ValueError(f"{name} must not be negative")
    return value


@dataclass(frozen=True)
class Limits:
    max_batch: int = 256  # inputs per request (EMBEDDER_MAX_BATCH)
    max_chars: int = 8000  # characters per input (EMBEDDER_MAX_CHARS)
    max_body: int = 4 << 20  # request bytes (EMBEDDER_MAX_BODY_BYTES)
    concurrency: int = 2  # encodes at once (EMBEDDER_CONCURRENCY)
    queue_timeout: float = 2.0  # seconds to wait for a slot (EMBEDDER_QUEUE_TIMEOUT)

    @classmethod
    def from_env(cls) -> Limits:
        return cls(
            max_batch=_int("EMBEDDER_MAX_BATCH", 256),
            max_chars=_int("EMBEDDER_MAX_CHARS", 8000),
            max_body=_int("EMBEDDER_MAX_BODY_BYTES", 4 << 20),
            concurrency=_int("EMBEDDER_CONCURRENCY", 2),
            queue_timeout=_float("EMBEDDER_QUEUE_TIMEOUT", 2.0),
        )
