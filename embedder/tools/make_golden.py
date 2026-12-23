"""Write contracts/embedding-leaf-ir.json from the reference implementation.

The expected vectors come from sentence-transformers itself (PyTorch), not from
this service's ONNX path, so the golden test is a real parity check: if the
pooling, the Dense projection, the tokenizer settings or the ONNX file drift,
tests/test_golden.py fails. Regenerate only on a deliberate model change:

    uv run --with "sentence-transformers>=5" --with torch python tools/make_golden.py

The canary text's vector is what the gateway compares the running embedder
against at start (embedding_spaces.fingerprint).
"""

from __future__ import annotations

import json
import re
import sys
from itertools import combinations
from pathlib import Path

HERE = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(HERE))

from sentence_transformers import SentenceTransformer  # noqa: E402

from embedder.manifest import load_manifest  # noqa: E402

OUT = HERE.parent / "contracts" / "embedding-leaf-ir.json"
CANARY = "Conduit embedding canary: refunds are issued within 30 days of the invoice date."

QUERIES = [
    "How long does a customer have to ask for a refund?",
    "VPN says authentication failed after a password change, what should I check?",
    "who signs off on expense reports over 5000 dollars",
]
PASSAGES = [
    CANARY,
    "A customer may request a refund within 30 days of the invoice date.",
    "If the VPN rejects your credentials after a reset, clear the saved password in the client.",
    "Expense reports above $5,000 need approval from the finance director.",
    "The MFA device clock must be within 60 seconds of the server time.",
    "INV-2291: net-30 terms, Café Münster, 東京 — 🎉",
]


def main() -> None:
    spec = load_manifest()["leaf-ir"]
    # The reference loads the full repo (PyTorch weights) at the same pinned revision.
    st = SentenceTransformer(spec.repo, revision=spec.revision, device="cpu")
    items = [{"kind": "query", "text": spec.query_prefix + q} for q in QUERIES]
    items += [{"kind": "passage", "text": p} for p in PASSAGES]
    vectors = st.encode([i["text"] for i in items], normalize_embeddings=True)
    for item, v in zip(items, vectors, strict=True):
        item["vector"] = [round(float(x), 5) for x in v]
    cosines = [
        {"a": a, "b": b, "cosine": round(float(vectors[a] @ vectors[b]), 5)}
        for a, b in combinations(range(len(items)), 2)
    ]
    text = json.dumps(
        {
            "note": "leaf-ir golden vectors from sentence-transformers (the reference). Tests "
            "assert cosine >= 0.999 per vector and pairwise cosines within 0.002: ONNX "
            "Runtime floats differ in the last bits across CPUs and thread counts, so "
            "exact equality would be flaky. Queries already carry the query prefix. "
            "Regenerate with embedder/tools/make_golden.py.",
            "model": spec.id,
            "dim": spec.dim,
            "query_prefix": spec.query_prefix,
            "canary": CANARY,
            "items": items,
            "cosines": cosines,
        },
        indent=1,
        ensure_ascii=False,
    )
    # One line per vector keeps the file reviewable.
    text = re.sub(
        r"\[\s*(-?[0-9][^\[\]{}]*?)\s*\]", lambda m: "[" + " ".join(m.group(1).split()) + "]", text
    )
    OUT.write_text(text + "\n", encoding="utf-8")
    print(f"wrote {OUT} ({len(items)} vectors)")


if __name__ == "__main__":
    main()
