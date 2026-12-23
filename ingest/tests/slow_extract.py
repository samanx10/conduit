"""Stand-in extractors for the child-process tests (runner.py).

They run in the spawned child, which imports them by name, so they live in a
module of their own rather than in a test function.
"""

from __future__ import annotations

import os
import time
from pathlib import Path

from ingest.chunk import Chunk
from ingest.extract import Page


def sleep_forever(path: Path) -> tuple[list[Page], list[Chunk]]:
    """A parser stuck on a hostile file."""
    while True:
        time.sleep(60)


def slow(path: Path) -> tuple[list[Page], list[Chunk]]:
    time.sleep(30)
    raise AssertionError("a slow extraction was not interrupted")


def crash(path: Path) -> tuple[list[Page], list[Chunk]]:
    """The child dying in C code, or killed by the OOM killer."""
    os._exit(9)
