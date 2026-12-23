"""The ingest worker: claim a job, process the document, write chunks.

Durability comes from the queue, not from this process. A job is claimed with
FOR UPDATE SKIP LOCKED under a lease, so two workers never take the same job and
a worker that dies mid-document loses nothing: its lease expires and the job is
claimable again.

A claim is a lease, not ownership. While a job is processed, a heartbeat thread
renews the lease on its own connection, so a long document keeps its lease and a
dead or hung worker loses it within one lease period instead of five minutes.
Every claim gets a fresh lease token, and every write checks it (`_fence`) inside
the transaction that writes: a worker that lost its lease without noticing (a
long pause, a partition) gets LeaseLost instead of overwriting the new owner's
work. Writing chunks and marking the job done happen in one transaction, so a
crash can leave a job to be retried but never a half-ingested document that
looks ready.

The queue is shared by every tenant, so the claim is fair rather than FIFO: it
takes the oldest ready job of the tenant with the fewest jobs running, and
among those the tenant served longest ago (ingest_tenant_turns). One
workspace's backlog of hundreds of files then delays another's single upload
by one job, not by the whole backlog.

A document deleted while its job runs takes the job row with it (ON DELETE
CASCADE). The worker's next fenced write finds no job, raises LeaseLost, and
the job simply ends: nothing is written for a document that no longer exists.

Robustness (Phase 8, audit CBE-03, CBE-14):

- Extraction and chunking run in a spawned child under
  INGEST_JOB_TIMEOUT_SECONDS (runner.py). A file that hangs the parser is
  killed and fails with "extraction timed out", without a retry, and the next
  job runs. Past INGEST_JOB_BUDGET_SECONDS the heartbeat stops renewing, so a
  worker hung anywhere else loses its job to another one.
- A lost database connection (a restart, a failover, a terminated backend) is
  retried with backoff instead of killing the process.
- SIGTERM stops claiming. The job in hand may finish within
  INGEST_SHUTDOWN_GRACE_SECONDS; past it the work is abandoned and the job goes
  back to the queue with its attempt handed back, so a rolling deploy never
  burns attempts.
- The worker refuses to start as a superuser or a table owner unless
  CONDUIT_DEV=1, and refuses a missing DATABASE_URL (config.py).
- Logs are JSON lines carrying job_id, kind, tenant and document_id.

Job kinds: `ingest` and `reingest` process one document; `sample_load`
expands the bundled sample corpus into documents and jobs for one tenant
(sample.py).

    uv run python -m ingest.worker --drain    process everything queued, then exit
    uv run python -m ingest.worker            poll forever
"""

from __future__ import annotations

import argparse
import contextlib
import contextvars
import json
import logging
import os
import secrets
import signal
import socket
import sys
import threading
import time
from dataclasses import dataclass, field
from pathlib import Path
from types import FrameType
from typing import Any

import psycopg
from psycopg.types.json import Json

from ingest import config as worker_config
from ingest import db, reembed, runner, sample, vectors
from ingest.chunk import Chunk, chunk_pages
from ingest.db import Settings, connect, read_settings
from ingest.extract import ExtractionError, Page, extract
from ingest.quality import report
from ingest.runner import Interrupted
from ingest.storage import StorageUnavailable, local_copy

log = logging.getLogger("ingest.worker")

# A worker that stops heartbeating loses its job after this long.
LEASE_SECONDS = int(os.environ.get("INGEST_LEASE_SECONDS", "60"))
MAX_ATTEMPTS = 3
# Above this a document fails rather than holding its chunks in memory.
MAX_CHUNKS = int(os.environ.get("INGEST_MAX_CHUNKS", "20000"))
# Chunks are embedded and inserted this many at a time, so the worker's
# peak memory is one batch of vectors, not the whole document's.
EMBED_BATCH = 256
# While object storage is down a job waits, doubling from the first delay
# up to the cap. These waits don't use up the job's attempts: an outage or
# missing credentials is not the document's fault, and with no cap on the
# count the backlog simply resumes once storage is back.
STORAGE_BACKOFF_SECONDS = 5.0
STORAGE_BACKOFF_MAX_SECONDS = 300.0
IDLE_SLEEP_SECONDS = 2.0
# Reconnect backoff after a lost database connection.
RECONNECT_BASE_SECONDS = 1.0
RECONNECT_MAX_SECONDS = 30.0
# --drain gives up after this many failed reconnects in a row; the long-running
# worker never does.
DRAIN_RECONNECTS = 5

