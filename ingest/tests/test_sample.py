# ruff: noqa: F811 - the shared fixtures are imported from test_worker
"""Loading the sample corpus into a workspace (assumption A9, audit CUX-01).

The gateway queues one sample_load job; the worker expands it into ordinary
documents and jobs, which the same worker then ingests. These tests play the
gateway's insert and run the real worker against Postgres, as the owner and,
when it is set up, as the ingest runtime login (which proves the grants).

The database tests need DATABASE_URL (see test_worker.py) and skip without it.
"""

from __future__ import annotations

import json
import os
import uuid
from collections.abc import Iterator
from pathlib import Path

import psycopg
import pytest
from psycopg.conninfo import conninfo_to_dict, make_conninfo

from ingest import sample
from ingest.db import connect
from ingest.extract import ExtractionError
from ingest.seed import acl_map, title_for
from ingest.worker import run_once
from tests.test_worker import conn, settings, tenant  # noqa: F401 - fixtures

CORPUS = sample.corpus_root() / sample.SAMPLE_CORPUS
FILES = sample.sample_files(CORPUS)


def queue_sample(conn: psycopg.Connection, tenant: str, teams: list[str]) -> int:
    with conn.cursor() as cur:
        cur.execute(
            "INSERT INTO ingest_jobs (kind, tenant_id, requested_by, params) "
            "VALUES ('sample_load', %s, 'user_1', %s) RETURNING id",
            (tenant, json.dumps({"teams": teams})),
        )
        row = cur.fetchone()
    conn.commit()
    assert row is not None
    return row[0]


def sample_docs(conn: psycopg.Connection, tenant: str) -> dict[str, tuple[str, list[str], str]]:
    with conn.cursor() as cur:
        cur.execute(
            "SELECT source_uri, status, acl, created_by FROM documents WHERE tenant_id = %s",
            (tenant,),
        )
        rows = cur.fetchall()
    conn.commit()
    return {uri: (status, acl, by) for uri, status, acl, by in rows}


def drain(conn: psycopg.Connection, settings) -> int:
    n = 0
    while run_once(conn, settings):
        n += 1
    return n


@pytest.fixture
def other_tenant(settings) -> Iterator[str]:
    tenant_id = f"test_{uuid.uuid4().hex[:8]}"
    with connect() as c, c.cursor() as cur:
        cur.execute("INSERT INTO tenants (id, name) VALUES (%s, %s)", (tenant_id, tenant_id))
        c.commit()
    yield tenant_id
    with connect() as c, c.cursor() as cur:
        cur.execute("DELETE FROM tenants WHERE id = %s", (tenant_id,))
        c.commit()


def test_the_bundled_corpus_is_the_acme_sample():
    assert len(FILES) == 12
    assert acl_map(CORPUS)  # some files are restricted to teams


def test_sample_titles_come_from_each_files_heading(tmp_path: Path):
    titles = {p.name: title_for(p) for p in FILES}
    assert titles["runbook-vpn.md"] == "Runbook: VPN connection failures"
    assert titles["hr-compensation-bands.md"] == "Compensation bands 2027"
    assert titles["on-call-handbook.md"] == "On-call handbook"
    # Without a heading (or with one only inside a code fence): the file name.
    plain = tmp_path / "release-notes.md"
    plain.write_text("Some notes.\n\n```\n# not a title\n```\n")
    assert title_for(plain) == "Release notes"
    (tmp_path / "x.txt").write_text("# Not markdown\n")
    assert title_for(tmp_path / "x.txt") == "X"


def test_a_sample_load_queues_the_corpus_and_ingests_it(conn, tenant, other_tenant, settings):
    job = queue_sample(conn, tenant, ["hr"])
    # The load itself, then one ingest per document.
    assert drain(conn, settings) == 1 + len(FILES)

    docs = sample_docs(conn, tenant)
    assert len(docs) == len(FILES)
    assert all(uri.startswith("sample://acme/") for uri in docs)
    assert {status for status, _, _ in docs.values()} == {"ready"}
    assert {by for _, _, by in docs.values()} == {"user_1"}
    # hr exists in this workspace, security doesn't: one restriction is kept.
    assert docs["sample://acme/hr-compensation-bands.md"][1] == ["hr"]
    assert docs["sample://acme/security-incident-response.md"][1] == []
    with conn.cursor() as cur:
        cur.execute("SELECT status, result FROM ingest_jobs WHERE id = %s", (job,))
        status, result = cur.fetchone() or (None, None)
        cur.execute(
            "SELECT count(*) FROM chunks WHERE tenant_id = %s AND document_id IN "
            "(SELECT id FROM documents WHERE source_uri = 'sample://acme/hr-compensation-bands.md' "
            " AND tenant_id = %s) AND acl <> '{hr}'",
            (tenant, tenant),
        )
        loose = cur.fetchone()
        cur.execute("SELECT count(*) FROM directory_users WHERE tenant_id = %s", (tenant,))
        people = cur.fetchone()
        cur.execute(
            "SELECT count(*) FROM mock_accounts WHERE tenant_id = %s "
            "AND email = 'finance-admin@acme.example'",
            (tenant,),
        )
        invoice_target = cur.fetchone()
    conn.commit()
    assert status == "done"
    assert result == {"corpus": "acme", "queued": 12, "skipped": 0, "documents": 12}
    assert loose == (0,), "chunks of a restricted sample file are readable outside hr"
    assert people is not None and people[0] > 0
    assert invoice_target == (1,), "the account the sample invoice targets is missing"
    # Another workspace got nothing.
    assert sample_docs(conn, other_tenant) == {}


