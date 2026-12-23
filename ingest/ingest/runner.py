"""Extraction and chunking in a child process, under a deadline (audit CBE-03).

A PDF can make PyMuPDF spin or block forever, and Python can't interrupt a
thread stuck in C code. So the worker runs extract + chunk in a *spawned*
child (a fresh interpreter: no inherited locks, connections or threads) and
waits for its answer with a deadline. A child past the deadline is killed and
the job fails with "extraction timed out", without a retry: the same file
would hang the same way. The next job then runs as usual.

The parent also watches for a shutdown request while it waits: past the
shutdown grace the child is killed and the job's lease is handed back.

`target` names the function the child runs, as "module:function". It is a
string rather than a callable so the spawned child can import it; tests point
it at a deliberately slow extractor.
"""

from __future__ import annotations

import importlib
import multiprocessing
import multiprocessing.connection
import signal
import time
from collections.abc import Callable
from multiprocessing.process import BaseProcess
from pathlib import Path

from ingest.chunk import Chunk, chunk_pages
from ingest.extract import ExtractionError, Page, extract

DEFAULT_TARGET = "ingest.runner:extract_and_chunk"
# How often the parent checks for a shutdown while it waits.
POLL_SECONDS = 0.2


class ExtractionTimeout(ExtractionError):
    """The child ran past its deadline and was killed. Permanent: no retry."""


class Interrupted(Exception):  # noqa: N818 - a signal, not an error
    """A shutdown was requested and its grace ran out while the child worked."""


def extract_and_chunk(path: Path) -> tuple[list[Page], list[Chunk]]:
    pages = extract(path)
    return pages, chunk_pages(pages)


def _resolve(target: str) -> Callable[[Path], tuple[list[Page], list[Chunk]]]:
    module, _, name = target.partition(":")
    return getattr(importlib.import_module(module), name)


def _child(conn: multiprocessing.connection.Connection, target: str, path: str) -> None:
    # Ctrl-C reaches the whole process group; the parent decides what a
    # shutdown means for the job, so the child doesn't die on it first.
    signal.signal(signal.SIGINT, signal.SIG_IGN)
    try:
        pages, chunks = _resolve(target)(Path(path))
        conn.send(("ok", pages, chunks))
    except ExtractionError as exc:
        conn.send(("extraction", str(exc)))
    except BaseException as exc:  # noqa: BLE001 - reported to the parent, which decides
        conn.send(("error", f"{type(exc).__name__}: {exc}"))
    finally:
        conn.close()


def run(
    path: Path,
    timeout: float,
    target: str = DEFAULT_TARGET,
    interrupted: Callable[[], bool] | None = None,
) -> tuple[list[Page], list[Chunk]]:
    """Extract and chunk `path` in a child; raise ExtractionTimeout past `timeout`.

    `interrupted` is polled while waiting; when it returns True the child is
    killed and Interrupted is raised.
    """
    ctx = multiprocessing.get_context("spawn")
    receiver, sender = ctx.Pipe(duplex=False)
    proc = ctx.Process(
        target=_child, args=(sender, target, str(path)), name="ingest-extract", daemon=True
    )
    proc.start()
    sender.close()
    deadline = time.monotonic() + timeout
    try:
        while True:
            if interrupted is not None and interrupted():
                raise Interrupted("shutdown requested during extraction")
            left = deadline - time.monotonic()
            if left <= 0:
                raise ExtractionTimeout(f"extraction timed out after {timeout:g} s")
            if receiver.poll(min(left, POLL_SECONDS)):
                try:
                    message = receiver.recv()
                except EOFError:
                    message = None
                break
            if not proc.is_alive() and not receiver.poll(0):
                message = None
                break
    except BaseException:
        _kill(proc)
        raise
    finally:
        receiver.close()
    proc.join(timeout=5)
    if proc.is_alive():
        _kill(proc)
    if message is None:
        # Killed by the OS (out of memory) or crashed in C code. Not marked
        # permanent: the worker's attempt limit decides.
        raise RuntimeError(f"extraction process exited with code {proc.exitcode}")
    kind = message[0]
    if kind == "ok":
        return message[1], message[2]
    if kind == "extraction":
        raise ExtractionError(message[1])
    raise RuntimeError(message[1])


def _kill(proc: BaseProcess) -> None:
    if proc.is_alive():
        proc.kill()
    proc.join(timeout=5)