# Set by configure() from the checked config. The defaults (no child, no
# timeout, no budget) are what library callers and the unit tests get; main()
# always configures.
EXTRACT_TIMEOUT_SECONDS: float = 0
EXTRACT_TARGET = runner.DEFAULT_TARGET
JOB_BUDGET_SECONDS: float = 0
SHUTDOWN_GRACE_SECONDS: float = 8.0


class LeaseLost(Exception):
    """This worker no longer owns the job. Stop, and write nothing more for it."""


class BudgetExceeded(Exception):
    """The job ran past INGEST_JOB_BUDGET_SECONDS; the heartbeat has stopped."""


@dataclass(frozen=True)
class Job:
    id: int
    document_id: str
    tenant_id: str
    source_uri: str
    attempts: int
    token: str
    lease_seconds: int
    kind: str = "ingest"
    params: dict[str, Any] = field(default_factory=dict)
    requested_by: str | None = None

    @property
    def exhausted(self) -> bool:
        return self.attempts > MAX_ATTEMPTS

    @property
    def is_sample_load(self) -> bool:
        return self.kind == "sample_load"


# ---------------------------------------------------------------- shutdown

_stop = threading.Event()
_stop_at: float | None = None


def request_stop(grace: float | None = None) -> None:
    """Stop claiming; let the job in hand run for the grace, then hand it back."""
    global _stop_at
    now = time.monotonic()
    grace = SHUTDOWN_GRACE_SECONDS if grace is None else grace
    deadline = now + grace
    _stop_at = deadline if _stop_at is None else min(_stop_at, deadline)
    _stop.set()


def stopping() -> bool:
    return _stop.is_set()


def past_grace() -> bool:
    return _stop.is_set() and _stop_at is not None and time.monotonic() >= _stop_at


def reset_stop() -> None:
    """For tests and for a worker embedded in another process."""
    global _stop_at
    _stop.clear()
    _stop_at = None


def configure(cfg: worker_config.Config) -> None:
    global LEASE_SECONDS, EXTRACT_TIMEOUT_SECONDS, JOB_BUDGET_SECONDS, SHUTDOWN_GRACE_SECONDS
    LEASE_SECONDS = cfg.lease_seconds
    EXTRACT_TIMEOUT_SECONDS = cfg.job_timeout_seconds
    JOB_BUDGET_SECONDS = cfg.job_budget_seconds
    SHUTDOWN_GRACE_SECONDS = cfg.shutdown_grace_seconds
    db.configure(cfg.database_url)


# ---------------------------------------------------------------- logging

# The job being worked on, added to every log line from this thread.
_job_fields: contextvars.ContextVar[dict[str, object] | None] = contextvars.ContextVar(
    "ingest_job", default=None
)
_LOG_FIELDS = ("job_id", "kind", "tenant", "document_id", "attempt")


class _JobFilter(logging.Filter):
    def filter(self, record: logging.LogRecord) -> bool:
        for key, value in (_job_fields.get() or {}).items():
            if not hasattr(record, key):
                setattr(record, key, value)
        return True


class JsonFormatter(logging.Formatter):
    """One JSON object per line: time (UTC), level, logger, message and job fields."""

    converter = time.gmtime

    def format(self, record: logging.LogRecord) -> str:
        out: dict[str, object] = {
            "time": self.formatTime(record, "%Y-%m-%dT%H:%M:%S") + f".{int(record.msecs):03d}Z",
            "level": record.levelname.lower(),
            "logger": record.name,
            "msg": record.getMessage(),
        }
        for key in _LOG_FIELDS:
            value = getattr(record, key, None)
            if value not in (None, ""):
                out[key] = value
        if record.exc_info:
            out["error"] = self.formatException(record.exc_info)
        return json.dumps(out, default=str)


