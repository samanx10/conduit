"""Embedding spaces in the worker, against a real Postgres (ADR-009).

Where a chunk's vectors go (the tenant's space, both spaces during a switch),
and the re-embed that moves a tenant: resumable after a crash, backing off
when the embedder is down, never flipping until every document is done, and
keeping search on the old space until it does. A local fake stands in for the
embedder sidecar and for BYOK providers; space 9 is a throwaway local space,
so the real leaf-ir space's fingerprint is never touched.
"""

from __future__ import annotations

import base64
import uuid
from pathlib import Path

import psycopg
import pytest

from ingest import reembed, vectors
from ingest.db import connect, read_settings
from ingest.worker import run_once
from tests.fake_embedder import fake_vector, serve

FAKE_SPACE = 9
FAKE_NAME = "test-fake-9"
SECRETS_KEY = bytes([7]) * 32


@pytest.fixture(scope="module")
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
def space9(settings):
    """Space 9: local, a fake model, no fingerprint, removed afterwards."""
    with connect() as c, c.cursor() as cur:
        cur.execute(
            "INSERT INTO embedding_spaces (id, name, provider, model, dim, doc_prefix, "
            "min_evidence_score) VALUES (%s, %s, 'local', 'fake-model', 768, 'passage: ', 0.5) "
            "ON CONFLICT (id) DO UPDATE SET fingerprint = NULL",
            (FAKE_SPACE, FAKE_NAME),
        )
        c.commit()
    vectors.reset_checks()
    yield FAKE_SPACE
    vectors.reset_checks()
    with connect() as c, c.cursor() as cur:
        cur.execute("DELETE FROM embedding_spaces WHERE id = %s", (FAKE_SPACE,))
        c.commit()


@pytest.fixture
def tenant(settings, space9):
    tenant_id = f"test_{uuid.uuid4().hex[:8]}"
    with connect() as c, c.cursor() as cur:
        cur.execute("INSERT INTO tenants (id, name) VALUES (%s, %s)", (tenant_id, tenant_id))
        c.commit()
    yield tenant_id
    with connect() as c, c.cursor() as cur:
        cur.execute("DELETE FROM tenants WHERE id = %s", (tenant_id,))
        c.commit()


@pytest.fixture
def sidecar(monkeypatch: pytest.MonkeyPatch):
    with serve() as fake:
        monkeypatch.setenv("EMBEDDER_URL", fake.url)
        yield fake


def add_document(conn, tenant: str, path: Path, text: str) -> str:
    path.write_text(text)
    with conn.cursor() as cur:
        cur.execute(
            "INSERT INTO documents (tenant_id, title, source_uri, mime) "
            "VALUES (%s, %s, %s, 'text/markdown') RETURNING id",
            (tenant, path.stem, str(path)),
        )
        row = cur.fetchone()
        assert row is not None
        cur.execute("INSERT INTO ingest_jobs (document_id) VALUES (%s)", (row[0],))
    conn.commit()
    return str(row[0])


def drain_ingest(conn, settings) -> None:
    while run_once(conn, settings):
        pass


def vector_counts(conn, tenant: str) -> dict[int, int]:
    with conn.cursor() as cur:
        cur.execute(
            "SELECT space, count(*) FROM chunk_embeddings WHERE tenant_id = %s GROUP BY space",
            (tenant,),
        )
        out = dict(cur.fetchall())
    conn.rollback()
    return out


def chunk_count(conn, tenant: str) -> int:
    with conn.cursor() as cur:
        cur.execute("SELECT count(*) FROM chunks WHERE tenant_id = %s", (tenant,))
        row = cur.fetchone()
    conn.rollback()
    assert row is not None
    return row[0]


def spaces_of(conn, tenant: str) -> tuple[int, int | None]:
    with conn.cursor() as cur:
        out = vectors.tenant_spaces(cur, tenant, lock=False)
    conn.rollback()
    return out


def set_spaces(conn, tenant: str, active: int | None, nxt: int | None) -> None:
    with conn.cursor() as cur:
        cur.execute(
            "UPDATE tenants SET embedding_space = %s, embedding_space_next = %s WHERE id = %s",
            (active, nxt, tenant),
        )
    conn.commit()


DOC = "# Refunds\n\nA customer may request a refund within 30 days of the invoice date.\n"


