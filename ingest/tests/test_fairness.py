# ruff: noqa: F811 - the shared fixtures are imported from test_worker
"""The fair claim across tenants, and a document deleted while it is ingested.

The database tests need DATABASE_URL (see test_worker.py) and skip without it.
"""

from __future__ import annotations

import threading
import uuid
from collections.abc import Iterator
from pathlib import Path

import psycopg
import pytest

from ingest import worker
from ingest.db import connect
from ingest.worker import claim, run_once
from tests.test_worker import (  # noqa: F401 - fixtures
    add_document,
    conn,
    settings,
    tenant,
)


@pytest.fixture
def second_tenant(settings) -> Iterator[str]:
    tenant_id = f"test_{uuid.uuid4().hex[:8]}"
    with connect() as c, c.cursor() as cur:
        cur.execute("INSERT INTO tenants (id, name) VALUES (%s, %s)", (tenant_id, tenant_id))
        c.commit()
    yield tenant_id
    with connect() as c, c.cursor() as cur:
        cur.execute("DELETE FROM tenants WHERE id = %s", (tenant_id,))
        c.commit()


def _backlog(conn: psycopg.Connection, tenant: str, tmp_path: Path, n: int) -> list[str]:
    docs = []
    for i in range(n):
        path = tmp_path / f"{tenant}-{i}.md"
        path.write_text(f"# Note {i}\n\nBacklog item {i} for {tenant}.\n")
        docs.append(add_document(conn, tenant, path))
    return docs


def test_a_small_tenant_is_not_stuck_behind_a_backlog(conn, tenant, second_tenant, tmp_path):
    # tenant uploads 20 files first; second_tenant uploads one afterwards, so
    # FIFO would claim it 21st.
    _backlog(conn, tenant, tmp_path, 20)
    (small,) = _backlog(conn, second_tenant, tmp_path, 1)

    with connect() as other:
        first = claim(conn)
        second = claim(other)
    assert first is not None and second is not None
    claimed = {first.document_id, second.document_id}
    assert small in claimed, "the single job must be claimed within the first two claims"


def test_one_worker_alternates_between_tenants(conn, tenant, second_tenant, tmp_path, settings):
    # One worker finishes each job before claiming the next, so nothing is
    # running at claim time: the turn order alone must interleave the tenants.
    _backlog(conn, tenant, tmp_path, 5)
    _backlog(conn, second_tenant, tmp_path, 2)

    order = []
    for _ in range(4):
        job = claim(conn)
        assert job is not None
        order.append(job.tenant_id)
        with conn.cursor() as cur:
            cur.execute(
                "UPDATE ingest_jobs SET status = 'done', lease_token = NULL WHERE id = %s",
                (job.id,),
            )
        conn.commit()
    assert order == [tenant, second_tenant, tenant, second_tenant]


def test_the_fair_claim_still_respects_not_before_and_leases(conn, tenant, second_tenant, tmp_path):
    (waiting,) = _backlog(conn, second_tenant, tmp_path, 1)
    (ready,) = _backlog(conn, tenant, tmp_path, 1)
    with conn.cursor() as cur:
        # second_tenant has never been served, so it would win, but its only
        # job is backing off.
        cur.execute(
            "UPDATE ingest_jobs SET not_before = now() + interval '1 hour' WHERE document_id = %s",
            (waiting,),
        )
    conn.commit()
    job = claim(conn)
    assert job is not None and job.document_id == ready
    # A live lease is not claimable; the backing-off job still waits.
    assert claim(conn) is None


def _delete_like_the_gateway(document_id: str) -> None:
    """gateway/internal/store/deletions.go: lock the jobs, then delete the document."""
    with connect() as c, c.cursor() as cur:
        cur.execute("SET lock_timeout = '10s'")
        cur.execute("SELECT id FROM ingest_jobs WHERE document_id = %s FOR UPDATE", (document_id,))
        cur.execute("DELETE FROM documents WHERE id = %s", (document_id,))
        c.commit()


def _counts(conn: psycopg.Connection, document_id: str) -> tuple[int, int, int]:
    with conn.cursor() as cur:
        cur.execute(
            "SELECT (SELECT count(*) FROM documents WHERE id = %(d)s), "
            "(SELECT count(*) FROM chunks WHERE document_id = %(d)s), "
            "(SELECT count(*) FROM ingest_jobs WHERE document_id = %(d)s)",
            {"d": document_id},
        )
        row = cur.fetchone()
    conn.commit()
    assert row is not None
    return row[0], row[1], row[2]


def test_a_document_deleted_mid_ingest_ends_its_job_cleanly(
    conn, tenant, tmp_path, settings, monkeypatch
):
    path = tmp_path / "doomed.md"
    path.write_text("# Doomed\n\n" + "\n\n".join(f"Paragraph {i} of a file." for i in range(40)))
    document_id = add_document(conn, tenant, path)

    real_extract = worker.extract

    def extract_then_delete(p):
        pages = real_extract(p)
        # The person deletes the document while the worker is extracting.
        _delete_like_the_gateway(document_id)
        return pages

    monkeypatch.setattr(worker, "extract", extract_then_delete)
    # The job ends: no exception escapes, nothing is written, nothing requeued.
    assert run_once(conn, settings) is True
    assert _counts(conn, document_id) == (0, 0, 0)
    assert run_once(conn, settings) is False


def test_a_delete_during_the_write_waits_and_leaves_no_chunks(
    conn, tenant, tmp_path, settings, monkeypatch
):
    path = tmp_path / "racing.md"
    path.write_text("# Racing\n\n" + "\n\n".join(f"Paragraph {i} of a file." for i in range(40)))
    document_id = add_document(conn, tenant, path)

    deleter: list[threading.Thread] = []
    errors: list[BaseException] = []
    real_write = worker.write_chunks

    def write_while_deleting(cur, job, chunks, vectors):
        if not deleter:
            # The worker holds the job's row lock (its fence) from here to its
            # commit. The delete takes the job lock first, so it waits instead
            # of deadlocking against the chunk inserts and the done mark.
            def run():
                try:
                    _delete_like_the_gateway(document_id)
                except BaseException as exc:  # noqa: BLE001 - reported below
                    errors.append(exc)

            t = threading.Thread(target=run)
            t.start()
            deleter.append(t)
        real_write(cur, job, chunks, vectors)

    monkeypatch.setattr(worker, "write_chunks", write_while_deleting)
    assert run_once(conn, settings) is True
    deleter[0].join(timeout=15)
    assert not deleter[0].is_alive()
    assert errors == []
    # The ingest committed first, then the delete removed it all.
    assert _counts(conn, document_id) == (0, 0, 0)
