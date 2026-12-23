# ruff: noqa: F811 - the shared fixtures are imported from test_worker
"""The worker surviving hangs, restarts and database blips (audit CBE-03, CBE-14).

- a file whose extraction never returns is killed at the deadline, fails with
  "extraction timed out" without a retry, and the next job runs;
- SIGTERM mid-job hands the job back with its attempt returned;
- a terminated database backend is reconnected to, not fatal;
- the worker refuses the owner role outside CONDUIT_DEV, and a missing
  DATABASE_URL;
- logs are JSON lines with the job's ids.

The database tests need DATABASE_URL (see test_worker.py) and skip without it.
"""

from __future__ import annotations

import io
import json
import logging
import multiprocessing
import os
import signal
import subprocess
import sys
import textwrap
import threading
import time
from collections.abc import Iterator
from pathlib import Path

import psycopg
import pytest
from psycopg.conninfo import conninfo_to_dict, make_conninfo

from ingest import config, worker
from ingest.db import connect
from ingest.runner import ExtractionTimeout
from ingest.worker import Heartbeat, claim, run_once
from tests.test_worker import (  # noqa: F401 - fixtures
    add_document,
    conn,
    document_state,
    job_state,
    settings,
    tenant,
)

INGEST_DIR = Path(__file__).resolve().parents[1]


@pytest.fixture
def isolated(monkeypatch: pytest.MonkeyPatch) -> Iterator[None]:
    """Extraction in a spawned child, as main() configures it."""
    monkeypatch.setattr(worker, "EXTRACT_TIMEOUT_SECONDS", 30)
    worker.reset_stop()
    yield
    worker.reset_stop()


def _doc(conn: psycopg.Connection, tenant: str, tmp_path: Path, name: str, body: str) -> str:
    path = tmp_path / name
    path.write_text(body)
    return add_document(conn, tenant, path)


# ---------------------------------------------------------------- the child


def test_extraction_runs_in_a_child_and_the_document_is_ready(
    conn, tenant, tmp_path, settings, isolated
):
    doc = _doc(conn, tenant, tmp_path, "vpn.md", "# VPN\n\nReconnect the tunnel, then retry.\n")
    assert run_once(conn, settings)
    assert document_state(conn, doc)[:2] == ("ready", None)
    assert multiprocessing.active_children() == []


def test_a_hung_extraction_is_killed_and_the_next_job_runs(
    conn, tenant, tmp_path, settings, monkeypatch, isolated
):
    monkeypatch.setattr(worker, "EXTRACT_TIMEOUT_SECONDS", 1)
    monkeypatch.setattr(worker, "EXTRACT_TARGET", "tests.slow_extract:sleep_forever")
    stuck = _doc(conn, tenant, tmp_path, "scan.pdf", "%PDF-1.7 a file the parser hangs on")
    started = time.monotonic()
    assert run_once(conn, settings)
    took = time.monotonic() - started
    assert took < 10, f"the hung child held the worker for {took:.1f}s"
    status, attempts, error = job_state(conn, stuck)
    # Failed for good on the first attempt: the same file would hang again.
    assert (status, attempts, error) == ("failed", 1, "extraction timed out after 1 s")
    assert document_state(conn, stuck)[:2] == ("failed", "extraction timed out after 1 s")
    assert multiprocessing.active_children() == [], "the hung child was left running"

    monkeypatch.setattr(worker, "EXTRACT_TARGET", "ingest.runner:extract_and_chunk")
    fine = _doc(conn, tenant, tmp_path, "next.md", "# Next\n\nThe queue moves on after a hang.\n")
    assert run_once(conn, settings)
    assert document_state(conn, fine)[0] == "ready"


def test_a_crashed_child_is_retried_not_given_up(
    conn, tenant, tmp_path, settings, monkeypatch, isolated
):
    monkeypatch.setattr(worker, "EXTRACT_TARGET", "tests.slow_extract:crash")
    doc = _doc(conn, tenant, tmp_path, "big.md", "# Big\n\nKilled by the OOM killer.\n")
    assert run_once(conn, settings)
    status, attempts, error = job_state(conn, doc)
    assert (status, attempts) == ("queued", 1)
    assert error == "extraction process exited with code 9"


def test_the_timeout_is_an_extraction_error():
    # run_once's ExtractionError branch is what makes a hang permanent.
    assert issubclass(ExtractionTimeout, worker.ExtractionError)


