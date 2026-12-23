"""Turn a file into pages of text.

PDF extraction is why ingestion is Python (ADR-002): PyMuPDF has no Go equal.
Markdown and plain text are handled here too so the demo corpus needs no PDFs.
"""

from __future__ import annotations

import os
from dataclasses import dataclass
from pathlib import Path
from typing import Any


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
            layout: list[list[list[_Line]]] = []
            chars = 0
            for i in range(doc.page_count):
                blocks = _page_blocks(doc.load_page(i))
                # Checked as we go: compressed pages can expand far past
                # the file's size.
                chars += sum(len(line.text) + 1 for block in blocks for line in block)
                _check_chars(chars)
                layout.append(blocks)
            toc = _toc(doc)
    except ExtractionError:
        raise
    except Exception as exc:
        raise ExtractionError(f"pdf could not be read: {exc}") from exc

    levels = _headings_from_toc(layout, toc) or _headings_from_fonts(layout)
    return [
        Page(number=n + 1, text=_page_text(blocks, levels.get(n, {})))
        for n, blocks in enumerate(layout)
    ]


# ---------------------------------------------------------------- PDF headings
#
# A PDF has no headings, only text at positions and sizes. The chunker keeps a
# section together and labels every chunk with its section path, but it finds
# sections by markdown headings, so a PDF page used to arrive as one run of
# lines with no section at all. Headings are recovered two ways, in order:
#
# 1. The outline (bookmarks), when the PDF has one: the author's own
#    structure, with levels. A bookmark counts only where its title is found as
#    a line on the page it points to; titles that match nothing are skipped
#    rather than invented into the text.
# 2. Otherwise the fonts: a short line set more than 15% larger than the body
#    text (the median size, weighted by characters), or a short bold line on
#    its own at body size. Larger sizes get higher levels.
#
# Either way a heading becomes a markdown heading line ("## Refunds") in the
# page text, and blocks are separated by blank lines, so the chunker splits
# sections and paragraphs exactly as it does for markdown.

HEADING_SIZE_RATIO = 1.15
MAX_HEADING_LINE_CHARS = 120
MAX_BOLD_HEADING_CHARS = 80
# More than this share of the text looking like headings means the rule is wrong
# for this document (everything bold, a slide deck); none are used.
MAX_HEADING_SHARE = 0.4
_SENTENCE_END = (".", ",", ";")


@dataclass(frozen=True)
class _Line:
    text: str
    size: float
    bold: bool


def _page_dict(page: object) -> dict[str, Any]:
    # get_text() is typed as returning a str, a list or a dict depending on the
    # mode. "dict" always gives a dict; anything else means the API changed.
    data = page.get_text("dict")  # type: ignore[attr-defined]
    if not isinstance(data, dict):
        raise ExtractionError(f"unexpected page text type {type(data).__name__}")
    return data


def _page_blocks(page: object) -> list[list[_Line]]:
    """The page's text blocks, each a list of lines with their font facts."""
    data = _page_dict(page)
    blocks: list[list[_Line]] = []
    for block in data.get("blocks", []):
        if block.get("type", 0) != 0:
            continue  # an image
        lines: list[_Line] = []
        for line in block.get("lines", []):
            spans = [s for s in line.get("spans", []) if s.get("text")]
            text = _clean("".join(s["text"] for s in spans)).rstrip()
            if not text.strip():
                continue
            inked = [s for s in spans if s["text"].strip()]
            size = max(float(s.get("size", 0)) for s in inked)
            bold = all(_is_bold(s) for s in inked)
            lines.append(_Line(text=text, size=size, bold=bold))
        if lines:
            blocks.append(lines)
    return blocks


def _is_bold(span: dict[str, object]) -> bool:
    flags = span.get("flags", 0)
    font = str(span.get("font", "")).lower()
    return (isinstance(flags, int) and bool(flags & 16)) or "bold" in font or "black" in font


def _toc(doc: object) -> list[tuple[int, str, int]]:
    try:
        raw = doc.get_toc(simple=True)  # type: ignore[attr-defined]
    except Exception:  # noqa: BLE001 - a broken outline is no outline
        return []
    out: list[tuple[int, str, int]] = []
    for entry in raw or []:
        if len(entry) >= 3 and isinstance(entry[1], str) and entry[1].strip():
            out.append((int(entry[0]), entry[1], int(entry[2])))
    return out