def setup_logging(fmt: str) -> None:
    handler = logging.StreamHandler(sys.stderr)
    if fmt == "json":
        formatter: logging.Formatter = JsonFormatter()
    else:
        formatter = logging.Formatter("%(levelname)s %(message)s")
    handler.setFormatter(formatter)
    handler.addFilter(_JobFilter())
    root = logging.getLogger()
    root.handlers[:] = [handler]
    root.setLevel(logging.INFO)


def _fields(job: Job) -> dict[str, object]:
    return {
        "job_id": job.id,
        "kind": job.kind,
        "tenant": job.tenant_id,
        "document_id": job.document_id or None,
        "attempt": job.attempts,
    }


# The order is the fairness: fewest live leases first (a tenant whose jobs are
# already being worked on waits), then the tenant claimed longest ago (or
# never), then the oldest job. Running jobs are a handful (one per worker), so
# `busy` is tiny; the candidates come from ingest_jobs_claimable_idx and join
# documents on its primary key. SKIP LOCKED applies to the job row only.
#
# A sample_load job has no document; it carries its tenant itself, so the
# tenant is coalesce(document's, job's) throughout.
CLAIM_SQL = """
WITH busy AS (
    SELECT coalesce(d.tenant_id, r.tenant_id) AS tenant_id, count(*) AS running
    FROM ingest_jobs r
    LEFT JOIN documents d ON d.id = r.document_id
    WHERE r.status = 'running' AND r.lease_until >= now()
    GROUP BY 1
)
UPDATE ingest_jobs j
SET status = 'running',
    attempts = j.attempts + 1,
    lease_token = %(token)s,
    lease_owner = %(owner)s,
    lease_until = now() + make_interval(secs => %(lease)s),
    updated_at = now()
WHERE j.id = (
    SELECT c.id
    FROM ingest_jobs c
    LEFT JOIN documents d ON d.id = c.document_id
    LEFT JOIN busy b ON b.tenant_id = coalesce(d.tenant_id, c.tenant_id)
    LEFT JOIN ingest_tenant_turns t ON t.tenant_id = coalesce(d.tenant_id, c.tenant_id)
    WHERE (c.status = 'queued' AND (c.not_before IS NULL OR c.not_before <= now()))
       OR (c.status = 'running' AND c.lease_until < now())
    ORDER BY coalesce(b.running, 0), t.last_claimed_at NULLS FIRST, c.id
    FOR UPDATE OF c SKIP LOCKED
    LIMIT 1
)
RETURNING j.id, j.document_id, j.attempts, j.lease_token, j.kind, j.tenant_id, j.params,
          j.requested_by
"""

# Who was served last. clock_timestamp(), not now(): two claims in one
# transaction never happen, but two workers' claims can share a now().
TURN_SQL = """
INSERT INTO ingest_tenant_turns (tenant_id, last_claimed_at)
VALUES (%s, clock_timestamp())
ON CONFLICT (tenant_id) DO UPDATE SET last_claimed_at = EXCLUDED.last_claimed_at
"""


def default_owner() -> str:
    return f"{socket.gethostname()}:{os.getpid()}"


def claim(
    conn: psycopg.Connection, lease_seconds: int = LEASE_SECONDS, owner: str | None = None
) -> Job | None:
    with conn.cursor() as cur:
        cur.execute(
            CLAIM_SQL,
            {
                "token": secrets.token_hex(8),
                "owner": owner or default_owner(),
                "lease": lease_seconds,
            },
        )
        row = cur.fetchone()
        if row is None:
            conn.rollback()
            return None
        job_id, document_id, attempts, token, kind, job_tenant, params, requested_by = row

        if kind == "sample_load":
            doc = (job_tenant, "")
        else:
            cur.execute(
                "UPDATE documents SET status = 'ingesting', updated_at = now() "
                "WHERE id = %s RETURNING tenant_id, source_uri",
                (document_id,),
            )
            doc = cur.fetchone()
        if doc is not None:
            cur.execute(TURN_SQL, (doc[0],))
    conn.commit()
    job = Job(
        id=job_id,
        document_id=str(document_id) if document_id is not None else "",
        tenant_id=doc[0] if doc else "",
        source_uri=doc[1] if doc else "",
        attempts=attempts,
        token=token,
        lease_seconds=lease_seconds,
        kind=kind,
        params=params if isinstance(params, dict) else {},
        requested_by=requested_by,
    )
    if doc is None:
        # The document was deleted between enqueue and claim.
        finish_failed(conn, job, "document no longer exists", give_up=True)
        return None
    return job


