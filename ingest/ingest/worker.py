"""The ingest worker: claim a job, process the document, write chunks.

Durability comes from the queue, not from this process. A job is claimed with
FOR UPDATE SKIP LOCKED under a lease, so two workers never take the same job and
a worker that dies mid-document loses nothing: its lease expires and the job is
claimable again. Writing chunks and marking the job done happen in one
transaction, so a crash can leave a job to be retried but never a half-ingested
document that looks ready.

    uv run python -m ingest.worker --drain    process everything queued, then exit
    uv run python -m ingest.worker            poll forever
"""

from __future__ import annotations

import argparse
import logging
import time
from dataclasses import dataclass
from pathlib import Path

import psycopg
from psycopg.types.json import Json

from ingest.chunk import chunk_pages
from ingest.db import Settings, connect, read_settings
from ingest.embed import get_embedder, to_pgvector
from ingest.extract import ExtractionError, Page, extract
from ingest.quality import report

log = logging.getLogger("ingest.worker")

LEASE_SECONDS = 300
MAX_ATTEMPTS = 3
IDLE_SLEEP_SECONDS = 2.0


@dataclass(frozen=True)
class Job:
    id: int
    document_id: str
    tenant_id: str
    source_uri: str
    attempts: int


CLAIM_SQL = """
UPDATE ingest_jobs j
SET status = 'running',
    attempts = j.attempts + 1,
    lease_until = now() + make_interval(secs => %(lease)s),
    updated_at = now()
WHERE j.id = (
    SELECT id
    FROM ingest_jobs
    WHERE status = 'queued'
       OR (status = 'running' AND lease_until < now())
    ORDER BY id
    FOR UPDATE SKIP LOCKED
    LIMIT 1
)
RETURNING j.id, j.document_id, j.attempts
"""


def claim(conn: psycopg.Connection) -> Job | None:
    with conn.cursor() as cur:
        cur.execute(CLAIM_SQL, {"lease": LEASE_SECONDS})
        row = cur.fetchone()
        if row is None:
            conn.rollback()
            return None
        job_id, document_id, attempts = row

        cur.execute(
            "UPDATE documents SET status = 'ingesting', updated_at = now() "
            "WHERE id = %s RETURNING tenant_id, source_uri",
            (document_id,),
        )
        doc = cur.fetchone()
    if doc is None:
        # The document was deleted between enqueue and claim.
        finish_failed(conn, job_id, "document no longer exists", give_up=True)
        return None
    conn.commit()
    return Job(
        id=job_id,
        document_id=str(document_id),
        tenant_id=doc[0],
        source_uri=doc[1],
        attempts=attempts,
    )


def process(conn: psycopg.Connection, job: Job, settings: Settings) -> None:
    path = Path(job.source_uri)
    pages: list[Page] = extract(path)
    chunks = chunk_pages(pages)
    quality = report(pages, chunks)

    if not chunks:
        # No text at all. Recording it as failed with the report attached is
        # more useful than a "ready" document that can never answer anything.
        raise ExtractionError("no text extracted")

    embedder = get_embedder(settings.embedding_model, settings.embedding_dim)
    vectors = embedder.embed([c.text for c in chunks])

    with conn.cursor() as cur:
        # Re-ingesting a document replaces its chunks rather than appending,
        # so a retry after a partial failure can't double the corpus.
        cur.execute("DELETE FROM chunks WHERE document_id = %s", (job.document_id,))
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
        cur.execute(
            "UPDATE documents SET status = 'ready', page_count = %s, quality = %s, "
            "error = NULL, updated_at = now() WHERE id = %s",
            (len(pages), Json(quality), job.document_id),
        )
        cur.execute(
            "UPDATE ingest_jobs SET status = 'done', last_error = NULL, updated_at = now() "
            "WHERE id = %s",
            (job.id,),
        )
    conn.commit()
    log.info(
        "ingested document=%s chunks=%d pages=%d warnings=%s",
        job.document_id,
        len(chunks),
        len(pages),
        quality["warnings"],
    )


def finish_failed(conn: psycopg.Connection, job_id: int, error: str, give_up: bool) -> None:
    with conn.cursor() as cur:
        if give_up:
            cur.execute(
                "UPDATE ingest_jobs SET status = 'failed', last_error = %s, updated_at = now() "
                "WHERE id = %s RETURNING document_id",
                (error, job_id),
            )
            row = cur.fetchone()
            if row is not None:
                cur.execute(
                    "UPDATE documents SET status = 'failed', error = %s, updated_at = now() "
                    "WHERE id = %s",
                    (error, row[0]),
                )
        else:
            # Back in the queue for another attempt.
            cur.execute(
                "UPDATE ingest_jobs SET status = 'queued', lease_until = NULL, last_error = %s, "
                "updated_at = now() WHERE id = %s",
                (error, job_id),
            )
    conn.commit()


def run_once(conn: psycopg.Connection, settings: Settings) -> bool:
    """Claim and process one job. Returns False when the queue is empty."""
    job = claim(conn)
    if job is None:
        return False

    try:
        process(conn, job, settings)
    except ExtractionError as exc:
        # The file itself is the problem: retrying cannot help.
        conn.rollback()
        log.warning("job %s failed permanently: %s", job.id, exc)
        finish_failed(conn, job.id, str(exc), give_up=True)
    except Exception as exc:  # noqa: BLE001 - the worker must survive one bad job
        conn.rollback()
        give_up = job.attempts >= MAX_ATTEMPTS
        log.warning("job %s failed (attempt %d): %s", job.id, job.attempts, exc)
        finish_failed(conn, job.id, str(exc), give_up=give_up)
    return True


def main() -> None:
    parser = argparse.ArgumentParser(description="Conduit ingest worker")
    parser.add_argument(
        "--drain", action="store_true", help="process the queue once, then exit (Cloud Run job)"
    )
    args = parser.parse_args()
    logging.basicConfig(level=logging.INFO, format="%(levelname)s %(message)s")

    with connect() as conn:
        settings = read_settings(conn)
        log.info("worker started model=%s dim=%d", settings.embedding_model, settings.embedding_dim)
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
