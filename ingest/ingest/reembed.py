"""Move a workspace to another embedding space without stopping its search (ADR-009).

    uv run python -m ingest.reembed --tenant acme --space leaf-ir-768
    uv run python -m ingest.reembed --all-tenants --space leaf-ir-768 --drain

A switch sets tenants.embedding_space_next and queues one reembed_jobs row per
ready document (here, or from Settings in the web app through the gateway).
The worker runs those jobs when its ingest queue is idle (worker.main): each
reads a document's existing chunks, embeds them in the new space and upserts
chunk_embeddings. No re-extraction, no new chunks. Meanwhile new uploads are
written to both spaces (vectors.spaces_for_write) and every search still reads
the old one.

The job that finishes last flips the tenant in the same transaction: active
becomes the new space, next is cleared, and the old space's vectors for that
tenant are deleted. A failed document stops the flip; Settings shows it and
"retry" requeues it, or the switch is cancelled.

Claims are leased and fenced like ingest jobs and fair across tenants (the
tenant with the fewest running jobs, then the one served longest ago, shared
with ingest through ingest_tenant_turns). Embedding happens outside any
transaction, in batches with a lease renewal between them; the write takes
the tenant row FOR UPDATE, then the job row, the same order as the gateway's
switch and cancel, so they never deadlock.
"""

from __future__ import annotations

import argparse
import logging
import os
import secrets
import socket
import sys
import time
from dataclasses import dataclass

import psycopg

from ingest import vectors
from ingest.db import connect
from ingest.embed import EmbedderUnavailable
from ingest.extract import ExtractionError

log = logging.getLogger("ingest.reembed")

LEASE_SECONDS = int(os.environ.get("REEMBED_LEASE_SECONDS", "120"))
MAX_ATTEMPTS = 3
BATCH = 256
BACKOFF_SECONDS = 5.0
BACKOFF_MAX_SECONDS = 300.0


class LeaseLost(Exception):
    """Someone else owns the job now, or it was cancelled (the row is gone)."""


class UnknownWorkspace(ValueError):
    """No tenants row for the workspace: nothing to move."""


@dataclass(frozen=True)
class Job:
    id: int
    tenant_id: str
    document_id: str
    target_space: int
    attempts: int
    token: str


# --- queueing ---------------------------------------------------------------


@dataclass(frozen=True)
class Queued:
    tenant: str
    active: int
    target: int
    documents: int
    flipped: bool


def enqueue(conn: psycopg.Connection, tenant: str, space_name: str) -> Queued:
    """Start moving tenant to space_name (the CLI's half of the gateway's switch).

    Moving to the space it already searches is a no-op, or cancels a switch in
    progress. Moving to the space it is already moving to retries failures.
    Only workspaces that exist are moved (UnknownWorkspace otherwise): the
    worker's login, which the CLI runs as, can't create tenants, and a new
    workspace starts in the instance default anyway.
    """
    with conn.cursor() as cur:
        target = vectors.space_by_name(cur, space_name)
        cur.execute("SELECT 1 FROM tenants WHERE id = %s FOR UPDATE", (tenant,))
        if cur.fetchone() is None:
            conn.rollback()
            raise UnknownWorkspace(f"no workspace {tenant!r}")
        active, nxt = vectors.tenant_spaces(cur, tenant, lock=False)
        if target.id == active:
            if nxt is not None:
                _cancel(cur, tenant, nxt)
            conn.commit()
            return Queued(tenant, active, target.id, 0, False)
        if nxt == target.id:
            cur.execute(
                "UPDATE reembed_jobs SET status = 'queued', attempts = 0, retries = 0, "
                "not_before = NULL, last_error = NULL, updated_at = now() "
                "WHERE tenant_id = %s AND target_space = %s AND status = 'failed'",
                (tenant, target.id),
            )
            conn.commit()
            return Queued(tenant, active, target.id, cur.rowcount, False)
        if nxt is not None:
            _cancel(cur, tenant, nxt)
        cur.execute(
            "INSERT INTO reembed_jobs (tenant_id, document_id, target_space) "
            "SELECT tenant_id, id, %s FROM documents WHERE tenant_id = %s AND status = 'ready' "
            "ON CONFLICT (document_id, target_space) WHERE status IN ('queued', 'running') "
            "DO NOTHING",
            (target.id, tenant),
        )
        n = cur.rowcount
        if n == 0:
            cur.execute(
                "UPDATE tenants SET embedding_space = %s, embedding_space_next = NULL "
                "WHERE id = %s",
                (target.id, tenant),
            )
            cur.execute(
                "DELETE FROM chunk_embeddings WHERE tenant_id = %s AND space = %s", (tenant, active)
            )
        else:
            # Pinned: a change of the instance default meanwhile doesn't move it.
            cur.execute(
                "UPDATE tenants SET embedding_space = %s, embedding_space_next = %s WHERE id = %s",
                (active, target.id, tenant),
            )
    conn.commit()
    return Queued(tenant, active, target.id, n, n == 0)