def _fence(cur: psycopg.Cursor, job: Job) -> None:
    """Renew the lease, or raise LeaseLost if it is no longer ours.

    The UPDATE row-locks the job until the caller's transaction ends, so the
    lease can't be taken over between this check and the caller's writes.
    """
    cur.execute(
        "UPDATE ingest_jobs SET lease_until = now() + make_interval(secs => %s), "
        "updated_at = now() WHERE id = %s AND lease_token = %s AND status = 'running'",
        (job.lease_seconds, job.id, job.token),
    )
    if cur.rowcount != 1:
        raise LeaseLost(f"job {job.id} lease lost")


def heartbeat(conn: psycopg.Connection, job: Job) -> None:
    try:
        with conn.cursor() as cur:
            _fence(cur, job)
        conn.commit()
    except BaseException:
        conn.rollback()
        raise


class Heartbeat:
    """Renews a job's lease every third of the lease period, on its own connection.

    Python can't cancel the work thread, so losing the lease only sets `lost`:
    the work checks it between steps, and the fence on every write is what
    actually keeps a stale worker from committing.
    """

    def __init__(self, job: Job, interval: float | None = None, budget: float | None = None):
        self.job = job
        self.interval = interval if interval is not None else job.lease_seconds / 3
        # Past the budget the beat stops renewing: a worker hung somewhere the
        # child timeout doesn't cover then loses the job within one lease.
        self.budget = budget
        self.lost = threading.Event()
        self.expired = threading.Event()
        self._stop = threading.Event()
        self._started = time.monotonic()
        self._thread = threading.Thread(target=self._run, name=f"heartbeat-{job.id}", daemon=True)

    def __enter__(self) -> Heartbeat:
        self._thread.start()
        return self

    def __exit__(self, *exc: object) -> None:
        self.stop()
        self._thread.join()

    def stop(self) -> None:
        """Stop renewing. Call before committing the job's final state: a beat
        that lands after the commit finds the job done, which is not a lost lease.
        Doesn't wait for the thread, which may be blocked on the row we hold."""
        self._stop.set()

    def _run(self) -> None:
        try:
            conn = connect()
        except psycopg.Error:
            log.exception("job %s: heartbeat could not connect", self.job.id)
            return
        with conn:
            while not self._stop.wait(self.interval):
                if self.budget and time.monotonic() - self._started > self.budget:
                    log.warning(
                        "job %s: past its %gs budget, no longer renewing the lease",
                        self.job.id,
                        self.budget,
                        extra=_fields(self.job),
                    )
                    self.expired.set()
                    return
                try:
                    heartbeat(conn, self.job)
                except LeaseLost:
                    if not self._stop.is_set():
                        log.warning(
                            "job %s: lease lost during heartbeat",
                            self.job.id,
                            extra=_fields(self.job),
                        )
                        self.lost.set()
                    return
                except psycopg.Error:
                    # A blip: keep trying. If it outlasts the lease, the job moves on.
                    log.exception("job %s: heartbeat failed", self.job.id, extra=_fields(self.job))
                    if conn.broken:
                        return


