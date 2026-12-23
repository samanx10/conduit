"""Crash the worker at exact points, let the next one resume, check nothing ran twice.

`Crash` is a BaseException, so it gets past every `except Exception` and stops
the job the way a killed process would: nothing after it runs, the job keeps its
lease, and an open transaction is never committed. Closing the crashed worker's
connection plays the process dying (Postgres rolls back), expiring the lease
plays time passing, and the next `run_once` is the worker that picks the job up.

The last test does it for real: `kill -9` on a worker subprocess holding an
uncommitted write, then a second worker process resumes after the lease runs out.

Skipped automatically when the database is not up.
"""

from __future__ import annotations

import os
import signal
import subprocess
import sys
import textwrap
import threading
import time
import uuid
from collections.abc import Callable, Iterator
from pathlib import Path

import psycopg
import pytest

from ingest import worker
from ingest.chunk import chunk_pages
from ingest.db import Settings, connect, read_settings
from ingest.extract import extract
from ingest.worker import Heartbeat, LeaseLost, claim, heartbeat, run_once

INGEST_DIR = Path(__file__).resolve().parents[1]

BODY = "# Runbook\n\n" + "\n\n".join(
    f"Step {i}: restart the VPN concentrator in region {i} and confirm the tunnel is up."
    for i in range(60)
)


class Crash(BaseException):
    """The worker process dying."""


@pytest.fixture(scope="session")
def settings() -> Settings:
    try:
        with connect() as conn:
            return read_settings(conn)
    except psycopg.OperationalError as exc:
        pytest.skip(f"database not available: {exc}")


@pytest.fixture
def tenant(settings: Settings) -> Iterator[str]:
    tenant_id = f"test_{uuid.uuid4().hex[:8]}"
    with connect() as c, c.cursor() as cur:
        cur.execute("INSERT INTO tenants (id, name) VALUES (%s, %s)", (tenant_id, tenant_id))
        c.commit()
    yield tenant_id
    with connect() as c, c.cursor() as cur:
        cur.execute("DELETE FROM tenants WHERE id = %s", (tenant_id,))
        c.commit()


@pytest.fixture
def document(tenant: str, tmp_path: Path) -> str:
    path = tmp_path / "runbook.md"
    path.write_text(BODY)
    with connect() as c, c.cursor() as cur:
        cur.execute(
            "INSERT INTO documents (tenant_id, title, source_uri, mime) "
            "VALUES (%s, 'runbook', %s, 'text/markdown') RETURNING id",
            (tenant, str(path)),
        )
        row = cur.fetchone()
        assert row is not None
        cur.execute("INSERT INTO ingest_jobs (document_id) VALUES (%s)", (row[0],))
        c.commit()
    return str(row[0])


def expected_chunks(document: str) -> int:
    with connect() as c, c.cursor() as cur:
        cur.execute("SELECT source_uri FROM documents WHERE id = %s", (document,))
        row = cur.fetchone()
    assert row is not None
    return len(chunk_pages(extract(Path(row[0]))))


def state(document: str) -> dict[str, object]:
    with connect() as c, c.cursor() as cur:
        cur.execute(
            "SELECT j.status, j.attempts, j.lease_token, d.status, "
            "       (SELECT count(*) FROM chunks WHERE document_id = d.id), "
            "       (SELECT count(DISTINCT ord) FROM chunks WHERE document_id = d.id) "
            "FROM ingest_jobs j JOIN documents d ON d.id = j.document_id "
            "WHERE d.id = %s",
            (document,),
        )
        row = cur.fetchone()
    assert row is not None
    return {
        "job": row[0],
        "attempts": row[1],
        "token": row[2],
        "document": row[3],
        "chunks": row[4],
        "distinct_ords": row[5],
    }


def expire_lease(document: str) -> None:
    with connect() as c, c.cursor() as cur:
        cur.execute(
            "UPDATE ingest_jobs SET lease_until = now() - interval '1 second' "
            "WHERE document_id = %s AND status = 'running'",
            (document,),
        )
        c.commit()