def _cancel(cur: psycopg.Cursor, tenant: str, nxt: int) -> None:
    cur.execute(
        "DELETE FROM reembed_jobs WHERE tenant_id = %s AND target_space = %s", (tenant, nxt)
    )
    cur.execute("DELETE FROM chunk_embeddings WHERE tenant_id = %s AND space = %s", (tenant, nxt))
    cur.execute("UPDATE tenants SET embedding_space_next = NULL WHERE id = %s", (tenant,))


# --- running ----------------------------------------------------------------

CLAIM_SQL = """
WITH busy AS (
    SELECT tenant_id, count(*) AS running
    FROM reembed_jobs
    WHERE status = 'running' AND lease_until >= now()
    GROUP BY tenant_id
)
UPDATE reembed_jobs j
SET status = 'running',
    attempts = j.attempts + 1,
    lease_token = %(token)s,
    lease_owner = %(owner)s,
    lease_until = now() + make_interval(secs => %(lease)s),
    updated_at = now()
WHERE j.id = (
    SELECT c.id
    FROM reembed_jobs c
    LEFT JOIN busy b ON b.tenant_id = c.tenant_id
    LEFT JOIN ingest_tenant_turns t ON t.tenant_id = c.tenant_id
    WHERE (c.status = 'queued' AND (c.not_before IS NULL OR c.not_before <= now()))
       OR (c.status = 'running' AND c.lease_until < now())
    ORDER BY coalesce(b.running, 0), t.last_claimed_at NULLS FIRST, c.id
    FOR UPDATE OF c SKIP LOCKED
    LIMIT 1
)
RETURNING j.id, j.tenant_id, j.document_id, j.target_space, j.attempts, j.lease_token
"""

TURN_SQL = """
INSERT INTO ingest_tenant_turns (tenant_id, last_claimed_at)
VALUES (%s, clock_timestamp())
ON CONFLICT (tenant_id) DO UPDATE SET last_claimed_at = EXCLUDED.last_claimed_at
"""


def claim(conn: psycopg.Connection, lease_seconds: int = LEASE_SECONDS) -> Job | None:
    with conn.cursor() as cur:
        cur.execute(
            CLAIM_SQL,
            {
                "token": secrets.token_hex(8),
                "owner": f"{socket.gethostname()}:{os.getpid()}",
                "lease": lease_seconds,
            },
        )
        row = cur.fetchone()
        if row is None:
            conn.rollback()
            return None
        cur.execute(TURN_SQL, (row[1],))
    conn.commit()
    return Job(
        id=row[0],
        tenant_id=row[1],
        document_id=str(row[2]),
        target_space=row[3],
        attempts=row[4],
        token=row[5],
    )


def _fence(cur: psycopg.Cursor, job: Job, lease_seconds: int = LEASE_SECONDS) -> None:
    cur.execute(
        "UPDATE reembed_jobs SET lease_until = now() + make_interval(secs => %s), "
        "updated_at = now() WHERE id = %s AND lease_token = %s AND status = 'running'",
        (lease_seconds, job.id, job.token),
    )
    if cur.rowcount != 1:
        raise LeaseLost(f"re-embed job {job.id} lease lost")


def _renew(conn: psycopg.Connection, job: Job) -> None:
    try:
        with conn.cursor() as cur:
            _fence(cur, job)
        conn.commit()
    except BaseException:
        conn.rollback()
        raise