def process(
    conn: psycopg.Connection, job: Job, settings: Settings, beat: Heartbeat | None = None
) -> None:
    # A local path, sample://, or s3://bucket/key, whichever storage the gateway uses.
    with local_copy(job.source_uri) as path:
        pages, chunks = extract_and_chunk(path)

    if not chunks:
        # No text at all. Recording it as failed with the report attached is
        # more useful than a "ready" document that can never answer anything.
        raise ExtractionError("no text extracted")
    if len(chunks) > MAX_CHUNKS:
        raise ExtractionError(
            f"document too large: {len(chunks)} chunks, the limit is {MAX_CHUNKS}"
        )
    quality = report(pages, chunks)

    _check(job, beat)

    texts = [c.text for c in chunks]
    # space id -> one vector per chunk, filled before any lock is taken.
    embedded: dict[int, list[list[float]]] = {}
    try:
        for attempt in range(1, SPACE_READS + 1):
            # The tenant's space, and its next one during a re-embed (vectors.py),
            # read without holding the tenant row: embedding takes seconds to
            # minutes, and the gateway's uploads and embedding switches lock
            # that row with a 2 s timeout.
            with conn.cursor() as cur:
                targets = vectors.spaces_for_write(cur, job.tenant_id, lock=False)
            conn.commit()
            for target in targets:
                if target.space.id not in embedded:
                    embedded[target.space.id] = _embed_all(conn, job, beat, target, texts)
            last = attempt == SPACE_READS
            if _write(conn, job, beat, chunks, len(pages), quality, embedded, last):
                break
    except BaseException:
        # Release the job's row lock now: the heartbeat thread may be waiting on it,
        # and the caller joins that thread before it gets to roll back.
        with contextlib.suppress(psycopg.Error):
            conn.rollback()
        raise
    log.info(
        "ingested document=%s chunks=%d pages=%d warnings=%s",
        job.document_id,
        len(chunks),
        len(pages),
        quality["warnings"],
    )


# How many times process() reads the tenant's spaces before it embeds a space
# that appeared meanwhile (a switch started mid-ingest) under the lock instead.
SPACE_READS = 3


def _embed_all(
    conn: psycopg.Connection,
    job: Job,
    beat: Heartbeat | None,
    target: vectors.Target,
    texts: list[str],
) -> list[list[float]]:
    """Every text's vector in one space, in batches, with no transaction left open."""
    out: list[list[float]] = []
    for start in range(0, len(texts), EMBED_BATCH):
        with conn.cursor() as cur:
            batch = vectors.embed(cur, [target], texts[start : start + EMBED_BATCH])
        # Renews the lease and commits a fingerprint stored on first use.
        heartbeat(conn, job)
        out.extend(batch.vectors[0])
        _check(job, beat)
    return out


def _write(
    conn: psycopg.Connection,
    job: Job,
    beat: Heartbeat | None,
    chunks: list[Chunk],
    page_count: int,
    quality: dict,
    embedded: dict[int, list[list[float]]],
    last_try: bool,
) -> bool:
    """Replace the document's chunks with the new set, in one short transaction.

    One transaction for the delete, every batch and the done mark, so a crash
    still leaves either the old chunks or exactly one new set. It holds the
    tenant row FOR SHARE (vectors.py) and reads the spaces again under it. A
    space that appeared since they were embedded means a switch started in
    between: False, so the caller embeds it outside the lock and tries again;
    on the last try it is embedded here instead.
    """
    with conn.cursor() as cur:
        _fence(cur, job)
        targets = vectors.spaces_for_write(cur, job.tenant_id)
        missing = [t for t in targets if t.space.id not in embedded]
        if missing and not last_try:
            conn.rollback()
            return False
        texts = [c.text for c in chunks]
        for target in missing:
            vecs: list[list[float]] = []
            for start in range(0, len(texts), EMBED_BATCH):
                part = texts[start : start + EMBED_BATCH]
                vecs.extend(vectors.embed(cur, [target], part).vectors[0])
                _check(job, beat)
                # The heartbeat waits on the job row this transaction holds.
                _fence(cur, job)
            embedded[target.space.id] = vecs
        delete_chunks(cur, job)
        for start in range(0, len(chunks), EMBED_BATCH):
            end = start + EMBED_BATCH
            batch = vectors.Embedded(
                targets=targets, vectors=[embedded[t.space.id][start:end] for t in targets]
            )
            write_chunks(cur, job, chunks[start:end], batch)
        mark_done(cur, job, page_count, quality)
    if beat is not None:
        beat.stop()
    conn.commit()
    return True


def extract_and_chunk(path: Path) -> tuple[list[Page], list[Chunk]]:
    """Extract and chunk, in a spawned child under a deadline when configured."""
    if EXTRACT_TIMEOUT_SECONDS > 0:
        return runner.run(path, EXTRACT_TIMEOUT_SECONDS, EXTRACT_TARGET, interrupted=past_grace)
    pages: list[Page] = extract(path)
    return pages, chunk_pages(pages)