def test_the_heartbeat_stops_renewing_past_the_budget(conn, tenant, tmp_path, settings):
    doc = _doc(conn, tenant, tmp_path, "slow.md", "# Slow\n\ntext\n")
    job = claim(conn, lease_seconds=30)
    assert job is not None and job.document_id == doc
    with Heartbeat(job, interval=0.05, budget=0.2) as beat:
        assert beat.expired.wait(3), "the budget never ran out"
        with conn.cursor() as cur:
            cur.execute("SELECT lease_until FROM ingest_jobs WHERE id = %s", (job.id,))
            first = cur.fetchone()
        conn.commit()
        time.sleep(0.3)
        with conn.cursor() as cur:
            cur.execute("SELECT lease_until FROM ingest_jobs WHERE id = %s", (job.id,))
            later = cur.fetchone()
        conn.commit()
    assert first == later, "the lease was still renewed past the budget"
    with pytest.raises(worker.BudgetExceeded):
        worker._check(job, beat)  # noqa: SLF001 - the step check the job loop runs


# ---------------------------------------------------------------- shutdown

SLOW_WORKER = textwrap.dedent(
    """
    import sys
    from ingest import worker

    worker.EXTRACT_TARGET = "tests.slow_extract:slow"
    sys.argv = [sys.argv[0]] + sys.argv[1:]
    worker.main()
    """
)


def _worker_env(**extra: str) -> dict[str, str]:
    env = {k: v for k, v in os.environ.items() if k not in {"CONDUIT_DEV", "LOG_FORMAT"}}
    return {**env, **extra}


def test_sigterm_mid_job_hands_the_job_back_without_using_an_attempt(conn, tenant, tmp_path):
    doc = _doc(conn, tenant, tmp_path, "slow.md", "# Slow\n\nThis extraction takes a while.\n")
    env = _worker_env(
        CONDUIT_DEV="1", INGEST_SHUTDOWN_GRACE_SECONDS="0.5", INGEST_JOB_TIMEOUT_SECONDS="60"
    )
    proc = subprocess.Popen(
        [sys.executable, "-c", SLOW_WORKER],
        cwd=INGEST_DIR,
        env=env,
        stderr=subprocess.PIPE,
        text=True,
    )
    try:
        deadline = time.monotonic() + 30
        while job_state(conn, doc)[0] != "running":
            conn.commit()
            assert proc.poll() is None, proc.stderr.read() if proc.stderr else ""
            assert time.monotonic() < deadline, "the worker never claimed the job"
            time.sleep(0.1)
        conn.commit()
        proc.send_signal(signal.SIGTERM)
        _, stderr = proc.communicate(timeout=15)
    finally:
        if proc.poll() is None:
            proc.kill()
    assert proc.returncode == 0, stderr
    conn.commit()
    status, attempts, _ = job_state(conn, doc)
    assert (status, attempts) == ("queued", 0), stderr
    assert document_state(conn, doc)[0] == "pending"
    with conn.cursor() as cur:
        cur.execute(
            "SELECT lease_token, lease_until FROM ingest_jobs j "
            "JOIN documents d ON d.id = j.document_id WHERE d.id = %s",
            (doc,),
        )
        assert cur.fetchone() == (None, None)
    assert "handed back" in stderr


def test_sigterm_when_idle_exits_at_once():
    proc = subprocess.Popen(
        [sys.executable, "-m", "ingest.worker"],
        cwd=INGEST_DIR,
        env=_worker_env(CONDUIT_DEV="1"),
        stderr=subprocess.PIPE,
        text=True,
    )
    try:
        time.sleep(2)  # started and idle (the queue is empty in this tenant-scoped DB)
        assert proc.poll() is None, proc.stderr.read() if proc.stderr else ""
        proc.send_signal(signal.SIGTERM)
        _, stderr = proc.communicate(timeout=10)
    finally:
        if proc.poll() is None:
            proc.kill()
    assert proc.returncode == 0, stderr
    assert "stopped after" in stderr


# ---------------------------------------------------------------- reconnect


def test_a_terminated_backend_is_reconnected(tenant, tmp_path, settings):
    worker.reset_stop()
    processed: list[int] = []
    thread = threading.Thread(target=lambda: processed.append(worker.serve()), daemon=True)
    thread.start()
    try:
        time.sleep(0.5)  # the worker is connected and idle
        with connect() as admin, admin.cursor() as cur:
            cur.execute(
                "SELECT count(*) FROM (SELECT pg_terminate_backend(pid) FROM pg_stat_activity "
                "WHERE datname = current_database() AND pid <> pg_backend_pid() "
                "AND backend_type = 'client backend') t"
            )
            row = cur.fetchone()
            assert row is not None and row[0] >= 1, "no worker backend to terminate"
        with connect() as c:
            doc = _doc(c, tenant, tmp_path, "after.md", "# After\n\nIngested after a failover.\n")
        deadline = time.monotonic() + 20
        with connect() as c:
            while document_state(c, doc)[0] != "ready":
                c.commit()
                assert thread.is_alive(), "the worker died with its connection"
                assert time.monotonic() < deadline, "the worker never reconnected"
                time.sleep(0.2)
    finally:
        worker.request_stop(grace=0)
        thread.join(timeout=10)
        worker.reset_stop()
    assert not thread.is_alive()
    assert processed and processed[0] >= 1