def process(conn: psycopg.Connection, job: Job) -> bool:
    """Embed one document in the job's space. Returns True if it flipped the tenant."""
    with conn.cursor() as cur:
        _fence(cur, job)
        active, nxt = vectors.tenant_spaces(cur, job.tenant_id, lock=False)
        spaces = vectors.load_spaces(cur)
        cur.execute(
            "SELECT id, text FROM chunks WHERE document_id = %s ORDER BY ord", (job.document_id,)
        )
        rows = cur.fetchall()
        target = None
        if nxt == job.target_space:
            space = spaces[job.target_space]
            target = vectors.Target(space, vectors.embedder_for(cur, job.tenant_id, space))
    conn.commit()

    batches: list[tuple[list[int], vectors.Embedded]] = []
    if target is not None:
        for start in range(0, len(rows), BATCH):
            part = rows[start : start + BATCH]
            with conn.cursor() as cur:
                embedded = vectors.embed(cur, [target], [r[1] for r in part])
            conn.commit()  # a fingerprint stored on first use
            batches.append(([r[0] for r in part], embedded))
            _renew(conn, job)

    with conn.cursor() as cur:
        # The tenant first, then the job: the gateway's switch and cancel lock
        # in the same order.
        cur.execute("SELECT 1 FROM tenants WHERE id = %s FOR UPDATE", (job.tenant_id,))
        _fence(cur, job)
        active, nxt = vectors.tenant_spaces(cur, job.tenant_id, lock=False)
        if target is not None and nxt == job.target_space:
            for ids, embedded in batches:
                # Chunks replaced by a re-ingest in the meantime are skipped:
                # that ingest wrote its new chunks to both spaces already.
                cur.execute("SELECT id FROM chunks WHERE id = ANY(%s)", (ids,))
                alive = {r[0] for r in cur.fetchall()}
                keep = [i for i, cid in enumerate(ids) if cid in alive]
                if keep:
                    vectors.write(
                        cur,
                        job.tenant_id,
                        [ids[i] for i in keep],
                        vectors.Embedded(
                            targets=embedded.targets,
                            vectors=[[embedded.vectors[0][i] for i in keep]],
                        ),
                    )
        cur.execute(
            "UPDATE reembed_jobs SET status = 'done', last_error = NULL, lease_token = NULL, "
            "lease_owner = NULL, lease_until = NULL, not_before = NULL, updated_at = now() "
            "WHERE id = %s",
            (job.id,),
        )
        flipped = nxt == job.target_space and _maybe_flip(
            cur, job.tenant_id, active, job.target_space
        )
    conn.commit()
    return flipped


def _maybe_flip(cur: psycopg.Cursor, tenant: str, active: int, target: int) -> bool:
    """Flip when no job for (tenant, target) is left undone. Caller holds the tenant row."""
    cur.execute(
        "SELECT count(*) FROM reembed_jobs WHERE tenant_id = %s AND target_space = %s "
        "AND status <> 'done'",
        (tenant, target),
    )
    row = cur.fetchone()
    if row is None or row[0] > 0:
        return False
    cur.execute(
        "UPDATE tenants SET embedding_space = %s, embedding_space_next = NULL WHERE id = %s",
        (target, tenant),
    )
    cur.execute(
        "DELETE FROM chunk_embeddings WHERE tenant_id = %s AND space = %s", (tenant, active)
    )
    log.info("tenant %s now searches space %d (was %d)", tenant, target, active)
    return True


def _finish(conn: psycopg.Connection, job: Job, error: str, state: str) -> None:
    """state: 'failed' (permanent), 'queued' (retry) or 'later' (backoff)."""
    try:
        with conn.cursor() as cur:
            _fence(cur, job)
            if state == "later":
                cur.execute(
                    "UPDATE reembed_jobs SET status = 'queued', last_error = %(e)s, "
                    "attempts = GREATEST(attempts - 1, 0), "
                    "not_before = now() + make_interval(secs => "
                    "    LEAST(%(base)s * power(2, LEAST(retries, 20)), %(cap)s)), "
                    "retries = retries + 1, lease_token = NULL, lease_owner = NULL, "
                    "lease_until = NULL, updated_at = now() WHERE id = %(id)s",
                    {"e": error, "base": BACKOFF_SECONDS, "cap": BACKOFF_MAX_SECONDS, "id": job.id},
                )
            else:
                cur.execute(
                    "UPDATE reembed_jobs SET status = %s, last_error = %s, lease_token = NULL, "
                    "lease_owner = NULL, lease_until = NULL, updated_at = now() WHERE id = %s",
                    (state, error, job.id),
                )
        conn.commit()
    except LeaseLost:
        conn.rollback()