def _check(job: Job, beat: Heartbeat | None) -> None:
    """Between steps: stop if the lease is gone, the budget spent, or shutdown is due."""
    if beat is not None and beat.lost.is_set():
        raise LeaseLost(f"job {job.id} lease lost")
    if beat is not None and beat.expired.is_set():
        raise BudgetExceeded(f"the job ran past its {beat.budget:g} s budget")
    if past_grace():
        raise Interrupted("shutdown requested")


def delete_chunks(cur: psycopg.Cursor, job: Job) -> None:
    # Re-ingesting a document replaces its chunks rather than appending, so a
    # retry after a partial failure can't double the corpus.
    cur.execute("DELETE FROM chunks WHERE document_id = %s", (job.document_id,))


def write_chunks(
    cur: psycopg.Cursor, job: Job, chunks: list[Chunk], embedded: vectors.Embedded
) -> None:
    # One statement per batch; RETURNING gives the ids the vectors key on.
    cur.execute(
        "INSERT INTO chunks (tenant_id, document_id, ord, text, page, section, acl) "
        "SELECT %s, %s, u.ord, u.text, u.page, u.section, "
        "       (SELECT acl FROM documents WHERE id = %s) "
        "FROM unnest(%s::int[], %s::text[], %s::int[], %s::text[]) AS u(ord, text, page, section) "
        "RETURNING id, ord",
        (
            job.tenant_id,
            job.document_id,
            job.document_id,
            [c.ord for c in chunks],
            [c.text for c in chunks],
            [c.page for c in chunks],
            [c.section for c in chunks],
        ),
    )
    ids = {ord_: id_ for id_, ord_ in cur.fetchall()}
    vectors.write(cur, job.tenant_id, [ids[c.ord] for c in chunks], embedded)


def mark_done(cur: psycopg.Cursor, job: Job, page_count: int, quality: dict) -> None:
    cur.execute(
        "UPDATE documents SET status = 'ready', page_count = %s, quality = %s, "
        "error = NULL, updated_at = now() WHERE id = %s",
        (page_count, Json(quality), job.document_id),
    )
    cur.execute(
        "UPDATE ingest_jobs SET status = 'done', last_error = NULL, lease_token = NULL, "
        "lease_owner = NULL, lease_until = NULL, not_before = NULL, storage_retries = 0, "
        "updated_at = now() WHERE id = %s",
        (job.id,),
    )


def finish_failed(conn: psycopg.Connection, job: Job, error: str, give_up: bool) -> None:
    try:
        with conn.cursor() as cur:
            _fence(cur, job)
            if give_up:
                cur.execute(
                    "UPDATE ingest_jobs SET status = 'failed', last_error = %s, "
                    "lease_token = NULL, lease_owner = NULL, lease_until = NULL, "
                    "updated_at = now() WHERE id = %s",
                    (error, job.id),
                )
                if job.document_id:
                    cur.execute(
                        "UPDATE documents SET status = 'failed', error = %s, updated_at = now() "
                        "WHERE id = %s",
                        (error, job.document_id),
                    )
            else:
                # Back in the queue for another attempt.
                cur.execute(
                    "UPDATE ingest_jobs SET status = 'queued', last_error = %s, "
                    "lease_token = NULL, lease_owner = NULL, lease_until = NULL, "
                    "updated_at = now() WHERE id = %s",
                    (error, job.id),
                )
        conn.commit()
    except LeaseLost:
        conn.rollback()
        log.warning("job %s: lease lost, not recording failure: %s", job.id, error)


def release(conn: psycopg.Connection, job: Job, reason: str) -> None:
    """Hand the job back to the queue on shutdown, with the attempt this claim
    took returned: stopping a worker is not the document's fault."""
    try:
        with conn.cursor() as cur:
            _fence(cur, job)
            cur.execute(
                "UPDATE ingest_jobs SET status = 'queued', attempts = GREATEST(attempts - 1, 0), "
                "lease_token = NULL, lease_owner = NULL, lease_until = NULL, "
                "updated_at = now() WHERE id = %s",
                (job.id,),
            )
            if job.document_id:
                cur.execute(
                    "UPDATE documents SET status = 'pending', updated_at = now() WHERE id = %s",
                    (job.document_id,),
                )
        conn.commit()
        log.info("job %s handed back to the queue: %s", job.id, reason)
    except LeaseLost:
        conn.rollback()
        log.warning("job %s: lease lost, nothing to hand back", job.id)


