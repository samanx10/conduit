# embedder

Conduit's local embeddings sidecar (ADR-009). It serves `MongoDB/mdbr-leaf-ir`
(23M parameters, 768 dimensions, Apache-2.0) from its fp32 ONNX export over an
OpenAI-compatible `POST /v1/embeddings`, so the gateway (queries) and the ingest
worker (chunks) share one implementation of the model. The same client code
talks to a workspace's own OpenAI-compatible or Gemini provider.

```bash
uv sync
uv run python -m embedder.fetch          # pinned model files into .models/ (sha256-checked)
uv run python -m embedder.server         # http://127.0.0.1:8090
curl -s localhost:8090/v1/embeddings -d '{"model":"leaf-ir","input":["hello"]}' | head -c 200
uv run pytest -q                         # golden vectors need the model; EMBEDDER_REQUIRE_MODELS=1 fails instead of skipping
uv run python -m embedder.bench          # cold start, RSS, query latency, ingest throughput
```

| Variable | Default | Meaning |
| --- | --- | --- |
| `EMBEDDER_ADDR` | `127.0.0.1:8090` (`0.0.0.0:8090` in the image) | listen address |
| `EMBEDDER_MODELS` | `leaf-ir` | comma list from `models.json` |
| `EMBEDDER_MODEL_DIR` | `.models` (`/models` in the image) | one directory per model |
| `EMBEDDER_THREADS` | `min(4, cpus)` | ONNX Runtime intra-op threads per encode |
| `EMBEDDER_CONCURRENCY` | `2` | encodes at once; the rest wait |
| `EMBEDDER_QUEUE_TIMEOUT` | `2` | seconds a request waits for a slot before 429 |
| `EMBEDDER_MAX_BATCH` | `256` | inputs per request (413 above) |
| `EMBEDDER_MAX_CHARS` | `8000` | characters per input (413 above) |
| `EMBEDDER_MAX_BODY_BYTES` | `4194304` | request body (413 above) |
| `EMBEDDER_VERIFY` | `1` | re-check every model file's sha256 at start |

Prefixes are not applied here. leaf-ir expects queries to start with
`Represent this sentence for searching relevant passages: ` and passages to have
none; the gateway and the worker read both from the `embedding_spaces` row.

`contracts/embedding-leaf-ir.json` holds reference vectors from
sentence-transformers (`tools/make_golden.py`); `tests/test_golden.py` requires
cosine >= 0.999 against them. `tools/compare_exports.py` reruns the spike that
chose the fp32 export over int8.