def run_once(conn: psycopg.Connection) -> bool:
    """Claim and run one re-embed job. False when there is none."""
    job = claim(conn)
    if job is None:
        return False
    if job.attempts > MAX_ATTEMPTS:
        _finish(conn, job, "retries exhausted", "failed")
        return True
    try:
        process(conn, job)
    except LeaseLost as exc:
        conn.rollback()
        log.warning("%s (taken over, cancelled, or the document was deleted)", exc)
    except EmbedderUnavailable as exc:
        conn.rollback()
        log.warning("re-embed job %s: embedder unavailable, retrying later: %s", job.id, exc)
        _finish(conn, job, str(exc), "later")
    except ExtractionError as exc:
        # EmbeddingRejected: the provider refused the key, or the shape is wrong.
        conn.rollback()
        log.warning("re-embed job %s failed: %s", job.id, exc)
        _finish(conn, job, str(exc), "failed")
    except Exception as exc:  # noqa: BLE001 - one bad job must not stop the worker
        conn.rollback()
        log.warning("re-embed job %s failed (attempt %d): %s", job.id, job.attempts, exc)
        _finish(conn, job, str(exc), "failed" if job.attempts >= MAX_ATTEMPTS else "queued")
    return True


def drain(conn: psycopg.Connection) -> int:
    n = 0
    while run_once(conn):
        n += 1
    return n


def status(conn: psycopg.Connection, tenant: str) -> dict:
    with conn.cursor() as cur:
        active, nxt = vectors.tenant_spaces(cur, tenant, lock=False)
        spaces = vectors.load_spaces(cur)
        cur.execute(
            "SELECT status, count(*) FROM reembed_jobs WHERE tenant_id = %s AND target_space = %s "
            "GROUP BY status",
            (tenant, nxt if nxt is not None else -1),
        )
        counts = dict(cur.fetchall())
    conn.rollback()
    return {
        "tenant": tenant,
        "active": spaces[active].name,
        "next": spaces[nxt].name if nxt is not None else None,
        "jobs": counts,
    }


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Move workspaces to another embedding space")
    who = parser.add_mutually_exclusive_group(required=True)
    who.add_argument("--tenant", action="append", help="workspace id (repeatable)")
    who.add_argument("--all-tenants", action="store_true", help="every workspace")
    parser.add_argument("--space", required=True, help="space name, e.g. leaf-ir-768")
    parser.add_argument(
        "--drain",
        action="store_true",
        help="then run the re-embed queue here until it is empty (instead of the worker)",
    )
    args = parser.parse_args(argv)
    logging.basicConfig(level=logging.INFO, format="%(levelname)s %(message)s")

    with connect() as conn:
        if args.all_tenants:
            with conn.cursor() as cur:
                cur.execute("SELECT id FROM tenants ORDER BY id")
                tenants = [r[0] for r in cur.fetchall()]
            conn.rollback()
        else:
            tenants = args.tenant
        unknown: list[str] = []
        try:
            for tenant in tenants:
                try:
                    q = enqueue(conn, tenant, args.space)
                except UnknownWorkspace:
                    unknown.append(tenant)
                    continue
                what = (
                    "switched (no documents)" if q.flipped else f"{q.documents} document(s) queued"
                )
                log.info("tenant %s: %s", tenant, what)
        except ValueError as exc:
            print(f"error: {exc}", file=sys.stderr)
            return 2
        tenants = [t for t in tenants if t not in unknown]
        if args.drain:
            start = time.monotonic()
            n = drain(conn)
            log.info("ran %d re-embed job(s) in %.1fs", n, time.monotonic() - start)
            for tenant in tenants:
                log.info("%s", status(conn, tenant))
    if unknown:
        print(f"error: no such workspace: {', '.join(unknown)} (nothing moved)", file=sys.stderr)
        return 2
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