def run_sample_load(conn: psycopg.Connection, job: Job) -> None:
    """Expand the sample corpus for the job's tenant, in one fenced transaction."""
    teams = job.params.get("teams") or []
    if not isinstance(teams, list):
        teams = []
    try:
        with conn.cursor() as cur:
            _fence(cur, job)
            expanded = sample.expand(cur, job.tenant_id, [str(t) for t in teams], job.requested_by)
            cur.execute(
                "UPDATE ingest_jobs SET status = 'done', last_error = NULL, result = %s, "
                "lease_token = NULL, lease_owner = NULL, lease_until = NULL, "
                "updated_at = now() WHERE id = %s",
                (Json(expanded.result()), job.id),
            )
        conn.commit()
    except BaseException:
        with contextlib.suppress(psycopg.Error):
            conn.rollback()
        raise
    log.info(
        "sample corpus loaded: %d document(s) queued, %d already present",
        expanded.queued,
        expanded.skipped,
    )


def requeue_later(conn: psycopg.Connection, job: Job, error: str) -> None:
    """Put the job back after a storage outage, with a growing delay.

    The attempt this claim took is handed back, so an outage can't fail the
    backlog; storage_retries counts the waits for the backoff.
    """
    try:
        with conn.cursor() as cur:
            _fence(cur, job)
            cur.execute(
                "UPDATE ingest_jobs SET status = 'queued', last_error = %(error)s, "
                "attempts = GREATEST(attempts - 1, 0), "
                "not_before = now() + make_interval(secs => "
                "    LEAST(%(base)s * power(2, LEAST(storage_retries, 20)), %(cap)s)), "
                "storage_retries = storage_retries + 1, "
                "lease_token = NULL, lease_owner = NULL, lease_until = NULL, "
                "updated_at = now() WHERE id = %(id)s",
                {
                    "error": error,
                    "base": STORAGE_BACKOFF_SECONDS,
                    "cap": STORAGE_BACKOFF_MAX_SECONDS,
                    "id": job.id,
                },
            )
        conn.commit()
    except LeaseLost:
        conn.rollback()
        log.warning("job %s: lease lost, not requeueing: %s", job.id, error)


def run_once(conn: psycopg.Connection, settings: Settings) -> bool:
    """Claim and process one job. Returns False when the queue is empty."""
    if stopping():
        return False
    job = claim(conn)
    if job is None:
        return False
    token = _job_fields.set(_fields(job))
    try:
        _run_job(conn, settings, job)
    finally:
        _job_fields.reset(token)
    return True


def _run_job(conn: psycopg.Connection, settings: Settings, job: Job) -> None:
    if job.exhausted:
        # Every earlier attempt died without recording a failure (killed, OOM,
        # hung past its lease). Trying again would loop forever.
        log.warning("job %s gave up after %d attempts", job.id, job.attempts - 1)
        finish_failed(conn, job, "retries exhausted", give_up=True)
        return

    try:
        if job.is_sample_load:
            run_sample_load(conn, job)
        else:
            with Heartbeat(job, budget=JOB_BUDGET_SECONDS or None) as beat:
                process(conn, job, settings, beat)
    except LeaseLost as exc:
        # Another worker owns the job now, or the document was deleted and the
        # job with it; either way nothing more is ours to write.
        conn.rollback()
        log.warning("%s (taken over, or the document was deleted)", exc)
    except Interrupted as exc:
        # Shutting down: give the job back without using up an attempt.
        conn.rollback()
        release(conn, job, str(exc))
    except StorageUnavailable as exc:
        # The store is down or misconfigured, not the file: wait and retry.
        conn.rollback()
        log.warning("job %s: storage unavailable, retrying later: %s", job.id, exc)
        requeue_later(conn, job, str(exc))
    except ExtractionError as exc:
        # The file itself is the problem (a hang included): retrying cannot help.
        conn.rollback()
        log.warning("job %s failed permanently: %s", job.id, exc)
        finish_failed(conn, job, str(exc), give_up=True)
    except psycopg.OperationalError:
        # The connection itself is gone: nothing can be recorded on it. The
        # caller reconnects; the lease runs out and the job is claimed again.
        raise
    except Exception as exc:  # noqa: BLE001 - the worker must survive one bad job
        conn.rollback()
        give_up = job.attempts >= MAX_ATTEMPTS
        log.warning("job %s failed (attempt %d): %s", job.id, job.attempts, exc)
        finish_failed(conn, job, str(exc), give_up=give_up)


