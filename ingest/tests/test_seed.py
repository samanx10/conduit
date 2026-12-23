# ruff: noqa: F811 - the shared fixtures are imported from test_worker
"""The demo seed (python -m ingest.seed): titles from headings, and --if-empty,
which compose runs on every start so a fresh stack's demo workspace has
documents and a restart doesn't queue them all again."""

from __future__ import annotations

import uuid
from pathlib import Path

import pytest

from ingest import seed
from ingest.db import connect
from tests.test_worker import settings  # noqa: F401 - fixture


@pytest.fixture
def corpus_tenant(settings, tmp_path: Path, monkeypatch: pytest.MonkeyPatch):
    tenant = f"test_{uuid.uuid4().hex[:8]}"
    directory = tmp_path / tenant
    directory.mkdir()
    (directory / "travel-guide.md").write_text("# Travel guide 2027\n\nBook trains, not planes.\n")
    monkeypatch.setattr(seed, "CORPUS_ROOT", tmp_path)
    yield tenant
    with connect() as c, c.cursor() as cur:
        cur.execute("DELETE FROM tenants WHERE id = %s", (tenant,))
        c.commit()


def jobs_and_titles(tenant: str) -> tuple[int, list[str]]:
    with connect() as c, c.cursor() as cur:
        cur.execute(
            "SELECT count(*) FROM ingest_jobs j JOIN documents d ON d.id = j.document_id "
            "WHERE d.tenant_id = %s",
            (tenant,),
        )
        row = cur.fetchone()
        cur.execute("SELECT title FROM documents WHERE tenant_id = %s", (tenant,))
        titles = [r[0] for r in cur.fetchall()]
    return (row[0] if row else 0), titles


def test_if_empty_seeds_a_fresh_tenant_once(corpus_tenant: str):
    seed.main(["--tenant", corpus_tenant, "--if-empty"])
    assert jobs_and_titles(corpus_tenant) == (1, ["Travel guide 2027"])
    # The worker finishes the job; the next start leaves the tenant alone.
    with connect() as c, c.cursor() as cur:
        cur.execute(
            "UPDATE ingest_jobs SET status = 'done' WHERE document_id IN "
            "(SELECT id FROM documents WHERE tenant_id = %s)",
            (corpus_tenant,),
        )
        c.commit()
    seed.main(["--tenant", corpus_tenant, "--if-empty"])
    assert jobs_and_titles(corpus_tenant) == (1, ["Travel guide 2027"])
    # Without the flag a re-seed queues it again (the documented dev behaviour).
    seed.main(["--tenant", corpus_tenant])
    assert jobs_and_titles(corpus_tenant)[0] == 2
