"""Split pages into the units that get embedded and cited.

Structure first, size second. A page is parsed into blocks (markdown headings,
paragraphs, lists, fenced code) and blocks are packed into chunks that never
cross a heading, so a policy clause stays with its heading and a chunk is
about one thing. Every chunk carries its section path ("Billing policy >
Refunds"), which the gateway returns as `section` on each hit and citation.

Size still matters: a section longer than the target is split at block
boundaries, and a single block longer than the target (a huge paragraph, a
PDF page with no structure) falls back to overlapping windows that prefer a
sentence or line break. Continuation chunks repeat the section heading so
they stay findable by it. A section too small to stand alone (a title and a
one-line preamble) is carried into the next section's first chunk instead of
becoming a near-empty chunk the quality report would flag.

Chunk text is what gets embedded; the embedder itself is untouched, so the
hashing-v1 golden contract holds.
"""

from __future__ import annotations

import re
from dataclasses import dataclass

from ingest.extract import Page

TARGET_CHARS = 900
OVERLAP_CHARS = 150
# Below this a section is merged forward (matches quality.SHORT_CHUNK_CHARS).
MIN_CHUNK_CHARS = 120

# Linear on purpose: the old lazy title followed by optional spaces and #s
# backtracked cubically on a line like "# a" + spaces + "b", which hung the
# worker. Closing #s and trailing spaces are trimmed in code instead.
_HEADING = re.compile(r"^(#{1,6})[ \t]+(\S.*)$")
# A longer line starting with # is a paragraph, not a heading.
MAX_HEADING_CHARS = 300
_FENCE = re.compile(r"^(```|~~~)")


@dataclass(frozen=True)
class Chunk:
    ord: int
    text: str
    page: int
    section: str | None


@dataclass
class _Section:
    heading: str | None  # the heading line as written, e.g. "## Refunds"
    path: str | None
    blocks: list[str]


def chunk_pages(
    pages: list[Page], target: int = TARGET_CHARS, overlap: int = OVERLAP_CHARS
) -> list[Chunk]:
    if overlap >= target:
        raise ValueError("overlap must be smaller than the target size")

    chunks: list[Chunk] = []
    # The heading stack survives page breaks: a PDF section can span pages.
    stack: list[tuple[int, str]] = []
    for page in pages:
        sections = _sections(_normalise(page.text), stack)
        carry = ""
        for section in sections:
            bodies = _pack(section, target, overlap)
            if not bodies:
                continue
            if carry:
                bodies[0] = carry + "\n\n" + bodies[0]
                carry = ""
            if len(bodies) == 1 and len(bodies[0]) < MIN_CHUNK_CHARS:
                carry = bodies[0]
                continue
            for body in bodies:
                chunks.append(
                    Chunk(ord=len(chunks), text=body, page=page.number, section=section.path)
                )
        if carry:
            last = chunks[-1] if chunks else None
            if last is not None and last.page == page.number:
                # A short tail joins the previous chunk on the same page.
                chunks[-1] = Chunk(
                    ord=last.ord,
                    text=last.text + "\n\n" + carry,
                    page=last.page,
                    section=last.section,
                )
            else:
                chunks.append(
                    Chunk(
                        ord=len(chunks),
                        text=carry,
                        page=page.number,
                        section=sections[-1].path if sections else None,
                    )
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


def _sections(text: str, stack: list[tuple[int, str]]) -> list[_Section]:
    """Group the page's blocks under the headings they follow.

    `stack` is the (level, title) path of open headings and is updated in place.
    """
    current = _Section(heading=None, path=_path(stack), blocks=[])
    sections = [current]
    block: list[str] = []
    in_fence = False

    def end_block() -> None:
        if block:
            current.blocks.append("\n".join(block))
            block.clear()

    for line in text.splitlines():
        if _FENCE.match(line.strip()):
            in_fence = not in_fence
            block.append(line)
            continue
        if in_fence:
            block.append(line)
            continue
        heading = _HEADING.match(line) if len(line) <= MAX_HEADING_CHARS else None
        title = heading.group(2).rstrip().rstrip("#").rstrip() if heading else ""
        if heading is not None and title:
            end_block()
            level = len(heading.group(1))
            while stack and stack[-1][0] >= level:
                stack.pop()
            stack.append((level, title))
            current = _Section(heading=line.strip(), path=_path(stack), blocks=[])
            sections.append(current)
            continue
        if line == "":
            end_block()
            continue
        block.append(line)
    end_block()
    return [s for s in sections if s.blocks or s.heading]


def _path(stack: list[tuple[int, str]]) -> str | None:
    return " > ".join(title for _, title in stack) or None


def _pack(section: _Section, target: int, overlap: int) -> list[str]:
    """Pack a section's blocks into bodies of at most ~target characters."""
    head = section.heading
    bodies: list[str] = []
    current: list[str] = [head] if head else []

    def size(parts: list[str]) -> int:
        return sum(len(p) for p in parts) + 2 * max(len(parts) - 1, 0)

    def flush() -> None:
        nonlocal current
        if current and current != [head]:
            bodies.append("\n\n".join(current))
        current = [head] if head else []

    for block in section.blocks:
        if size([*current, block]) <= target:
            current.append(block)
            continue
        flush()
        if size([*current, block]) <= target:
            current.append(block)
            continue
        # One block alone is too big: window it, each window under the heading.
        room = target - (len(head) + 2 if head else 0)
        for window in _windows(block, max(room, overlap + 1), overlap):
            bodies.append(f"{head}\n\n{window}" if head else window)
    flush()
    if not bodies and head:
        # A heading with nothing under it: keep it so it can merge forward.
        bodies.append(head)
    return bodies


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
