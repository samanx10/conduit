"""Split pages into the units that get embedded and cited.

This is deliberately the naive version: fixed-size windows with overlap, which
splits tables and policy clauses mid-sentence. Structure-aware chunking (split
on headings and paragraphs first, then size) lands with the retrieval work, and
the eval set is what will show the difference instead of an opinion.
"""

from __future__ import annotations

from dataclasses import dataclass

from ingest.extract import Page

TARGET_CHARS = 900
OVERLAP_CHARS = 150


@dataclass(frozen=True)
class Chunk:
    ord: int
    text: str
    page: int
    section: str | None


def chunk_pages(
    pages: list[Page], target: int = TARGET_CHARS, overlap: int = OVERLAP_CHARS
) -> list[Chunk]:
    if overlap >= target:
        raise ValueError("overlap must be smaller than the target size")

    chunks: list[Chunk] = []
    for page in pages:
        for body in _windows(_normalise(page.text), target, overlap):
            chunks.append(
                Chunk(ord=len(chunks), text=body, page=page.number, section=_heading(body))
            )
    return chunks


def _normalise(text: str) -> str:
    # Collapse the runs of blank lines and trailing spaces PDF extraction leaves
    # behind, so they don't eat into the window size.
    lines = [line.rstrip() for line in text.splitlines()]
    out: list[str] = []
    for line in lines:
        if line == "" and out and out[-1] == "":
            continue
        out.append(line)
    return "\n".join(out).strip()


def _windows(text: str, target: int, overlap: int) -> list[str]:
    if not text:
        return []
    if len(text) <= target:
        return [text]

    step = target - overlap
    windows: list[str] = []
    start = 0
    while start < len(text):
        end = min(start + target, len(text))
        if end < len(text):
            # Prefer a sentence or line break near the end of the window, so a
            # chunk rarely stops mid-word.
            cut = max(text.rfind("\n", start + step, end), text.rfind(". ", start + step, end))
            if cut > start:
                end = cut + 1
        window = text[start:end].strip()
        if window:
            windows.append(window)
        if end >= len(text):
            break
        start = max(end - overlap, start + 1)
    return windows


def _heading(body: str) -> str | None:
    """A markdown heading at the top of a chunk is a usable section label."""
    first = body.lstrip().splitlines()[0] if body.strip() else ""
    if first.startswith("#"):
        return first.lstrip("#").strip() or None
    return None