def test_drain_gives_up_when_the_database_never_comes_back(monkeypatch):
    monkeypatch.setattr(worker, "RECONNECT_BASE_SECONDS", 0.01)
    monkeypatch.setattr(worker, "RECONNECT_MAX_SECONDS", 0.01)
    monkeypatch.setattr(worker.db, "_configured_url", "postgres://nobody:x@127.0.0.1:1/none")
    worker.reset_stop()
    with pytest.raises(psycopg.OperationalError):
        worker.serve(drain=True)


# ---------------------------------------------------------------- startup checks


def test_the_worker_refuses_the_owner_outside_dev(settings):
    refused = subprocess.run(
        [sys.executable, "-m", "ingest.worker", "--drain"],
        cwd=INGEST_DIR,
        env=_worker_env(),
        capture_output=True,
        text=True,
        timeout=60,
    )
    assert refused.returncode == 2
    assert "superuser" in refused.stderr or "owns" in refused.stderr
    assert "conduit_ingest_login" in refused.stderr

    allowed = subprocess.run(
        [sys.executable, "-m", "ingest.worker", "--drain"],
        cwd=INGEST_DIR,
        env=_worker_env(CONDUIT_DEV="1"),
        capture_output=True,
        text=True,
        timeout=120,
    )
    assert allowed.returncode == 0, allowed.stderr
    assert "INSECURE" in allowed.stderr


def _runtime_login_url() -> str | None:
    info = conninfo_to_dict(os.environ.get("DATABASE_URL", ""))
    info["user"] = "conduit_ingest_login"
    info["password"] = os.environ.get("INGEST_DB_PASSWORD", "conduit-ingest-dev")
    url = make_conninfo(**{k: str(v) for k, v in info.items() if v is not None})
    try:
        with psycopg.connect(url, connect_timeout=3):
            return url
    except psycopg.OperationalError:
        return None


def test_the_runtime_login_starts_without_dev(settings):
    url = _runtime_login_url()
    if url is None:
        pytest.skip("conduit_ingest_login is not set up (go run ./cmd/migrate -logins up)")
    done = subprocess.run(
        [sys.executable, "-m", "ingest.worker", "--drain"],
        cwd=INGEST_DIR,
        env=_worker_env(DATABASE_URL=url),
        capture_output=True,
        text=True,
        timeout=120,
    )
    assert done.returncode == 0, done.stderr
    assert "INSECURE" not in done.stderr
    line = json.loads(done.stderr.strip().splitlines()[0])
    assert line["msg"].startswith("worker started")
    assert "conduit-ingest-dev" not in done.stderr, "the password reached the log"


def test_config_lists_every_problem_at_once():
    with pytest.raises(config.ConfigError) as err:
        config.load(
            {
                "INGEST_LEASE_SECONDS": "soon",
                "INGEST_JOB_TIMEOUT_SECONDS": "-1",
                "LOG_FORMAT": "xml",
                "S3_ENDPOINT": "minio:9000",
            }
        )
    problems = err.value.problems
    assert len(problems) == 5, problems
    assert any("DATABASE_URL is required" in p for p in problems)
    assert any("INGEST_LEASE_SECONDS" in p for p in problems)
    assert any("INGEST_JOB_TIMEOUT_SECONDS" in p for p in problems)

    dev = config.load({"CONDUIT_DEV": "1"})
    assert dev.database_url == config.DEV_DATABASE_URL and dev.log_format == "text"
    prod = config.load({"DATABASE_URL": "postgres://conduit_ingest_login:s3cret@db:5432/conduit"})
    assert prod.job_timeout_seconds == 300 and prod.job_budget_seconds == 600
    assert prod.log_format == "json"
    summary = json.dumps(prod.summary())
    assert "s3cret" not in summary and "conduit_ingest_login@db:5432/conduit" in summary


# ---------------------------------------------------------------- logs


def test_logs_are_json_with_the_job_ids(conn, tenant, tmp_path, settings):
    stream = io.StringIO()
    handler = logging.StreamHandler(stream)
    handler.setFormatter(worker.JsonFormatter())
    handler.addFilter(worker._JobFilter())  # noqa: SLF001 - the filter main() installs
    log = logging.getLogger("ingest")
    log.addHandler(handler)
    level = log.level
    log.setLevel(logging.INFO)
    try:
        doc = _doc(conn, tenant, tmp_path, "log.md", "# Log\n\nOne job, one structured line.\n")
        assert run_once(conn, settings)
    finally:
        log.removeHandler(handler)
        log.setLevel(level)
    lines = [json.loads(line) for line in stream.getvalue().splitlines()]
    done = [line for line in lines if line["msg"].startswith("ingested")]
    assert done, lines
    assert done[0]["document_id"] == doc and done[0]["tenant"] == tenant
    assert done[0]["kind"] == "ingest" and isinstance(done[0]["job_id"], int)
    assert done[0]["level"] == "info" and done[0]["time"].endswith("Z")