# Page index -> {(block, line): heading level}
_Levels = dict[int, dict[tuple[int, int], int]]


def _norm(text: str) -> str:
    return " ".join(text.split()).casefold()


def _headings_from_toc(layout: list[list[list[_Line]]], toc: list[tuple[int, str, int]]) -> _Levels:
    levels: _Levels = {}
    for level, title, page in toc:
        index = page - 1
        if not 0 <= index < len(layout):
            continue
        want = _norm(title)
        found = levels.setdefault(index, {})
        for b, block in enumerate(layout[index]):
            hit = next(
                (
                    li
                    for li, line in enumerate(block)
                    if (b, li) not in found and _norm(line.text) == want
                ),
                None,
            )
            if hit is not None:
                found[(b, hit)] = min(max(level, 1), 6)
                break
    return {page: found for page, found in levels.items() if found}


def _headings_from_fonts(layout: list[list[list[_Line]]]) -> _Levels:
    lines = [
        (p, b, li, line)
        for p, page in enumerate(layout)
        for b, block in enumerate(page)
        for li, line in enumerate(block)
    ]
    if not lines:
        return {}
    body = _body_size([line for *_, line in lines])

    def plausible(line: _Line) -> bool:
        text = line.text.strip()
        return (
            0 < len(text) <= MAX_HEADING_LINE_CHARS
            and any(c.isalpha() for c in text)
            and not text.endswith(_SENTENCE_END)
        )

    large = [
        (p, b, li, line)
        for p, b, li, line in lines
        if line.size > body * HEADING_SIZE_RATIO and plausible(line)
    ]
    bold = [
        (p, b, li, line)
        for p, b, li, line in lines
        if line.bold
        and line.size <= body * HEADING_SIZE_RATIO
        and line.size >= body * 0.95
        and len(layout[p][b]) == 1
        and len(line.text.strip()) <= MAX_BOLD_HEADING_CHARS
        and plausible(line)
    ]
    # Measured in characters, so a short document with a few headings passes
    # and one set entirely in bold does not.
    limit = sum(len(line.text) for *_, line in lines) * MAX_HEADING_SHARE

    def share(found: list[tuple[int, int, int, _Line]]) -> int:
        return sum(len(line.text) for *_, line in found)

    if share(large) + share(bold) > limit:
        bold = []
    if share(large) > limit:
        large = []
    sizes = sorted({round(line.size * 2) / 2 for *_, line in large}, reverse=True)
    rank = {size: min(i + 1, 3) for i, size in enumerate(sizes)}
    # Bold body-size headings sit one level under the smallest larger size.
    bold_level = min(len(sizes), 3) + 1
    levels: _Levels = {}
    for p, b, li, line in large:
        levels.setdefault(p, {})[(b, li)] = rank[round(line.size * 2) / 2]
    for p, b, li, _ in bold:
        levels.setdefault(p, {})[(b, li)] = bold_level
    return levels


def _body_size(lines: list[_Line]) -> float:
    """The median font size, weighted by characters: what most text is set in."""
    weighted = sorted((line.size, len(line.text)) for line in lines)
    half = sum(n for _, n in weighted) / 2
    seen = 0
    for size, n in weighted:
        seen += n
        if seen >= half:
            return size
    return weighted[-1][0]


def _page_text(blocks: list[list[_Line]], headings: dict[tuple[int, int], int]) -> str:
    """Blocks as paragraphs, headings as markdown heading lines."""
    parts: list[str] = []
    for b, block in enumerate(blocks):
        run: list[str] = []
        for li, line in enumerate(block):
            level = headings.get((b, li))
            if level is None:
                run.append(line.text)
                continue
            if run:
                parts.append("\n".join(run))
                run = []
            parts.append("#" * level + " " + " ".join(line.text.split()))
        if run:
            parts.append("\n".join(run))
    return "\n\n".join(parts)


def mime_for(path: Path) -> str:
    suffix = path.suffix.lower()
    if suffix == ".pdf":
        return "application/pdf"
    if suffix in {".md", ".markdown"}:
        return "text/markdown"
    return "text/plain"
