"""Turn a file into pages of text.

PDF extraction is why ingestion is Python (ADR-002): PyMuPDF has no Go equal.
Markdown and plain text are handled here too so the demo corpus needs no PDFs.
"""

from __future__ import annotations

import os
from dataclasses import dataclass
from pathlib import Path


@dataclass(frozen=True)
class Page:
    """One page of a document. Markdown has a single page; PDFs have many."""

    number: int
    text: str


class ExtractionError(Exception):
    """The file could not be read as its declared type."""


TEXT_SUFFIXES = {".md", ".markdown", ".txt"}

# Caps on one document, so a huge or decompression-bomb file fails with a
# reason instead of taking the worker's memory (and every retry's) with it.
MAX_CHARS = int(os.environ.get("INGEST_MAX_CHARS", "5000000"))
MAX_PAGES = int(os.environ.get("INGEST_MAX_PAGES", "2000"))


def extract(path: Path) -> list[Page]:
    suffix = path.suffix.lower()
    if suffix in TEXT_SUFFIXES:
        return _extract_text(path)
    if suffix == ".pdf":
        return _extract_pdf(path)
    raise ExtractionError(f"unsupported file type {suffix!r}")


def _extract_text(path: Path) -> list[Page]:
    try:
        body = path.read_text(encoding="utf-8")
    except (OSError, UnicodeDecodeError) as exc:
        raise ExtractionError(str(exc)) from exc
    body = _clean(body)
    _check_chars(len(body))
    return [Page(number=1, text=body)]


def _clean(text: str) -> str:
    # Postgres text can't hold NUL. The upload check only looks at the first
    # 512 bytes, so a later NUL would fail the insert on every retry.
    return text.replace("\x00", "")


def _check_chars(count: int) -> None:
    if count > MAX_CHARS:
        raise ExtractionError(f"document too large: more than {MAX_CHARS} characters of text")


def _extract_pdf(path: Path) -> list[Page]:
    try:
        import pymupdf
    except ImportError as exc:  # pragma: no cover - dependency is declared
        raise ExtractionError("pymupdf is not installed") from exc

    try:
        with pymupdf.open(path) as doc:
            # A corrupt or encrypted PDF should fail the job with a reason, not
            # produce an empty document that looks successfully ingested.
            if doc.needs_pass:
                raise ExtractionError("pdf is password protected")
            if doc.page_count > MAX_PAGES:
                raise ExtractionError(
                    f"document too large: {doc.page_count} pages, the limit is {MAX_PAGES}"
                )
            pages: list[Page] = []
            chars = 0
            for i in range(doc.page_count):
                text = _clean(_page_text(doc.load_page(i)))
                # Checked as we go: compressed pages can expand far past
                # the file's size.
                chars += len(text)
                _check_chars(chars)
                pages.append(Page(number=i + 1, text=text))
            return pages
    except ExtractionError:
        raise
    except Exception as exc:
        raise ExtractionError(f"pdf could not be read: {exc}") from exc


def _page_text(page: object) -> str:
    # get_text() is typed as returning a str, a list or a dict depending on the
    # mode. "text" always gives a str; anything else means the API changed.
    text = page.get_text("text")  # type: ignore[attr-defined]
    if not isinstance(text, str):
        raise ExtractionError(f"unexpected page text type {type(text).__name__}")
    return text


def mime_for(path: Path) -> str:
    suffix = path.suffix.lower()
    if suffix == ".pdf":
        return "application/pdf"
    if suffix in {".md", ".markdown"}:
        return "text/markdown"
    return "text/plain"
