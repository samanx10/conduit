# ruff: noqa: F811 - the shared fixtures are imported from test_worker
"""Regression tests for the ingest hardening: slow headings, NULs, size caps,
storage backoff and re-seeded ACLs.

The database tests need DATABASE_URL (see test_worker.py) and skip without it.
"""

from __future__ import annotations

import json
import time
from pathlib import Path

import pytest

from ingest import extract as extract_mod
from ingest import seed, worker
from ingest.chunk import chunk_pages
from ingest.extract import ExtractionError, Page, extract
from ingest.storage import StorageUnavailable
from ingest.worker import run_once
from tests.test_worker import (  # noqa: F401 - fixtures
    add_document,
    conn,
    document,
    document_state,
    job_state,
    settings,
    tenant,
)

# ---------------------------------------------------------------- headings


def test_a_long_run_of_spaces_in_a_heading_line_chunks_quickly():
    line = "# a" + " " * 200_000 + "b"
    started = time.monotonic()
    chunk_pages([Page(number=1, text=line + "\n\nSome body text.\n")])
    assert time.monotonic() - started < 2.0


def test_the_same_slow_line_when_it_is_short_enough_to_be_a_heading():
    line = "# a" + " " * 250 + "b"
    started = time.monotonic()
    chunks = chunk_pages([Page(number=1, text=line + "\n\n" + "Body text. " * 20)])
    assert time.monotonic() - started < 2.0
    assert chunks[0].section == "a" + " " * 250 + "b"


@pytest.mark.parametrize(
    ("line", "section"),
    [
        ("# Refunds", "Refunds"),
        ("## Refunds ##", "Refunds"),
        ("### Refunds   ", "Refunds"),
        ("#\tTabbed", "Tabbed"),
    ],
)
def test_ordinary_headings_still_parse(line, section):
    chunks = chunk_pages([Page(number=1, text=f"{line}\n\n" + "Body text here. " * 12)])
    assert chunks[0].section is not None
    assert chunks[0].section.endswith(section)


def test_hash_without_a_space_is_not_a_heading():
    chunks = chunk_pages([Page(number=1, text="#hashtag\n\n" + "Body text here. " * 12)])
    assert chunks[0].section is None


# ---------------------------------------------------------------- extraction


def test_nul_bytes_are_stripped_from_text(tmp_path: Path):
    path = tmp_path / "doc.md"
    path.write_text("a" * 600 + "\x00b\x00c")
    (page,) = extract(path)
    assert "\x00" not in page.text
    assert page.text.endswith("bc")


def test_nul_bytes_are_stripped_from_pdf_pages(tmp_path: Path, monkeypatch):
    pymupdf = pytest.importorskip("pymupdf")
    path = tmp_path / "doc.pdf"
    with pymupdf.open() as doc:
        page = doc.new_page()
        page.insert_text((72, 72), "hello world")
        doc.save(path)

    real = extract_mod._page_dict

    def with_nul(page):
        data = real(page)
        spans = data["blocks"][0]["lines"][0]["spans"]
        spans.append({**spans[-1], "text": "\x00tail"})
        return data

    monkeypatch.setattr(extract_mod, "_page_dict", with_nul)
    pages = extract(path)
    assert "\x00" not in pages[0].text
    assert "tail" in pages[0].text


def test_too_many_characters_fails_with_a_reason(tmp_path: Path, monkeypatch):
    monkeypatch.setattr(extract_mod, "MAX_CHARS", 100)
    path = tmp_path / "big.md"
    path.write_text("x" * 101)
    with pytest.raises(ExtractionError, match="document too large"):
        extract(path)


def test_too_many_pdf_pages_fails_with_a_reason(tmp_path: Path, monkeypatch):
    pymupdf = pytest.importorskip("pymupdf")
    path = tmp_path / "pages.pdf"
    with pymupdf.open() as doc:
        for _ in range(3):
            doc.new_page()
        doc.save(path)
    monkeypatch.setattr(extract_mod, "MAX_PAGES", 2)
    with pytest.raises(ExtractionError, match="3 pages, the limit is 2"):
        extract(path)


# ---------------------------------------------------------------- worker