def serve(drain: bool = False) -> int:
    """Process jobs until stopped (or, with drain, until the queue is empty).

    A lost connection is retried with backoff (1 s doubling to 30 s) rather
    than ending the process; --drain gives up after DRAIN_RECONNECTS failures
    in a row. Returns the number of jobs processed.
    """
    processed = 0
    failures = 0
    delay = RECONNECT_BASE_SECONDS
    while not stopping():
        try:
            with connect() as conn:
                settings = read_settings(conn)
                conn.rollback()
                if failures:
                    log.info("database connection restored")
                failures, delay = 0, RECONNECT_BASE_SECONDS
                while not stopping():
                    # Uploads first; re-embeds use the time the queue is idle.
                    if run_once(conn, settings) or (not stopping() and reembed.run_once(conn)):
                        processed += 1
                        continue
                    if drain:
                        return processed
                    _stop.wait(IDLE_SLEEP_SECONDS)
        except (psycopg.OperationalError, psycopg.InterfaceError) as exc:
            if stopping():
                break
            failures += 1
            if drain and failures > DRAIN_RECONNECTS:
                raise
            log.warning("database connection lost (%s); reconnecting in %gs", exc, delay)
            _stop.wait(delay)
            delay = min(delay * 2, RECONNECT_MAX_SECONDS)
    return processed


def _on_signal(signum: int, _frame: FrameType | None) -> None:
    if stopping():
        # A second signal: abandon the job in hand now.
        request_stop(grace=0)
        log.warning("second %s: handing the current job back now", signal.Signals(signum).name)
        return
    request_stop()
    log.info(
        "%s: finishing the current job for up to %gs, then stopping",
        signal.Signals(signum).name,
        SHUTDOWN_GRACE_SECONDS,
    )


def main() -> None:
    parser = argparse.ArgumentParser(description="Conduit ingest worker")
    parser.add_argument(
        "--drain", action="store_true", help="process the queue once, then exit (job runners)"
    )
    args = parser.parse_args()
    try:
        cfg = worker_config.load()
    except worker_config.ConfigError as exc:
        logging.basicConfig(level=logging.INFO, format="%(levelname)s %(message)s")
        log.error("%s", exc)
        raise SystemExit(2) from None
    setup_logging(cfg.log_format)
    configure(cfg)
    reset_stop()
    signal.signal(signal.SIGTERM, _on_signal)
    signal.signal(signal.SIGINT, _on_signal)

    with connect() as conn:
        why = db.privileged(conn)
        settings = read_settings(conn)
        conn.rollback()
    if why:
        if not cfg.dev:
            log.error(
                "database role: %s, so the append-only triggers do not bind it; connect as "
                "the runtime login (conduit_ingest_login, docs/DEPLOYMENT.md), or set "
                "CONDUIT_DEV=1 on a laptop",
                why,
            )
            raise SystemExit(2)
        log.warning(
            "INSECURE: the worker connects as a privileged role (CONDUIT_DEV=1): %s; "
            "use conduit_ingest_login outside a laptop",
            why,
        )
    log.info(
        "worker started model=%s dim=%d config=%s",
        settings.embedding_model,
        settings.embedding_dim,
        json.dumps(cfg.summary()),
    )
    processed = serve(drain=args.drain)
    if stopping():
        log.info("stopped after %d job(s)", processed)
    elif args.drain:
        log.info("queue empty, processed %d job(s)", processed)


if __name__ == "__main__":
    main()
