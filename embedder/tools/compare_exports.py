"""The ADR-009 spike, reproducible: every ONNX export of leaf-ir against sentence-transformers.

    uv run --with "sentence-transformers>=5" --with torch --with huggingface_hub \
        python tools/compare_exports.py

Downloads the repo snapshot at the pinned revision (fp32, fp16 and int8 ONNX
files plus the PyTorch weights) into the Hugging Face cache, embeds the golden
texts with sentence-transformers and with this service's pipeline over each
export, and prints the worst cosine against the reference, whether a text's
vector depends on what it is batched with, and single-query latency.
"""

from __future__ import annotations

import json
import sys
import time
from dataclasses import replace
from pathlib import Path

import numpy as np

HERE = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(HERE))

from huggingface_hub import snapshot_download  # noqa: E402
from sentence_transformers import SentenceTransformer  # noqa: E402

from embedder.manifest import load_manifest  # noqa: E402
from embedder.models import load  # noqa: E402

GOLDEN = HERE.parent / "contracts" / "embedding-leaf-ir.json"
EXPORTS = ["onnx/model.onnx", "onnx/model_fp16.onnx", "onnx/model_quantized.onnx"]


def main() -> None:
    spec = load_manifest()["leaf-ir"]
    snap = Path(snapshot_download(spec.repo, revision=spec.revision))
    texts = [i["text"] for i in json.loads(GOLDEN.read_text(encoding="utf-8"))["items"]]
    ref = SentenceTransformer(str(snap), device="cpu").encode(texts, normalize_embeddings=True)
    for onnx in EXPORTS:
        enc = load(replace(spec, onnx=onnx), snap, threads=2, check=False)
        got, _ = enc.embed(texts)
        alone = np.vstack([enc.embed([t])[0] for t in texts])
        q = [spec.query_prefix + "How long does a customer have to ask for a refund?"]
        for _ in range(20):
            enc.embed(q)
        lat = sorted(_time(enc, q) for _ in range(200))
        print(
            f"{onnx}: min cosine vs sentence-transformers {float((got * ref).sum(1).min()):.5f}, "
            f"batch vs alone {float((got * alone).sum(1).min()):.6f}, "
            f"query p50 {lat[100]:.2f} ms (2 threads)"
        )


def _time(enc, q: list[str]) -> float:
    s = time.perf_counter()
    enc.embed(q)
    return (time.perf_counter() - s) * 1000


if __name__ == "__main__":
    main()