def run_until_crash(settings: Settings) -> None:
    """One worker 'process': its own connection, which dies with it."""
    conn = connect()
    try:
        with pytest.raises(Crash):
            run_once(conn, settings)
    finally:
        conn.close()  # the process is gone: anything uncommitted rolls back


def drain(settings: Settings) -> None:
    with connect() as conn:
        while run_once(conn, settings):
            pass


def crash_with(monkeypatch: pytest.MonkeyPatch, name: str) -> None:
    """Replace worker.<name> with something that dies, once."""
    real: Callable[..., object] = getattr(worker, name)

    def dies(*args: object, **kwargs: object) -> object:
        monkeypatch.setattr(worker, name, real)
        raise Crash

    monkeypatch.setattr(worker, name, dies)


def assert_ingested_once(document: str, attempts: int) -> None:
    after = state(document)
    assert after["job"] == "done"
    assert after["document"] == "ready"
    assert after["attempts"] == attempts
    assert after["token"] is None
    assert after["chunks"] == after["distinct_ords"] == expected_chunks(document)


# ---------------------------------------------------------------- crash points


@pytest.mark.parametrize(
    "point",
    [
        "process",  # right after the claim committed
        "chunk_pages",  # mid-chunking: extraction done, nothing written
        "mark_done",  # chunks written in the open transaction, job not yet done
    ],
)
def test_a_crash_at_any_point_resumes_with_exactly_one_set_of_chunks(
    monkeypatch: pytest.MonkeyPatch, settings: Settings, document: str, point: str
) -> None:
    crash_with(monkeypatch, point)
    run_until_crash(settings)

    crashed = state(document)
    assert crashed["job"] == "running" and crashed["attempts"] == 1
    assert crashed["chunks"] == 0  # nothing the dead worker wrote survived

    expire_lease(document)
    drain(settings)
    assert_ingested_once(document, attempts=2)


def test_a_job_that_keeps_crashing_is_given_up(
    monkeypatch: pytest.MonkeyPatch, settings: Settings, document: str
) -> None:
    def always_dies(*args: object, **kwargs: object) -> None:
        raise Crash

    monkeypatch.setattr(worker, "process", always_dies)
    for _ in range(worker.MAX_ATTEMPTS):
        run_until_crash(settings)
        expire_lease(document)

    drain(settings)  # the fourth claim gives up instead of trying again
    after = state(document)
    assert (after["job"], after["document"], after["attempts"]) == ("failed", "failed", 4)
    assert after["chunks"] == 0


# ---------------------------------------------------------------- the lease itself


def test_a_worker_that_lost_its_lease_cannot_write(settings: Settings, document: str) -> None:
    with connect() as a, connect() as b:
        stale = claim(a)
        assert stale is not None
        expire_lease(document)
        fresh = claim(b)
        assert fresh is not None
        assert fresh.id == stale.id and fresh.token != stale.token

        with pytest.raises(LeaseLost):
            heartbeat(a, stale)
        with pytest.raises(LeaseLost):
            worker.process(a, stale, settings)
        a.rollback()
        # Its failure can't be recorded over the new owner's job either.
        worker.finish_failed(a, stale, "stale", give_up=True)
        assert state(document)["chunks"] == 0
        assert state(document)["job"] == "running"

        worker.process(b, fresh, settings)
    assert_ingested_once(document, attempts=2)


