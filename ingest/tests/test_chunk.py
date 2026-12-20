"""Structure-aware chunking: headings, lists, paragraphs, then size."""

from __future__ import annotations

from pathlib import Path

import pytest

from ingest.chunk import MIN_CHUNK_CHARS, TARGET_CHARS, chunk_pages
from ingest.extract import Page, extract

CORPUS = Path(__file__).resolve().parent.parent / "corpus"

POLICY = """# Expense policy

Document EXP-3. Owner: Finance.

## Meals

Meals while travelling are reimbursed up to 60 USD a day. Alcohol is never
reimbursed, and a receipt is required for every item above 25 USD, which the
claimant uploads with the claim.

## Mileage

- Private car: 0.30 USD per km.
- Bicycle: 0.10 USD per km.
- Taxis only when no public transport runs.
- Parking at the office is not reimbursed.

### Exceptions

A director may approve mileage above 500 km a month in writing. The approval is
attached to the claim, and Finance checks it before the payment run.
"""


def chunks_of(text: str, **kwargs):
    return chunk_pages([Page(number=1, text=text)], **kwargs)


def test_chunks_never_cross_a_heading():
    chunks = chunks_of(POLICY)
    sections = [c.section for c in chunks]
    assert sections == [
        "Expense policy > Meals",
        "Expense policy > Mileage",
        "Expense policy > Mileage > Exceptions",
    ]
    meals, mileage, exceptions = chunks
    assert meals.text.startswith("# Expense policy")  # the short preamble merged forward
    assert "## Meals" in meals.text and "Mileage" not in meals.text
    assert mileage.text.startswith("## Mileage")
    assert "Taxis only" in mileage.text and "director" not in mileage.text
    assert exceptions.text.startswith("### Exceptions")


def test_a_list_stays_in_one_chunk():
    mileage = chunks_of(POLICY)[1]
    assert "- Private car" in mileage.text and "- Taxis only" in mileage.text


def test_ords_are_dense_and_pages_kept():
    chunks = chunk_pages([Page(1, POLICY), Page(2, "## Appendix\n\n" + "Plain text. " * 20)])
    assert [c.ord for c in chunks] == list(range(len(chunks)))
    assert chunks[-1].page == 2
    # The heading stack carries over the page break.
    assert chunks[-1].section == "Expense policy > Appendix"


def test_long_section_splits_at_block_boundaries_and_repeats_the_heading():
    paragraphs = [f"Paragraph {i}. " + "Words in a clause about refunds. " * 12 for i in range(6)]
    text = "## Refunds\n\n" + "\n\n".join(paragraphs)
    chunks = chunks_of(text)
    assert len(chunks) > 1
    for c in chunks:
        assert c.text.startswith("## Refunds")
        assert c.section == "Refunds"
        assert len(c.text) <= TARGET_CHARS + 50
    # No paragraph is split across two chunks.
    for p in paragraphs:
        assert sum(p.strip() in c.text for c in chunks) == 1


def test_one_huge_block_falls_back_to_windows():
    block = "Sentence about the escalation process. " * 80  # ~3.1k chars, no blank lines
    chunks = chunks_of("## Escalation\n\n" + block)
    assert len(chunks) >= 4
    for c in chunks:
        assert c.text.startswith("## Escalation")
        assert len(c.text) <= TARGET_CHARS + 2


def test_no_headings_still_chunks_by_size():
    chunks = chunks_of("\n\n".join(["Plain paragraph text. " * 15] * 5))
    assert len(chunks) >= 2
    assert all(c.section is None for c in chunks)


def test_fenced_code_is_not_split_on_blank_lines_or_read_as_headings():
    text = "## Setup\n\nRun this:\n\n```\n# not a heading\n\nstill code\n```\n\nThen restart."
    chunks = chunks_of(text)
    assert len(chunks) == 1
    assert chunks[0].section == "Setup"
    assert "# not a heading\n\nstill code" in chunks[0].text


def test_short_tail_section_joins_the_previous_chunk():
    text = (
        "## Main\n\n" + "Enough body text to stand alone as a chunk. " * 5 + "\n\n## Note\n\nShort."
    )
    chunks = chunks_of(text)
    assert len(chunks) == 1
    assert chunks[0].text.endswith("## Note\n\nShort.")


def test_empty_and_whitespace_pages_produce_nothing():
    assert chunk_pages([Page(1, ""), Page(2, "   \n\n  ")]) == []


def test_overlap_must_be_smaller_than_target():
    with pytest.raises(ValueError):
        chunks_of("x", target=100, overlap=100)


@pytest.mark.parametrize("path", sorted((CORPUS / "acme").glob("*.md")), ids=lambda p: p.name)
def test_corpus_documents_chunk_cleanly(path: Path):
    chunks = chunk_pages(extract(path))
    assert chunks
    assert all(len(c.text) >= MIN_CHUNK_CHARS or len(chunks) == 1 for c in chunks)
    assert all(len(c.text) <= TARGET_CHARS + 100 for c in chunks)
