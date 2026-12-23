"""Measure the embedder where it runs: cold start, memory, query latency, ingest throughput.

    uv run python -m embedder.bench                  # leaf-ir, threads 1, 2 and 4
    uv run python -m embedder.bench --threads 2 --json

Query: one ~16-token question (with the query prefix), the gateway's request
shape, 50 warm-up calls then 300 timed. Ingest: 256 passages of ~200 tokens
(the chunker's size), embedded as one request the way the worker sends them.
Numbers are for the machine this runs on; ADR-009 records where each was taken.
"""

from __future__ import annotations

import argparse
import json
import os
import platform
import resource
import statistics
import sys
import time
from pathlib import Path

from embedder.fetch import DEFAULT_DIR
from embedder.manifest import load_manifest
from embedder.models import load

QUERY = "How long does a customer have to ask for a refund after an invoice?"
PASSAGE = (
    "Refunds are issued to the original payment method within ten business days of approval. "
    "A customer may ask for a refund within 30 days of the invoice date; after that, finance "
    "reviews each request and may offer account credit instead. Annual plans are refunded pro "
    "rata for the unused months, minus any discount that was applied at purchase. "
)


def rss_mb() -> float:
    peak = resource.getrusage(resource.RUSAGE_SELF).ru_maxrss
    # bytes on macOS, kilobytes on Linux
    return peak / (1 << 20) if sys.platform == "darwin" else peak / 1024


def bench(model: str, threads: int, onnx: str | None) -> dict:
    spec = load_manifest()[model]
    if onnx:
        spec = type(spec)(**{**spec.__dict__, "onnx": onnx})
    root = Path(os.environ.get("EMBEDDER_MODEL_DIR", str(DEFAULT_DIR)))
    t0 = time.perf_counter()
    enc = load(spec, root / spec.name, threads=threads, check=onnx is None)
    cold = time.perf_counter() - t0
    q = spec.query_prefix + QUERY
    for _ in range(50):
        enc.embed([q])
    lat = []
    for _ in range(300):
        s = time.perf_counter()
        enc.embed([q])
        lat.append((time.perf_counter() - s) * 1000)
    lat.sort()
    docs = [f"{i}. {PASSAGE * 3}" for i in range(256)]
    s = time.perf_counter()
    _, tokens = enc.embed(docs)
    dt = time.perf_counter() - s
    return {
        "model": spec.id,
        "onnx": spec.onnx,
        "threads": threads,
        "cold_start_s": round(cold, 2),
        "query_p50_ms": round(statistics.median(lat), 2),
        "query_p95_ms": round(lat[int(len(lat) * 0.95)], 2),
        "ingest_chunks_per_s": round(256 / dt, 1),
        "ingest_tokens_per_chunk": round(tokens / 256),
        "peak_rss_mb": round(rss_mb(), 0),
    }


def main() -> int:
    parser = argparse.ArgumentParser(description="Benchmark the embedder")
    parser.add_argument("--model", default="leaf-ir")
    parser.add_argument("--threads", default="1,2,4")
    parser.add_argument(
        "--onnx", default=None, help="another ONNX file in the model dir (unverified)"
    )
    parser.add_argument("--json", action="store_true")
    args = parser.parse_args()
    rows = [bench(args.model, int(t), args.onnx) for t in args.threads.split(",")]
    if args.json:
        print(
            json.dumps(
                {"machine": platform.platform(), "cpu": platform.processor(), "rows": rows},
                indent=2,
            )
        )
        return 0
    print(f"machine: {platform.platform()} ({os.cpu_count()} cpus)")
    for r in rows:
        print(
            f"{r['onnx']} threads={r['threads']}: cold {r['cold_start_s']}s, query p50 "
            f"{r['query_p50_ms']} ms p95 {r['query_p95_ms']} ms, ingest "
            f"{r['ingest_chunks_per_s']} chunks/s (~{r['ingest_tokens_per_chunk']} tokens each), "
            f"peak RSS {r['peak_rss_mb']} MB"
        )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