def test_chunks_go_to_the_tenants_space_only(conn, tenant, tmp_path, settings):
    add_document(conn, tenant, tmp_path / "refunds.md", DOC)
    drain_ingest(conn, settings)
    n = chunk_count(conn, tenant)
    assert n > 0
    assert vector_counts(conn, tenant) == {0: n}
    with conn.cursor() as cur:
        cur.execute(
            "SELECT count(*) FROM chunks WHERE tenant_id = %s AND embedding IS NOT NULL", (tenant,)
        )
        row = cur.fetchone()
    conn.rollback()
    assert row == (0,), "chunks.embedding is legacy: the worker leaves it NULL"


def test_during_a_switch_new_uploads_land_in_both(conn, tenant, tmp_path, settings, sidecar):
    set_spaces(conn, tenant, 0, FAKE_SPACE)
    add_document(conn, tenant, tmp_path / "refunds.md", DOC)
    drain_ingest(conn, settings)
    n = chunk_count(conn, tenant)
    assert vector_counts(conn, tenant) == {0: n, FAKE_SPACE: n}
    # The doc prefix is the space's, applied by the client.
    texts = [t for r in sidecar.requests for t in r["input"]]
    assert all(t.startswith("passage: ") for t in texts)
    assert sidecar.requests[0]["model"] == "fake-model"
    # First use stored the canary's vector as the space's fingerprint.
    with conn.cursor() as cur:
        cur.execute(
            "SELECT fingerprint IS NOT NULL FROM embedding_spaces WHERE id = %s", (FAKE_SPACE,)
        )
        assert cur.fetchone() == (True,)
    conn.rollback()


def test_reembed_moves_the_tenant_and_only_then_flips(conn, tenant, tmp_path, settings, sidecar):
    for name in ("a", "b"):
        add_document(conn, tenant, tmp_path / f"{name}.md", DOC + f"\nDocument {name}.\n")
    drain_ingest(conn, settings)
    n = chunk_count(conn, tenant)
    assert vector_counts(conn, tenant) == {0: n}

    q = reembed.enqueue(conn, tenant, FAKE_NAME)
    assert (q.documents, q.flipped) == (2, False)
    assert spaces_of(conn, tenant) == (0, FAKE_SPACE)

    # One of two documents done: search stays on space 0.
    assert reembed.run_once(conn) is True
    assert spaces_of(conn, tenant) == (0, FAKE_SPACE)
    counts = vector_counts(conn, tenant)
    assert counts[0] == n and 0 < counts[FAKE_SPACE] < n

    assert reembed.run_once(conn) is True
    assert reembed.run_once(conn) is False
    assert spaces_of(conn, tenant) == (FAKE_SPACE, None)
    # The old space's vectors went with the flip; the new space is complete.
    assert vector_counts(conn, tenant) == {FAKE_SPACE: n}
    with conn.cursor() as cur:
        cur.execute(
            "SELECT c.text, e.embedding::text FROM chunks c JOIN chunk_embeddings e "
            "ON e.chunk_id = c.id WHERE c.tenant_id = %s LIMIT 1",
            (tenant,),
        )
        row = cur.fetchone()
    conn.rollback()
    assert row is not None
    got = [float(x) for x in row[1].strip("[]").split(",")]
    assert got == pytest.approx(fake_vector("passage: " + row[0]), abs=1e-3)


def test_a_crashed_reembed_resumes(conn, tenant, tmp_path, settings, sidecar):
    add_document(conn, tenant, tmp_path / "a.md", DOC)
    drain_ingest(conn, settings)
    reembed.enqueue(conn, tenant, FAKE_NAME)
    # A worker claims the job and dies before writing anything.
    job = reembed.claim(conn, lease_seconds=1)
    assert job is not None
    with conn.cursor() as cur:
        cur.execute(
            "UPDATE reembed_jobs SET lease_until = now() - interval '1 second' WHERE id = %s",
            (job.id,),
        )
    conn.commit()
    # The next worker takes it over; the dead one's late write is fenced off.
    assert reembed.drain(conn) == 1
    assert spaces_of(conn, tenant) == (FAKE_SPACE, None)
    with pytest.raises(reembed.LeaseLost), conn.cursor() as cur:
        reembed._fence(cur, job)
    conn.rollback()


