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

    uv run python -m ingest.worker --drain    process everything queued, then exit
    uv run python -m ingest.worker            poll forever
"""

from __future__ import annotations

import argparse
import contextlib
import logging
import os
import secrets
import socket
import threading
import time
from collections.abc import Sequence
from dataclasses import dataclass

import psycopg
from psycopg.types.json import Json

from ingest.chunk import Chunk, chunk_pages
from ingest.db import Settings, connect, read_settings
from ingest.embed import get_embedder, to_pgvector
from ingest.extract import ExtractionError, Page, extract
from ingest.quality import report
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


class LeaseLost(Exception):
    """This worker no longer owns the job. Stop, and write nothing more for it."""


@dataclass(frozen=True)
class Job:
    id: int
    document_id: str
    tenant_id: str
    source_uri: str
    attempts: int
    token: str
    lease_seconds: int

    @property
    def exhausted(self) -> bool:
        return self.attempts > MAX_ATTEMPTS


# The order is the fairness: fewest live leases first (a tenant whose jobs are
# already being worked on waits), then the tenant claimed longest ago (or
# never), then the oldest job. Running jobs are a handful (one per worker), so
# `busy` is tiny; the candidates come from ingest_jobs_claimable_idx and join
# documents on its primary key. SKIP LOCKED applies to the job row only.
CLAIM_SQL = """
WITH busy AS (
    SELECT d.tenant_id, count(*) AS running
    FROM ingest_jobs r
    JOIN documents d ON d.id = r.document_id
    WHERE r.status = 'running' AND r.lease_until >= now()
    GROUP BY d.tenant_id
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
    JOIN documents d ON d.id = c.document_id
    LEFT JOIN busy b ON b.tenant_id = d.tenant_id
    LEFT JOIN ingest_tenant_turns t ON t.tenant_id = d.tenant_id
    WHERE (c.status = 'queued' AND (c.not_before IS NULL OR c.not_before <= now()))
       OR (c.status = 'running' AND c.lease_until < now())
    ORDER BY coalesce(b.running, 0), t.last_claimed_at NULLS FIRST, c.id
    FOR UPDATE OF c SKIP LOCKED
    LIMIT 1
)
RETURNING j.id, j.document_id, j.attempts, j.lease_token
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
        job_id, document_id, attempts, token = row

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
        document_id=str(document_id),
        tenant_id=doc[0] if doc else "",
        source_uri=doc[1] if doc else "",
        attempts=attempts,
        token=token,
        lease_seconds=lease_seconds,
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

    def __init__(self, job: Job, interval: float | None = None):
        self.job = job
        self.interval = interval if interval is not None else job.lease_seconds / 3
        self.lost = threading.Event()
        self._stop = threading.Event()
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
                try:
                    heartbeat(conn, self.job)
                except LeaseLost:
                    if not self._stop.is_set():
                        log.warning("job %s: lease lost during heartbeat", self.job.id)
                        self.lost.set()
                    return
                except psycopg.Error:
                    # A blip: keep trying. If it outlasts the lease, the job moves on.
                    log.exception("job %s: heartbeat failed", self.job.id)
                    if conn.broken:
                        return


def process(
    conn: psycopg.Connection, job: Job, settings: Settings, beat: Heartbeat | None = None
) -> None:
    # A local path or s3://bucket/key, whichever storage the gateway uses.
    with local_copy(job.source_uri) as path:
        pages: list[Page] = extract(path)
    chunks = chunk_pages(pages)

    if not chunks:
        # No text at all. Recording it as failed with the report attached is
        # more useful than a "ready" document that can never answer anything.
        raise ExtractionError("no text extracted")
    if len(chunks) > MAX_CHUNKS:
        raise ExtractionError(
            f"document too large: {len(chunks)} chunks, the limit is {MAX_CHUNKS}"
        )
    quality = report(pages, chunks)

    embedder = get_embedder(settings.embedding_model, settings.embedding_dim)

    if beat is not None and beat.lost.is_set():
        raise LeaseLost(f"job {job.id} lease lost")

    try:
        with conn.cursor() as cur:
            # One transaction for the delete, every batch and the done mark, so
            # a crash still leaves either the old chunks or exactly one new set.
            _fence(cur, job)
            delete_chunks(cur, job)
            for start in range(0, len(chunks), EMBED_BATCH):
                batch = chunks[start : start + EMBED_BATCH]
                vectors = embedder.embed([c.text for c in batch])
                if beat is not None and beat.lost.is_set():
                    raise LeaseLost(f"job {job.id} lease lost")
                # The heartbeat waits on the row lock this transaction holds,
                # so renew the lease here instead.
                _fence(cur, job)
                write_chunks(cur, job, batch, vectors)
            mark_done(cur, job, len(pages), quality)
        if beat is not None:
            beat.stop()
        conn.commit()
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


