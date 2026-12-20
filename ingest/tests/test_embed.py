"""The embedding contract.

The worker embeds chunks in Python and the gateway embeds queries in Go. If the
two ever disagree, retrieval returns plausible nonsense and nothing errors. The
golden fixture is the tripwire: this test and the Go one both read it, so a
change to either implementation fails a test instead of a demo.

Regenerate deliberately: uv run python -m tests.test_embed --write
"""

from __future__ import annotations

import json
import math
from pathlib import Path

import pytest

from ingest.embed import HashingEmbedder, tokenize

GOLDEN = Path(__file__).resolve().parents[2] / "contracts" / "embedding-hashing-v1.json"
DIM = 768


def test_tokenizer_matches_the_documented_rule():
    expected = ["invoice", "inv", "2291", "net", "30", "terms"]
    assert tokenize("Invoice INV-2291, net-30 terms.") == expected
    assert tokenize("  ") == []
    assert tokenize("Café_Münster 3.5") == ["café", "münster", "3", "5"]


def test_vector_is_unit_length():
    vector = HashingEmbedder(DIM).embed_one("refund policy for annual plans")
    assert len(vector) == DIM
    assert math.isclose(math.sqrt(sum(v * v for v in vector)), 1.0, rel_tol=1e-9)


def test_empty_text_is_all_zeros():
    # Cosine distance is undefined here; a zero vector ranks last instead of
    # landing somewhere arbitrary.
    assert HashingEmbedder(DIM).embed_one("...") == [0.0] * DIM


def test_similar_text_ranks_above_unrelated_text():
    embedder = HashingEmbedder(DIM)
    query = embedder.embed_one("how long is the refund window")
    related = embedder.embed_one("A customer may request a refund within 30 days of the invoice.")
    unrelated = embedder.embed_one("The MFA device clock must be within 60 seconds.")

    def cosine(a: list[float], b: list[float]) -> float:
        return sum(x * y for x, y in zip(a, b, strict=True))

    assert cosine(query, related) > cosine(query, unrelated)


def test_matches_the_cross_language_golden_fixture():
    golden = json.loads(GOLDEN.read_text())
    assert golden["model"] == "hashing-v1"
    assert golden["dim"] == DIM

    embedder = HashingEmbedder(golden["dim"])
    for case in golden["cases"]:
        vector = embedder.embed_one(case["text"])
        for index, expected in case["nonzero"].items():
            assert vector[int(index)] == pytest.approx(expected, abs=1e-9), case["text"]
        nonzero = {i for i, v in enumerate(vector) if v != 0.0}
        assert nonzero == {int(i) for i in case["nonzero"]}, case["text"]


def _write_golden() -> None:
    texts = [
        "refund policy",
        "A customer may request a refund within 30 days of the invoice date.",
        "INV-2291",
        "VPN authentication failed after a password change",
        "",
    ]
    embedder = HashingEmbedder(DIM)
    cases = []
    for text in texts:
        vector = embedder.embed_one(text)
        cases.append(
            {"text": text, "nonzero": {str(i): v for i, v in enumerate(vector) if v != 0.0}}
        )
    GOLDEN.parent.mkdir(parents=True, exist_ok=True)
    GOLDEN.write_text(
        json.dumps(
            {
                "model": "hashing-v1",
                "dim": DIM,
                "note": (
                    "Golden vectors for the hashing-v1 embedder, read by both "
                    "ingest/tests/test_embed.py and gateway/internal/embed/embed_test.go. "
                    "Only non-zero components are stored, keyed by index."
                ),
                "cases": cases,
            },
            indent=2,
        )
        + "\n"
    )


if __name__ == "__main__":
    _write_golden()
    print(f"wrote {GOLDEN}")