def test_the_heartbeat_keeps_a_slow_job_from_being_taken(
    monkeypatch: pytest.MonkeyPatch, settings: Settings, document: str
) -> None:
    """Lease 1s, work 2.5s: without renewal another worker would take it over."""
    real_chunk = worker.chunk_pages
    entered = threading.Event()
    others: list[object] = []

    def slow_chunk(*args, **kwargs):  # type: ignore[no-untyped-def]
        entered.set()
        time.sleep(2.5)
        return real_chunk(*args, **kwargs)

    monkeypatch.setattr(worker, "chunk_pages", slow_chunk)

    def rival() -> None:
        entered.wait()
        deadline = time.monotonic() + 2.0
        with connect() as conn:
            while time.monotonic() < deadline:
                others.append(claim(conn, lease_seconds=1))
                time.sleep(0.2)

    with connect() as conn:
        job = claim(conn, lease_seconds=1)
        assert job is not None
        thread = threading.Thread(target=rival)
        thread.start()
        with Heartbeat(job, interval=0.25) as beat:
            worker.process(conn, job, settings, beat)
        thread.join()
        assert not beat.lost.is_set()

    assert others and all(o is None for o in others)
    assert_ingested_once(document, attempts=1)


def test_the_heartbeat_notices_a_lost_lease(settings: Settings, document: str) -> None:
    with connect() as conn:
        job = claim(conn, lease_seconds=30)
        assert job is not None
        with conn.cursor() as cur:  # someone else took it over
            cur.execute("UPDATE ingest_jobs SET lease_token = 'other' WHERE id = %s", (job.id,))
        conn.commit()
        with Heartbeat(job, interval=0.05) as beat:
            assert beat.lost.wait(2.0)
        with pytest.raises(LeaseLost):
            worker.process(conn, job, settings, beat)
        conn.rollback()
    assert state(document)["chunks"] == 0


# ---------------------------------------------------------------- kill -9

PAUSED_WORKER = textwrap.dedent(
    """
    import sys, time
    from pathlib import Path
    from ingest import worker

    marker = Path(sys.argv[1])

    def paused(cur, job, *args, **kwargs):
        # Chunks are written but not committed: signal the test, then hang.
        marker.write_text(str(job.id))
        time.sleep(600)

    worker.mark_done = paused
    sys.argv = [sys.argv[0], "--drain"]
    worker.main()
    """
)


def test_kill_9_mid_document_then_a_second_worker_resumes(
    settings: Settings, document: str, tmp_path: Path
) -> None:
    # CONDUIT_DEV=1: the test database URL is the owner, which a worker
    # outside dev refuses (test_worker_robustness.py covers that refusal).
    env = {**os.environ, "INGEST_LEASE_SECONDS": "2", "CONDUIT_DEV": "1"}
    marker = tmp_path / "paused"
    first = subprocess.Popen(
        [sys.executable, "-c", PAUSED_WORKER, str(marker)], cwd=INGEST_DIR, env=env
    )
    try:
        deadline = time.monotonic() + 30
        while not marker.exists():
            assert first.poll() is None, "worker exited before reaching the write"
            assert time.monotonic() < deadline, "worker never reached the write"
            time.sleep(0.05)
        # Chunks are inserted inside the worker's open transaction right now.
        os.kill(first.pid, signal.SIGKILL)
        first.wait(timeout=10)
    finally:
        if first.poll() is None:
            first.kill()
    assert first.returncode == -signal.SIGKILL

    killed = state(document)
    assert killed["job"] == "running" and killed["attempts"] == 1
    assert killed["chunks"] == 0

    # Nobody heartbeats a dead worker's job: wait for its lease to run out.
    deadline = time.monotonic() + 15
    while True:
        with connect() as c, c.cursor() as cur:
            cur.execute(
                "SELECT lease_until < now() FROM ingest_jobs WHERE document_id = %s", (document,)
            )
            row = cur.fetchone()
        if row and row[0]:
            break
        assert time.monotonic() < deadline, "lease never expired"
        time.sleep(0.2)

    second = subprocess.run(
        [sys.executable, "-m", "ingest.worker", "--drain"],
        cwd=INGEST_DIR,
        env=env,
        timeout=60,
        capture_output=True,
        text=True,
    )
    assert second.returncode == 0, second.stderr
    assert_ingested_once(document, attempts=2)
