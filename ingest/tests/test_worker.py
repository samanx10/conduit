"""The queue's failure paths, against a real Postgres.

Durability is a property of the claim query, the lease and the transaction
boundary, so these tests exercise exactly those: two workers racing, a lease
expiring, a file that can never be ingested, and a re-ingest that must not
double the corpus. A fake queue would prove none of it.

Skipped automatically when the database is not up.
"""

from __future__ import annotations

import uuid
from pathlib import Path

import psycopg
import pytest

from ingest.db import connect, read_settings
from ingest.worker import claim, run_once

pytestmark = pytest.mark.usefixtures("tenant")


@pytest.fixture(scope="session")
def settings():
    try:
        with connect() as conn:
            return read_settings(conn)
    except psycopg.OperationalError as exc:
        pytest.skip(f"database not available: {exc}")


@pytest.fixture
def conn(settings):
    with connect() as c:
        yield c


@pytest.fixture
def tenant(settings):
    """An isolated tenant per test, removed afterwards (cascades to chunks)."""
    tenant_id = f"test_{uuid.uuid4().hex[:8]}"
    with connect() as c, c.cursor() as cur:
        cur.execute("INSERT INTO tenants (id, name) VALUES (%s, %s)", (tenant_id, tenant_id))
        c.commit()
    yield tenant_id
    with connect() as c, c.cursor() as cur:
        cur.execute("DELETE FROM tenants WHERE id = %s", (tenant_id,))
        c.commit()


def add_document(conn: psycopg.Connection, tenant: str, path: Path) -> str:
    with conn.cursor() as cur:
        cur.execute(
            "INSERT INTO documents (tenant_id, title, source_uri, mime) "
            "VALUES (%s, %s, %s, 'text/markdown') RETURNING id",
            (tenant, path.stem, str(path)),
        )
        row = cur.fetchone()
        assert row is not None
        document_id = row[0]
        cur.execute("INSERT INTO ingest_jobs (document_id) VALUES (%s)", (document_id,))
    conn.commit()
    return str(document_id)


@pytest.fixture
def document(conn, tenant, tmp_path):
    path = tmp_path / "policy.md"
    path.write_text("# Policy\n\nRefunds are available within 30 days of purchase.\n")
    return add_document(conn, tenant, path)


def job_state(conn: psycopg.Connection, document_id: str) -> tuple[str, int, str | None]:
    with conn.cursor() as cur:
        cur.execute(
            "SELECT status, attempts, last_error FROM ingest_jobs WHERE document_id = %s",
            (document_id,),
        )
        row = cur.fetchone()
    assert row is not None
    return row[0], row[1], row[2]


def document_state(conn: psycopg.Connection, document_id: str) -> tuple[str, str | None, int]:
    with conn.cursor() as cur:
        cur.execute("SELECT status, error FROM documents WHERE id = %s", (document_id,))
        row = cur.fetchone()
        assert row is not None
        cur.execute("SELECT count(*) FROM chunks WHERE document_id = %s", (document_id,))
        count_row = cur.fetchone()
        assert count_row is not None
    return row[0], row[1], count_row[0]


def test_a_document_is_ingested_and_marked_ready(conn, document, settings):
    assert run_once(conn, settings) is True
    status, error, chunks = document_state(conn, document)
    assert (status, error) == ("ready", None)
    assert chunks >= 1
    assert job_state(conn, document)[0] == "done"


def test_two_workers_never_claim_the_same_job(conn, document, settings):
    # SKIP LOCKED is the whole point: the second worker moves on instead of
    # blocking on the row or taking it twice.
    with connect() as other:
        first = claim(conn)
        second = claim(other)
    assert first is not None
    assert second is None or second.document_id != first.document_id


def test_an_expired_lease_is_claimable_again(conn, document, settings):
    """What happens when a worker dies mid-document."""
    claimed = claim(conn)
    assert claimed is not None

    # Stand in for the crash: the row stays 'running' and nobody heartbeats it.
    with conn.cursor() as cur:
        cur.execute(
            "UPDATE ingest_jobs SET lease_until = now() - interval '1 minute' WHERE id = %s",
            (claimed.id,),
        )
    conn.commit()

    reclaimed = claim(conn)
    assert reclaimed is not None
    assert reclaimed.id == claimed.id
    assert reclaimed.attempts == claimed.attempts + 1


def test_an_unreadable_file_fails_permanently(conn, tenant, tmp_path, settings):
    missing = tmp_path / "gone.md"
    document_id = add_document(conn, tenant, missing)

    assert run_once(conn, settings) is True
    status, attempts, error = job_state(conn, document_id)
    # Retrying cannot make a missing file readable, so it must not be requeued.
    assert status == "failed"
    assert attempts == 1
    assert error
    assert document_state(conn, document_id)[0] == "failed"


def test_a_document_with_no_text_fails_rather_than_looking_ready(conn, tenant, tmp_path, settings):
    empty = tmp_path / "scanned.md"
    empty.write_text("   \n\n")
    document_id = add_document(conn, tenant, empty)

    run_once(conn, settings)
    status, error, chunks = document_state(conn, document_id)
    assert status == "failed"
    assert error == "no text extracted"
    assert chunks == 0


def test_reingesting_replaces_chunks_instead_of_appending(conn, document, settings):
    run_once(conn, settings)
    _, _, first = document_state(conn, document)

    with conn.cursor() as cur:
        cur.execute("INSERT INTO ingest_jobs (document_id) VALUES (%s)", (document,))
    conn.commit()
    run_once(conn, settings)

    _, _, second = document_state(conn, document)
    assert second == first


def test_the_queue_reports_empty(conn, settings):
    while run_once(conn, settings):
        pass
    assert run_once(conn, settings) is False