def test_embedder_down_backs_off_without_using_attempts(conn, tenant, tmp_path, settings, sidecar):
    add_document(conn, tenant, tmp_path / "a.md", DOC)
    drain_ingest(conn, settings)
    reembed.enqueue(conn, tenant, FAKE_NAME)
    sidecar.status = 503
    assert reembed.run_once(conn) is True
    with conn.cursor() as cur:
        cur.execute(
            "SELECT status, attempts, retries, not_before > now() FROM reembed_jobs "
            "WHERE tenant_id = %s",
            (tenant,),
        )
        assert cur.fetchone() == ("queued", 0, 1, True)
    conn.rollback()
    assert spaces_of(conn, tenant) == (0, FAKE_SPACE)
    # Back up: clear the backoff, and it completes.
    sidecar.status = 200
    with conn.cursor() as cur:
        cur.execute("UPDATE reembed_jobs SET not_before = NULL WHERE tenant_id = %s", (tenant,))
    conn.commit()
    assert reembed.drain(conn) == 1
    assert spaces_of(conn, tenant) == (FAKE_SPACE, None)


def test_a_different_model_behind_the_url_writes_nothing(conn, tenant, tmp_path, settings, sidecar):
    add_document(conn, tenant, tmp_path / "a.md", DOC)
    drain_ingest(conn, settings)
    reembed.enqueue(conn, tenant, FAKE_NAME)
    with conn.cursor() as cur:
        cur.execute(
            "UPDATE embedding_spaces SET fingerprint = %s::halfvec WHERE id = %s",
            (str(fake_vector("passage: " + vectors.CANARY, salt="other model")), FAKE_SPACE),
        )
    conn.commit()
    vectors.reset_checks()
    assert reembed.run_once(conn) is True
    assert FAKE_SPACE not in vector_counts(conn, tenant)
    with conn.cursor() as cur:
        cur.execute("SELECT status, last_error FROM reembed_jobs WHERE tenant_id = %s", (tenant,))
        status, error = cur.fetchone() or ("", "")
    conn.rollback()
    assert status == "queued" and "fingerprint" in error


def test_cancel_and_an_empty_tenant(conn, tenant, tmp_path, settings, sidecar):
    # Nothing ready: the switch is immediate.
    q = reembed.enqueue(conn, tenant, FAKE_NAME)
    assert q.flipped and spaces_of(conn, tenant) == (FAKE_SPACE, None)
    add_document(conn, tenant, tmp_path / "a.md", DOC)
    drain_ingest(conn, settings)
    assert set(vector_counts(conn, tenant)) == {FAKE_SPACE}
    # Back to hashing, then cancelled half way: jobs and partial vectors go.
    reembed.enqueue(conn, tenant, "hashing-v1")
    assert spaces_of(conn, tenant) == (FAKE_SPACE, 0)
    reembed.enqueue(conn, tenant, FAKE_NAME)
    assert spaces_of(conn, tenant) == (FAKE_SPACE, None)
    with conn.cursor() as cur:
        cur.execute("SELECT count(*) FROM reembed_jobs WHERE tenant_id = %s", (tenant,))
        assert cur.fetchone() == (0,)
    conn.rollback()
    with pytest.raises(ValueError):
        reembed.enqueue(conn, tenant, "no-such-space")


def test_a_failed_document_stops_the_flip_until_retried(conn, tenant, tmp_path, settings, sidecar):
    add_document(conn, tenant, tmp_path / "a.md", DOC)
    drain_ingest(conn, settings)
    reembed.enqueue(conn, tenant, FAKE_NAME)
    sidecar.status = 401
    assert reembed.run_once(conn) is True
    assert spaces_of(conn, tenant) == (0, FAKE_SPACE)
    with conn.cursor() as cur:
        cur.execute("SELECT status FROM reembed_jobs WHERE tenant_id = %s", (tenant,))
        assert cur.fetchone() == ("failed",)
    conn.rollback()
    sidecar.status = 200
    q = reembed.enqueue(conn, tenant, FAKE_NAME)  # same target again: retry
    assert q.documents == 1
    assert reembed.drain(conn) == 1
    assert spaces_of(conn, tenant) == (FAKE_SPACE, None)