def delete_chunks(cur: psycopg.Cursor, job: Job) -> None:
    # Re-ingesting a document replaces its chunks rather than appending, so a
    # retry after a partial failure can't double the corpus.
    cur.execute("DELETE FROM chunks WHERE document_id = %s", (job.document_id,))


def write_chunks(
    cur: psycopg.Cursor, job: Job, chunks: list[Chunk], vectors: Sequence[list[float]]
) -> None:
    cur.executemany(
        "INSERT INTO chunks (tenant_id, document_id, ord, text, page, section, acl, embedding) "
        "VALUES (%s, %s, %s, %s, %s, %s, "
        "        (SELECT acl FROM documents WHERE id = %s), %s::vector)",
        [
            (
                job.tenant_id,
                job.document_id,
                c.ord,
                c.text,
                c.page,
                c.section,
                job.document_id,
                to_pgvector(v),
            )
            for c, v in zip(chunks, vectors, strict=True)
        ],
    )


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
    job = claim(conn)
    if job is None:
        return False

    if job.exhausted:
        # Every earlier attempt died without recording a failure (killed, OOM,
        # hung past its lease). Trying again would loop forever.
        log.warning("job %s gave up after %d attempts", job.id, job.attempts - 1)
        finish_failed(conn, job, "retries exhausted", give_up=True)
        return True

    try:
        with Heartbeat(job) as beat:
            process(conn, job, settings, beat)
    except LeaseLost as exc:
        # Another worker owns the job now, or the document was deleted and the
        # job with it; either way nothing more is ours to write.
        conn.rollback()
        log.warning("%s (taken over, or the document was deleted)", exc)
    except StorageUnavailable as exc:
        # The store is down or misconfigured, not the file: wait and retry.
        conn.rollback()
        log.warning("job %s: storage unavailable, retrying later: %s", job.id, exc)
        requeue_later(conn, job, str(exc))
    except ExtractionError as exc:
        # The file itself is the problem: retrying cannot help.
        conn.rollback()
        log.warning("job %s failed permanently: %s", job.id, exc)
        finish_failed(conn, job, str(exc), give_up=True)
    except Exception as exc:  # noqa: BLE001 - the worker must survive one bad job
        conn.rollback()
        give_up = job.attempts >= MAX_ATTEMPTS
        log.warning("job %s failed (attempt %d): %s", job.id, job.attempts, exc)
        finish_failed(conn, job, str(exc), give_up=give_up)
    return True


def main() -> None:
    parser = argparse.ArgumentParser(description="Conduit ingest worker")
    parser.add_argument(
        "--drain", action="store_true", help="process the queue once, then exit (job runners)"
    )
    args = parser.parse_args()
    logging.basicConfig(level=logging.INFO, format="%(levelname)s %(message)s")

    with connect() as conn:
        settings = read_settings(conn)
        log.info(
            "worker started model=%s dim=%d lease=%ds",
            settings.embedding_model,
            settings.embedding_dim,
            LEASE_SECONDS,
        )
        processed = 0
        while True:
            if run_once(conn, settings):
                processed += 1
                continue
            if args.drain:
                log.info("queue empty, processed %d job(s)", processed)
                return
            time.sleep(IDLE_SLEEP_SECONDS)


if __name__ == "__main__":
    main()
