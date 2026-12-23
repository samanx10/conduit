"""PDF headings: recovered from the outline, else from the fonts.

Built on the fly, like the other PDF tests: one PDF whose headings are set in
the body font (so only its bookmarks know them), and ones whose headings are
only visible as larger or bold type.
"""

from __future__ import annotations

from pathlib import Path

import pymupdf

from ingest.chunk import chunk_pages
from ingest.extract import extract

Line = tuple[str, float, str]  # text, size, font ("helv" regular, "hebo" bold)

BODY = (
    "A customer may request a refund within 30 days of the invoice date. Refunds "
    "for annual plans are prorated from the cancellation date."
)
MORE = (
    "When a charge fails, the account enters a grace period of 14 days. Three "
    "automated retries run on days 1, 5 and 12."
)


def write_pdf(path: Path, pages: list[list[Line]], toc: list[list[object]] | None = None) -> Path:
    doc = pymupdf.open()
    for lines in pages:
        page = doc.new_page()
        y = 72.0
        for text, size, font in lines:
            # One textbox per paragraph, so each is its own block, as in a real PDF.
            rect = pymupdf.Rect(72, y, 520, y + size * 8)
            page.insert_textbox(rect, text, fontsize=size, fontname=font)
            y += size * (2 + len(text) // 70) * 1.4 + 10
    if toc:
        doc.set_toc(toc)
    doc.save(path)
    doc.close()
    return path


def sections(path: Path) -> list[tuple[int, str | None]]:
    return [(c.page, c.section) for c in chunk_pages(extract(path))]


def test_outline_headings_become_sections_even_in_the_body_font(tmp_path):
    # Every line is 11pt regular: only the outline says which lines are headings.
    path = write_pdf(
        tmp_path / "outlined.pdf",
        [
            [("Billing policy", 11, "helv"), ("Refunds", 11, "helv"), (BODY, 11, "helv")],
            [("Failed payments", 11, "helv"), (MORE, 11, "helv")],
        ],
        toc=[[1, "Billing policy", 1], [2, "Refunds", 1], [2, "Failed payments", 2]],
    )
    pages = extract(path)
    assert pages[0].text.startswith("# Billing policy\n\n## Refunds\n\nA customer")
    assert "## Failed payments" in pages[1].text
    assert sections(path) == [
        (1, "Billing policy > Refunds"),
        (2, "Billing policy > Failed payments"),
    ]


def test_an_outline_title_missing_from_the_page_is_not_invented(tmp_path):
    path = write_pdf(
        tmp_path / "stale-outline.pdf",
        [[("Refunds", 11, "helv"), (BODY, 11, "helv")]],
        toc=[[1, "Chapter one", 1], [1, "Refunds", 1]],
    )
    text = extract(path)[0].text
    assert "Chapter one" not in text
    assert text.startswith("# Refunds\n\n")


def test_larger_type_is_a_heading_and_size_sets_the_level(tmp_path):
    path = write_pdf(
        tmp_path / "sized.pdf",
        [
            [
                ("Acme billing policy", 20, "helv"),
                ("Refunds", 14, "helv"),
                (BODY, 11, "helv"),
                (BODY.replace("30", "60"), 11, "helv"),
            ],
            [("Failed payments", 14, "helv"), (MORE, 11, "helv")],
        ],
    )
    pages = extract(path)
    assert "# Acme billing policy" in pages[0].text
    assert "## Refunds" in pages[0].text
    assert sections(path)[-1] == (2, "Acme billing policy > Failed payments")
    assert all(
        section is not None and section.endswith(("Refunds", "Failed payments"))
        for _, section in sections(path)
    )


def test_a_short_bold_line_on_its_own_is_a_heading(tmp_path):
    path = write_pdf(
        tmp_path / "bold.pdf",
        [
            [
                ("Expense policy", 18, "helv"),
                ("Meals and travel", 11, "hebo"),
                ("Meals while travelling are reimbursed up to 60 USD per day.", 11, "helv"),
                ("Mileage", 11, "hebo"),
                (
                    "Private car: 0.30 USD per kilometre, from the office, not from home.",
                    11,
                    "helv",
                ),
                (BODY, 11, "helv"),
            ]
        ],
    )
    text = extract(path)[0].text
    assert "# Expense policy" in text
    assert "## Meals and travel" in text
    assert "## Mileage" in text
    # A bold sentence is not a heading: it ends like one.
    assert "## Private car" not in text


def test_a_pdf_without_structure_has_paragraphs_but_no_sections(tmp_path):
    path = write_pdf(tmp_path / "plain.pdf", [[(BODY, 11, "helv"), (MORE, 11, "helv")]])
    pages = extract(path)
    assert "#" not in pages[0].text
    # Blocks are separated, so the chunker sees two paragraphs.
    assert "\n\n" in pages[0].text
    assert sections(path) == [(1, None)]


def test_everything_bold_means_no_bold_headings(tmp_path):
    # A deck-like file where every line is short and bold: the rule is wrong
    # for it, so nothing becomes a heading.
    path = write_pdf(
        tmp_path / "all-bold.pdf",
        [
            [
                ("Quarterly review", 11, "hebo"),
                ("Revenue up", 11, "hebo"),
                ("Churn down", 11, "hebo"),
            ]
        ],
    )
    assert "#" not in extract(path)[0].text