def test_byok_documents_use_the_workspace_key(conn, tenant, tmp_path, settings, monkeypatch):
    from cryptography.hazmat.primitives.ciphers.aead import AESGCM

    monkeypatch.setenv("CONDUIT_SECRETS_KEY", base64.b64encode(SECRETS_KEY).decode())
    monkeypatch.setenv("CONDUIT_DEV", "1")  # the fake provider is on loopback
    nonce = b"\x01" * 12
    aad = f"embedding:{tenant}".encode()
    sealed = nonce + AESGCM(SECRETS_KEY).encrypt(nonce, b"sk-byok-12345678", aad)
    with serve() as provider:
        with conn.cursor() as cur:
            cur.execute(
                "INSERT INTO tenant_embedding_keys (tenant_id, provider, model, base_url, "
                "key_sealed, key_last4, updated_by) "
                "VALUES (%s, 'openai', 'text-embedding-3-small', %s, %s, '5678', 'test')",
                (tenant, provider.url + "/v1", sealed),
            )
        conn.commit()
        set_spaces(conn, tenant, 2, None)
        add_document(conn, tenant, tmp_path / "a.md", DOC)
        drain_ingest(conn, settings)
        n = chunk_count(conn, tenant)
        assert vector_counts(conn, tenant) == {2: n}
        assert provider.headers[0]["authorization"] == "Bearer sk-byok-12345678"
        assert provider.requests[0]["dimensions"] == 768

        # A rejected key fails the document with a reason, no retries.
        provider.status = 401
        doc = add_document(conn, tenant, tmp_path / "b.md", DOC + "\nmore\n")
        drain_ingest(conn, settings)
        with conn.cursor() as cur:
            cur.execute("SELECT status, error FROM documents WHERE id = %s", (doc,))
            status, error = cur.fetchone() or ("", "")
        conn.rollback()
        assert status == "failed" and "rejected the key" in error


def test_embedding_does_not_hold_the_tenant_row(conn, tenant, tmp_path, settings, sidecar):
    """The gateway locks the tenant row (uploads, embedding switches) with a 2 s
    timeout, so the worker must not hold it while it waits on the embedder."""
    set_spaces(conn, tenant, FAKE_SPACE, None)
    locked: list[bool] = []

    def try_lock(_body: dict) -> None:
        with connect() as other, other.cursor() as cur:
            try:
                cur.execute("SELECT 1 FROM tenants WHERE id = %s FOR UPDATE NOWAIT", (tenant,))
                locked.append(False)
            except psycopg.errors.LockNotAvailable:
                locked.append(True)
            other.rollback()

    sidecar.on_request = try_lock
    add_document(conn, tenant, tmp_path / "refunds.md", DOC)
    drain_ingest(conn, settings)
    assert locked and not any(locked), "the tenant row was held during an embedding call"
    n = chunk_count(conn, tenant)
    assert n > 0 and vector_counts(conn, tenant) == {FAKE_SPACE: n}


def test_a_switch_started_mid_ingest_still_lands_in_both(conn, tenant, tmp_path, settings, sidecar):
    """A switch that starts while the document is being embedded: the write
    sees the new space under the lock and embeds it before writing."""
    set_spaces(conn, tenant, FAKE_SPACE, None)
    started: list[bool] = []

    def start_switch(_body: dict) -> None:
        if not started:
            started.append(True)
            with connect() as other, other.cursor() as cur:
                cur.execute(
                    "UPDATE tenants SET embedding_space_next = 0 WHERE id = %s", (tenant,)
                )
                other.commit()

    sidecar.on_request = start_switch
    add_document(conn, tenant, tmp_path / "refunds.md", DOC)
    drain_ingest(conn, settings)
    n = chunk_count(conn, tenant)
    assert started and n > 0
    assert vector_counts(conn, tenant) == {FAKE_SPACE: n, 0: n}


def test_the_cli_enqueues_as_the_worker_role(conn, tenant, tmp_path, settings, sidecar):
    """`python -m ingest.reembed` runs with the worker's login (DEPLOYMENT.md)."""
    with conn.cursor() as cur:
        cur.execute("SET ROLE conduit_ingest")
    try:
        q = reembed.enqueue(conn, tenant, FAKE_NAME)
        assert q.flipped
        with pytest.raises(reembed.UnknownWorkspace):
            reembed.enqueue(conn, f"missing_{uuid.uuid4().hex[:8]}", FAKE_NAME)
    finally:
        with conn.cursor() as cur:
            cur.execute("RESET ROLE")
        conn.commit()
    assert spaces_of(conn, tenant) == (FAKE_SPACE, None)
