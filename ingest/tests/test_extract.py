"""Extraction, including the files that are supposed to fail.

PDF extraction is the reason ingestion is Python (ADR-002), so the PDF paths are
tested with real PDFs built on the fly rather than with fixtures checked into
the repo.
"""

from __future__ import annotations

from pathlib import Path

import pymupdf
import pytest

from ingest.chunk import Chunk, chunk_pages
from ingest.extract import ExtractionError, Page, extract, mime_for
from ingest.quality import report


def make_pdf(path: Path, pages: list[str]) -> Path:
    doc = pymupdf.open()
    for body in pages:
        page = doc.new_page()
        if body:
            page.insert_text((72, 100), body)
    doc.save(path)
    doc.close()
    return path


def test_extracts_every_page_of_a_pdf(tmp_path):
    path = make_pdf(
        tmp_path / "policy.pdf",
        ["Receipts are required above 50 USD.", "Travel needs manager approval."],
    )
    pages = extract(path)
    assert [p.number for p in pages] == [1, 2]
    assert "Receipts" in pages[0].text
    assert "manager approval" in pages[1].text


def test_a_corrupt_pdf_fails_with_a_reason(tmp_path):
    path = tmp_path / "corrupt.pdf"
    path.write_bytes(b"%PDF-1.4 this is not a real pdf")
    # The job must fail loudly. A document that ingests as empty is worse than
    # one that fails: it answers questions with silence and no error anywhere.
    with pytest.raises(ExtractionError):
        extract(path)


def test_a_missing_file_fails(tmp_path):
    with pytest.raises(ExtractionError):
        extract(tmp_path / "gone.md")


def test_an_unsupported_type_fails(tmp_path):
    path = tmp_path / "sheet.xlsx"
    path.write_bytes(b"irrelevant")
    with pytest.raises(ExtractionError):
        extract(path)


def test_an_image_only_pdf_is_reported_as_empty(tmp_path):
    """What a scanned document looks like without OCR."""
    path = make_pdf(tmp_path / "scanned.pdf", ["", ""])
    pages = extract(path)
    quality = report(pages, chunk_pages(pages))

    assert quality["empty_pages"] == [1, 2]
    assert any("scanned images" in w for w in quality["warnings"])


def test_markdown_is_one_page(tmp_path):
    path = tmp_path / "note.md"
    path.write_text("# Title\n\nBody.\n")
    pages = extract(path)
    assert len(pages) == 1
    assert mime_for(path) == "text/markdown"


def test_repeated_boilerplate_is_flagged_as_near_duplicate():
    # The common real case: a confidentiality footer extracted once per page.
    footer = "Acme confidential. Do not distribute outside the company."
    chunks = [
        Chunk(ord=0, text="Receipts are required above 50 USD.", page=1, section=None),
        Chunk(ord=1, text=footer, page=1, section=None),
        Chunk(ord=2, text=f"  {footer.upper()}  ", page=2, section=None),
    ]
    quality = report([Page(1, ""), Page(2, "")], chunks)

    assert quality["near_duplicate_chunks"] == [2]
    assert any("near-duplicate" in w for w in quality["warnings"])
