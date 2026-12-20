"""A quality report per document.

Bad extractions are the quietest failure in retrieval: an image-only PDF ingests
"successfully" as a document with no text, and then every answer that needed it
is simply wrong with no error anywhere. The report makes that visible at upload
time instead of at answer time.
"""

from __future__ import annotations

from ingest.chunk import Chunk
from ingest.extract import Page

SHORT_CHUNK_CHARS = 120


def report(pages: list[Page], chunks: list[Chunk]) -> dict[str, object]:
    empty_pages = [p.number for p in pages if not p.text.strip()]
    short_chunks = [c.ord for c in chunks if len(c.text) < SHORT_CHUNK_CHARS]
    duplicates = _near_duplicates(chunks)

    warnings: list[str] = []
    if pages and len(empty_pages) == len(pages):
        warnings.append("every page extracted empty: the file is probably scanned images")
    elif empty_pages:
        warnings.append(f"{len(empty_pages)} page(s) extracted empty")
    if duplicates:
        warnings.append(f"{len(duplicates)} near-duplicate chunk(s): headers or boilerplate")

    return {
        "pages": len(pages),
        "chunks": len(chunks),
        "characters": sum(len(c.text) for c in chunks),
        "empty_pages": empty_pages,
        "short_chunks": short_chunks,
        "near_duplicate_chunks": duplicates,
        "warnings": warnings,
    }


def _near_duplicates(chunks: list[Chunk]) -> list[int]:
    """Chunks whose normalised text has been seen before.

    Exact-after-normalisation only. Catching the common case (a repeated page
    header, boilerplate on every page) is worth one pass; fuzzy matching is not
    worth the cost until the corpus is big enough to need it.
    """
    seen: dict[str, int] = {}
    repeats: list[int] = []
    for chunk in chunks:
        key = " ".join(chunk.text.lower().split())
        if key in seen:
            repeats.append(chunk.ord)
        else:
            seen[key] = chunk.ord
    return repeats