def test_a_second_load_never_duplicates(conn, tenant, settings):
    queue_sample(conn, tenant, [])
    drain(conn, settings)
    # As after a failed load: the tenant may queue another one.
    with conn.cursor() as cur:
        cur.execute(
            "UPDATE ingest_jobs SET status = 'failed' "
            "WHERE tenant_id = %s AND kind = 'sample_load'",
            (tenant,),
        )
    conn.commit()
    second = queue_sample(conn, tenant, [])
    assert drain(conn, settings) == 1
    assert len(sample_docs(conn, tenant)) == len(FILES)
    with conn.cursor() as cur:
        cur.execute("SELECT result FROM ingest_jobs WHERE id = %s", (second,))
        row = cur.fetchone()
    conn.commit()
    assert row is not None and row[0]["queued"] == 0 and row[0]["skipped"] == 12


def test_the_database_allows_one_open_sample_load_per_tenant(conn, tenant):
    queue_sample(conn, tenant, [])
    with pytest.raises(psycopg.errors.UniqueViolation):
        queue_sample(conn, tenant, [])
    conn.rollback()


def test_a_missing_corpus_fails_the_load_for_good(conn, tenant, settings, monkeypatch, tmp_path):
    monkeypatch.setenv("INGEST_CORPUS_DIR", str(tmp_path / "nowhere"))
    job = queue_sample(conn, tenant, [])
    assert run_once(conn, settings)
    with conn.cursor() as cur:
        cur.execute("SELECT status, attempts, last_error FROM ingest_jobs WHERE id = %s", (job,))
        row = cur.fetchone()
    conn.commit()
    assert row == ("failed", 1, "the sample corpus is not installed with this worker")


def test_sample_uris_stay_inside_the_corpus():
    assert sample.resolve("sample://acme/billing-policy.md") == CORPUS / "billing-policy.md"
    for bad in (
        "sample://acme/../globex/globex-pricing.md",
        "sample://acme/../../ingest/worker.py",
        "sample://acme/",
        "sample://acme/.hidden",
        "sample://",
    ):
        with pytest.raises(ExtractionError):
            sample.resolve(bad)
    with pytest.raises(sample.SampleUnavailable):
        sample.resolve("sample://acme/not-there.md")


def _runtime_conn() -> psycopg.Connection | None:
    info = conninfo_to_dict(os.environ.get("DATABASE_URL", ""))
    info["user"] = "conduit_ingest_login"
    info["password"] = os.environ.get("INGEST_DB_PASSWORD", "conduit-ingest-dev")
    try:
        return psycopg.connect(make_conninfo(**{k: str(v) for k, v in info.items() if v}))
    except psycopg.OperationalError:
        return None


def test_the_runtime_login_can_load_the_sample(conn, tenant, settings):
    """The grants in 00150: the ingest role may insert documents and jobs,
    record the result and seed the directory, and nothing more is needed."""
    runtime = _runtime_conn()
    if runtime is None:
        pytest.skip("conduit_ingest_login is not set up (go run ./cmd/migrate -logins up)")
    queue_sample(conn, tenant, ["security"])
    with runtime:
        assert drain(runtime, settings) == 1 + len(FILES)
    docs = sample_docs(conn, tenant)
    assert {status for status, _, _ in docs.values()} == {"ready"}
    assert docs["sample://acme/security-incident-response.md"][1] == ["security"]


def test_corpus_dir_override(monkeypatch, tmp_path: Path):
    monkeypatch.setenv("INGEST_CORPUS_DIR", str(tmp_path))
    assert sample.corpus_root() == tmp_path.resolve()