def test_too_many_chunks_fails_permanently(conn, tenant, tmp_path, settings, monkeypatch):
    monkeypatch.setattr(worker, "MAX_CHUNKS", 1)
    path = tmp_path / "long.md"
    path.write_text("\n\n".join(f"# Part {i}\n\n" + "Words go here. " * 80 for i in range(4)))
    doc = add_document(conn, tenant, path)
    assert run_once(conn, settings) is True
    status, error, chunks = document_state(conn, doc)
    assert status == "failed" and chunks == 0
    assert error is not None and "chunks, the limit is 1" in error


def test_chunks_are_written_in_batches_as_one_set(conn, tenant, tmp_path, settings, monkeypatch):
    monkeypatch.setattr(worker, "EMBED_BATCH", 2)
    path = tmp_path / "long.md"
    path.write_text("\n\n".join(f"# Part {i}\n\n" + "Words go here. " * 80 for i in range(5)))
    doc = add_document(conn, tenant, path)
    assert run_once(conn, settings) is True
    status, _, first = document_state(conn, doc)
    assert status == "ready" and first > 2

    with conn.cursor() as cur:
        cur.execute("INSERT INTO ingest_jobs (document_id) VALUES (%s)", (doc,))
    conn.commit()
    assert run_once(conn, settings) is True
    assert document_state(conn, doc)[2] == first


def _storage_down(*args, **kwargs):
    raise StorageUnavailable("object storage unreachable: test")


def _backoff(conn, document_id: str) -> tuple[float, int]:
    with conn.cursor() as cur:
        cur.execute(
            "SELECT extract(epoch FROM not_before - now()), storage_retries "
            "FROM ingest_jobs WHERE document_id = %s",
            (document_id,),
        )
        row = cur.fetchone()
    conn.commit()
    assert row is not None
    return float(row[0]), row[1]


def test_storage_outage_backs_off_without_using_attempts(conn, document, settings, monkeypatch):
    monkeypatch.setattr(worker, "local_copy", _storage_down)

    for retry in range(1, worker.MAX_ATTEMPTS + 3):
        assert run_once(conn, settings) is True
        status, attempts, error = job_state(conn, document)
        assert (status, attempts) == ("queued", 0)
        assert error is not None and "unreachable" in error
        delay, retries = _backoff(conn, document)
        assert retries == retry
        expected = min(worker.STORAGE_BACKOFF_SECONDS * 2 ** (retry - 1), 300)
        assert expected - 2 < delay <= expected

        # Not claimable until the backoff passes.
        assert run_once(conn, settings) is False
        with conn.cursor() as cur:
            cur.execute(
                "UPDATE ingest_jobs SET not_before = now() - interval '1 second' "
                "WHERE document_id = %s",
                (document,),
            )
        conn.commit()

    monkeypatch.undo()
    assert run_once(conn, settings) is True
    assert document_state(conn, document)[0] == "ready"
    assert job_state(conn, document)[:2] == ("done", 1)


# ---------------------------------------------------------------- seed


def test_reseeding_with_a_tighter_acl_updates_existing_chunks(
    conn, tenant, tmp_path, settings, monkeypatch
):
    corpus = tmp_path / "corpus"
    directory = corpus / tenant
    directory.mkdir(parents=True)
    (directory / "policy.md").write_text("# Policy\n\n" + "Refunds within 30 days. " * 10)
    monkeypatch.setattr(seed, "CORPUS_ROOT", corpus)

    seed.seed_tenant(conn, tenant)
    assert run_once(conn, settings) is True

    (directory / "acl.json").write_text(json.dumps({"acl": {"policy.md": ["finance"]}}))
    # A job queued but not yet run: the re-seed's own job insert does nothing.
    with conn.cursor() as cur:
        cur.execute(
            "INSERT INTO ingest_jobs (document_id) SELECT id FROM documents WHERE tenant_id = %s",
            (tenant,),
        )
    conn.commit()
    seed.seed_tenant(conn, tenant)

    with conn.cursor() as cur:
        cur.execute(
            "SELECT DISTINCT c.acl FROM chunks c JOIN documents d ON d.id = c.document_id "
            "WHERE d.tenant_id = %s",
            (tenant,),
        )
        rows = cur.fetchall()
    conn.commit()
    assert [list(r[0]) for r in rows] == [["finance"]]
    # Drain the queued job so later tests see an empty queue.
    assert run_once(conn, settings) is True
