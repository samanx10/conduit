"""The leaf-ir contract: this service's ONNX path against sentence-transformers.

contracts/embedding-leaf-ir.json was written by tools/make_golden.py from the
reference implementation (PyTorch). Floats from ONNX Runtime differ in the last
bits across CPUs and thread counts, so the checks are cosine >= 0.999 per vector
and pairwise cosines within 0.002, never exact equality.
"""

from __future__ import annotations

import json
from pathlib import Path

import numpy as np

from embedder.models import OnnxEncoder

GOLDEN = Path(__file__).resolve().parents[2] / "contracts" / "embedding-leaf-ir.json"


def golden() -> dict:
    return json.loads(GOLDEN.read_text(encoding="utf-8"))


def test_golden_is_for_the_pinned_model(leaf_ir: OnnxEncoder):
    g = golden()
    assert g["model"] == leaf_ir.model_id
    assert g["dim"] == leaf_ir.dim == 768
    assert g["query_prefix"] == leaf_ir.spec.query_prefix


def test_vectors_match_sentence_transformers(leaf_ir: OnnxEncoder):
    g = golden()
    got, tokens = leaf_ir.embed([i["text"] for i in g["items"]])
    assert tokens > 0
    want = np.array([i["vector"] for i in g["items"]], dtype=np.float32)
    want /= np.linalg.norm(want, axis=1, keepdims=True)
    cos = (got * want).sum(axis=1)
    assert cos.min() >= 0.999, dict(
        zip([i["text"][:40] for i in g["items"]], cos.round(5), strict=True)
    )
    np.testing.assert_allclose(np.linalg.norm(got, axis=1), 1.0, atol=1e-5)
    for c in g["cosines"]:
        assert abs(float(got[c["a"]] @ got[c["b"]]) - c["cosine"]) <= 0.002, c


def test_a_vector_does_not_depend_on_its_batch(leaf_ir: OnnxEncoder):
    # Padding is masked out, so a text embeds the same alone or beside a long
    # one. (The int8 export failed exactly this in the spike: ADR-009.)
    texts = [i["text"] for i in golden()["items"]]
    together, _ = leaf_ir.embed(texts)
    alone = np.vstack([leaf_ir.embed([t])[0] for t in texts])
    assert (together * alone).sum(axis=1).min() >= 0.99999


def test_the_query_prefix_matters_and_ranking_is_semantic(leaf_ir: OnnxEncoder):
    g = golden()
    by_text = {i["text"]: idx for idx, i in enumerate(g["items"])}
    vecs, _ = leaf_ir.embed([i["text"] for i in g["items"]])
    q = vecs[by_text[g["query_prefix"] + "How long does a customer have to ask for a refund?"]]
    refund = vecs[by_text["A customer may request a refund within 30 days of the invoice date."]]
    mfa = vecs[by_text["The MFA device clock must be within 60 seconds of the server time."]]
    assert float(q @ refund) > float(q @ mfa) + 0.1


def test_inputs_longer_than_the_context_are_truncated(leaf_ir: OnnxEncoder):
    long = "The approver confirms the change ticket and records the outcome. " * 200
    vecs, tokens = leaf_ir.embed([long])
    assert vecs.shape == (1, 768)
    assert tokens == 512
