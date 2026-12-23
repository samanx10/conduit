# Conduit embeddings: research and recommendation

_2026-12-23. Scope: replace `hashing-v1` as the default vector channel (STATUS.md Known gaps #1 and #4, ADR-003, ADR-007, ADR-008) without the platform paying for model calls. Local code read: `conduit/` at the phase-7 state (read-only)._

---

## 1. Where things stand (from the code)

| Piece | Where | What it does today |
| --- | --- | --- |
| Ingest embedder | `ingest/ingest/embed.py` | `HashingEmbedder` (FNV-1a hashing trick, sublinear tf, L2 norm, 768 dims). `get_embedder(model, dim)` raises for anything other than `hashing-v1`. |
| Ingest call site | `ingest/ingest/worker.py:278-296` | `get_embedder(settings.embedding_model, settings.embedding_dim)`, then batches of `EMBED_BATCH = 256` inside the one fenced transaction that deletes old chunks and writes new ones. |
| Query embedder | `gateway/internal/embed/embed.go` | Same algorithm in Go, behind `Embedder{Model, Dim, Embed(ctx, texts)}`. Pinned against Python by `contracts/embedding-hashing-v1.json`. |
| Query call site (request path) | `gateway/internal/retrieval/retrieval.go:174` `(*Repository).vector` | `r.embedder.Embed(ctx, []string{text})` once per search, zero vector short-circuits, then `ORDER BY embedding <=> $3` inside `scopedQuery` (tenant + ACL + ready). Used by `/v1/search`, `/v1/search/debug`, `/v1/answer` and the MCP `search_documents` tool. Wired in `cmd/gateway/main.go:195` with `embed.NewHashing(cfg.EmbeddingDim)` regardless of config. |
| Startup contract | `cmd/gateway/main.go:131-166` | Refuses to start unless `EMBEDDING_MODEL == hashing-v1`, the `settings` row matches, and `chunks.embedding` column width == `settings.embedding_dim`. |
| Schema | `db/migrations/00001_core.sql` | `settings(embedding_model, embedding_dim, text_search_config)` singleton = (`hashing-v1`, 768, `english`). `chunks.embedding vector(768) NOT NULL`, `chunks_embedding_idx` HNSW `vector_cosine_ops` (default m/ef), GIN on `tsv`, btree on `tenant_id`. `chunks.id` is `bigserial`. Runtime roles (00100) grant `SELECT ON settings` to both services. |
| Answer gate | `gateway/internal/answer/answer.go:107-118, 186` | Evidence if any hit has `VectorScore >= 0.30` **or** a chunk covers >= 50% of the question's content terms. Comment says both are hashing-v1 properties to re-measure. |
| Eval | `evals/retrieval/run.py`, `questions.json`, `results.md` | 30 questions (22 answerable, 9 paraphrased; 5 ACL; 3 unanswerable) over 12 acme docs. Vector recall@5 0.773 / MRR 0.686, keyword 0.955 / 0.833, hybrid 0.955 / 0.777. 3/3 unanswerable refused, **9/22 answerable falsely refused**. |
| Latency | STATUS.md | MCP `search_documents` end to end p50 2.89 ms / p95 3.22 ms; execute (hybrid search incl. hashing embed) p95 1.04 ms. CI fails if pipeline overhead excl. execute p95 > 10 ms. |
| Pain points | | (a) no semantic signal: paraphrases miss; hybrid MRR is *worse* than keyword; (b) the gate is tuned to a lexical score; (c) one fixed `vector(768)` column means any model change is a migration + full re-embed with no way to run two models side by side; (d) ADR-008 notes filtered HNSW can starve small tenants (no `hnsw.iterative_scan` set yet). |

---

## 2. Candidates

### 2.1 Local open models (CPU, no key, commercial license)

Quality column: BEIR / MTEB-Retrieval average nDCG@10 (15 BEIR sets) as published on the model cards; same benchmark family so roughly comparable, not re-measured by us. Latency is **our estimate** for ONNX Runtime fp32/int8 on one core, a ~16-token query, Apple M-series or a current x86 vCPU; it must be measured (see 4.9).

| Model | Params | Dims (MRL) | BEIR nDCG@10 | License | ONNX / size | Est. query latency CPU | Est. ingest (200-token chunks, 2 vCPU) | Notes |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| **MongoDB/mdbr-leaf-ir** (Sep 2025, ACL 2026) | 23M (MiniLM-L6 backbone + 384->768 Dense) | 768 (MRL to 256) | **53.55** standard, **54.03** asymmetric ([card](https://huggingface.co/MongoDB/mdbr-leaf-ir)); paper v2: 53.9 / 54.8 ([arXiv 2509.12539](https://arxiv.org/html/2509.12539v2)) | Apache-2.0 | `onnx/model_quantized` 23 MB, fp32 91 MB, fp16 46 MB | ~1-4 ms | ~100-250 chunks/s | #1 on BEIR at <=100M params per card. Query prefix `Represent this sentence for searching relevant passages: `. Teacher-aligned with arctic-embed-m-v1.5: docs can be embedded by the teacher and queries by leaf-ir. Paper: 6.5x (docs) / 7.3x (queries) faster than the teacher on an i3.large CPU. Int8 calibration range +/-0.3. |
| Snowflake/snowflake-arctic-embed-m-v1.5 | 109M | 768 (MRL 256) | **55.14** at 768; 54.2 at 256; int4@256 53.7 ([Snowflake README](https://github.com/Snowflake-Labs/arctic-embed)) | Apache-2.0 | ~110 MB int8 / 436 MB fp32 | ~6-15 ms | ~15-40 chunks/s | Best quality in the "fits a laptop" class; ~6.5x slower than leaf-ir on docs. Same query prefix. |
| Snowflake/snowflake-arctic-embed-s | 33M | 384 | 51.98 ([card](https://huggingface.co/Snowflake/snowflake-arctic-embed-s)) | Apache-2.0 | fastembed 0.13 GB | ~2-5 ms | ~80-200 | Built into fastembed. |
| Snowflake/snowflake-arctic-embed-xs | 22M | 384 | 50.15 | Apache-2.0 | fastembed 0.09 GB | ~1-3 ms | ~120-300 | |
| BAAI/bge-small-en-v1.5 | 33M | 384 | 51.68 | MIT | fastembed 0.067 GB (quantized) | ~2-5 ms | ~80-200 | The de facto default everywhere (fastembed default). |
| ibm-granite/granite-embedding-small-english-r2 | 47M (ModernBERT) | 384 | 50.9 BEIR; MTEB-v2 retrieval 53.9 = bge-small ([card](https://huggingface.co/ibm-granite/granite-embedding-small-english-r2)) | Apache-2.0 | no official ONNX on card | ~3-6 ms | ~60-150 | 8192-token context; strong on code (CoIR 53.8) and long docs. Not needed: our chunks are <=900 chars. |
| intfloat/e5-small-v2 | 33M | 384 | 49.04 | MIT | yes | ~2-5 ms | ~80-200 | Needs `query:` / `passage:` prefixes. |
| thenlper/gte-small | 33M | 384 | ~49.5 (MTEB retrieval) | MIT | yes | ~2-5 ms | ~80-200 | |
| sentence-transformers/all-MiniLM-L6-v2 | 23M | 384 | **41.95** | Apache-2.0 | 0.09 GB | ~1-3 ms | ~120-300 | Barely above BM25 (41.1) on BEIR. Not a retrieval model. Rejected. |
| nomic-embed-text-v1.5 | 137M | 768 (MRL 64-768) | 53.25 (MTEB retr., per Snowflake table) | Apache-2.0 | fastembed 0.52 GB | ~8-15 ms | ~15-35 | Prefixes `search_query:` / `search_document:`; 8192 ctx. Slower and lower than arctic-m-v1.5. |
| nomic-embed-text-v2-moe | 475M total (305M active) | 768 (MRL 256) | multilingual focus | Apache-2.0 | ~1 GB | ~20-40 ms | slow | Only if multilingual matters. |
| google/EmbeddingGemma-300m (2025) | 308M | 768 (MRL 512/256/128) | MTEB multilingual v2 mean 61.15; English v2 ~69 (all tasks, not retrieval-only) ([model card](https://ai.google.dev/gemma/docs/embeddinggemma/model_card)) | **Gemma Terms of Use** (gated, prohibited-use policy flows down) | QAT int4/int8 checkpoints; no fp16 activations | ~15-40 ms | ~10-25 | Good quality, but a custom license we would have to pass on to every self-hoster, and 13x the params of leaf-ir. Rejected as default; fine as an operator option via Ollama. |
| intfloat/multilingual-e5-small | 118M | 384 | lower on English BEIR | MIT | yes | ~5-10 ms | ~30-60 | The pick if a tenant needs non-English; out of scope now (FTS config is `english` anyway). |
| Qwen3-Embedding-0.6B | 600M | 1024 (MRL) | MTEB 64.3 (all tasks) | Apache-2.0 | ~1.2 GB fp32 | ~40-100 ms | very slow on CPU | Too heavy for a laptop/small VM default. |

Sources for the cross-model BEIR numbers: [mdbr-leaf-ir card](https://huggingface.co/MongoDB/mdbr-leaf-ir) (re-lists arctic-s/xs, bge-small, granite-small-r2, e5-small-v2, MiniLM, text-embedding-3-small/large, BM25 on one table), [arctic-embed-s card](https://huggingface.co/Snowflake/snowflake-arctic-embed-s), [MongoDB LEAF blog](https://www.mongodb.com/company/blog/engineering/leaf-distillation-state-of-the-art-text-embedding-models), [fastembed supported models](https://qdrant.github.io/fastembed/examples/Supported_Models/).

Reference point: OpenAI `text-embedding-3-small` = 51.08 and `-3-large` = 55.43 on the same BEIR table. **leaf-ir (23M, free, offline) beats the paid small OpenAI model and is ~2 points under the large one.**

### 2.2 Serving runtimes

| Runtime | Fit | Image / RAM | Notes |
| --- | --- | --- | --- |
| **Own Python sidecar: onnxruntime + tokenizers + numpy** | Best | python:3.13-slim + ORT (~60 MB installed) + tokenizers + numpy + 23 MB model: est. 250-300 MB image, ~150-250 MB RSS | Full control over pooling, the leaf-ir Dense projection, prefixes, int8 file choice, thread count, model pinning by revision + sha256. Same uv/python toolchain as `ingest/`. ~150 lines. |
| fastembed (Qdrant) | Good | similar + fastembed deps | Built-in bge-small / arctic-s/xs/m / nomic; custom models via `add_custom_model` (CLS/mean pooling + normalize). Does not obviously cover leaf-ir's `2_Dense` projection, so we'd still hand-roll that part. Downloads models at runtime by default (must pre-bake). |
| Hugging Face TEI | OK as an alternative backend | official `cpu-1.x` and `cpu-arm64-1.x` images ([README](https://cdn.jsdelivr.net/gh/huggingface/text-embeddings-inference/README.md)); larger than our sidecar | Rust, fast, OpenAI-compatible `/v1/embeddings`. Apache-2.0 (some directories mislabel it HFOIL, which is TGI's old license). Support for a custom Dense module is model-family dependent, unverified for leaf-ir. Good for operators who want it; our client works with it unchanged (see 4.3). |
| Ollama | OK as an operator option | multi-GB image (bundles GPU runtimes), GGUF models | Has nomic-embed-text, mxbai, snowflake-arctic-embed, embeddinggemma, all-minilm. OpenAI-compatible `/v1/embeddings`. Too heavy as our default. |
| llama.cpp server | Possible | small binary, GGUF | Same `/v1/embeddings`. No real advantage over ORT for BERT-class encoders. |
| ONNX in Go (hugot / onnxruntime_go) | Rejected for now | needs cgo + `libonnxruntime.so`; breaks the distroless static gateway image; hugot's pure-Go backend is explicitly slow ([hugot docs](https://pkg.go.dev/github.com/knights-analytics/hugot)) | Saves one ~0.3 ms local HTTP hop, but brings a second implementation of tokenization + pooling (the exact drift ADR-003 fears), cgo in a security-sensitive binary, per-arch native libs in CI and images. Revisit only if the hop shows up in p95. |
| Gateway calls the ingest worker | Rejected | worker is a poller with no HTTP server | Would couple query availability to the batch worker's health and lease loop. |

### 2.3 BYOK APIs (tenant pays, platform pays nothing)

| Provider / model | Price (list) | Dims we'd use | Quality ref | Fit |
| --- | --- | --- | --- | --- |
| OpenAI `text-embedding-3-small` | $0.02 / 1M tokens | `dimensions: 768` (MRL-trained) | BEIR 51.08 | **v1 BYOK**. OpenAI-compatible protocol also covers Together, Fireworks, OpenRouter, Mistral (`mistral-embed`, 1024 fixed: not 768-compatible), vLLM, TEI, Ollama, LM Studio. |
| OpenAI `text-embedding-3-large` | $0.13 / 1M | `dimensions: 768` | BEIR 55.43 | v1 BYOK (same client). |
| Gemini `gemini-embedding-001` | $0.15 / 1M; free tier in AI Studio (~100 RPM, 1k RPD reported, [forum](https://discuss.ai.google.dev/t/gemini-embedding-free-tier-documentation/112553)) | `outputDimensionality: 768` (MRL; needs re-normalising below 3072) | top of MTEB multilingual at launch ([Google blog](https://developers.googleblog.com/en/gemini-embedding-available-gemini-api/)) | **v1 BYOK**; Conduit already stores AI Studio keys for answers (migration 00040). Free tier is too small for ingest of a real corpus; fine for queries. |
| Voyage `voyage-4-lite` | $0.02 / 1M, first 200M tokens free per account ([pricing](https://docs.voyageai.com/docs/pricing)) | 256/512/1024/2048 (no 768) | strong | v2: needs a 1024 space or MRL truncation of 1024->768 (not officially offered). |
| Cohere `embed-v4.0` | paid | 256/512/1024/1536 | strong | v2, same dimension caveat. |

All BYOK models send the tenant's document text to the tenant's own provider; that is a per-tenant opt-in, shown as such in Settings.

### 2.4 Storage and index choices (pgvector 0.8 in `pgvector/pgvector:pg17`)

- **halfvec(768)** instead of `vector(768)`: half the bytes (1.5 KB vs 3 KB per chunk), HNSW supports it (`halfvec_cosine_ops`), recall loss negligible for normalised embeddings. Use it.
- **Binary quantization** (`binary_quantize(embedding)::bit(768)` + Hamming HNSW + rerank by full cosine): only worth it past ~10M vectors. Not now; leave as a documented knob.
- **Matryoshka 256**: arctic-m-v1.5 keeps 99% quality at 256 dims; leaf-ir has the same profile per its paper. Not worth it at our scale (tens of thousands of chunks); 768 keeps the column width we already have and keeps BYOK models (OpenAI/Gemini at 768) in one shape.
- **HNSW vs IVFFlat**: HNSW. IVFFlat needs training on existing data (lists chosen from row count), degrades as data drifts, and needs re-`CREATE` after big re-embeds; HNSW builds incrementally, has better recall/latency, and pgvector 0.8 adds `hnsw.iterative_scan` which fixes ADR-008's filtered-tenant starvation. Set `SET LOCAL hnsw.ef_search = 100; SET LOCAL hnsw.iterative_scan = relaxed_order;` in the search transaction.
- **Different dimensions in one column**: pgvector allows an untyped column with per-dimension partial expression indexes, but a fixed `halfvec(768)` plus one **partial HNSW index per embedding space** (`WHERE space = N`) is simpler and keeps index scans from mixing models.

---

## 3. Recommendation

**Default (every instance, no key, offline): `MongoDB/mdbr-leaf-ir` (int8 ONNX, 768 dims, Apache-2.0) served by a new local `embedder` sidecar that both the Go gateway and the Python worker call over an OpenAI-compatible `POST /v1/embeddings`.**

Why leaf-ir over the obvious bge-small / arctic-s:

1. Best published BEIR score at <=100M params (53.6-53.9 vs 51.7-52.0), above paid `text-embedding-3-small`.
2. 23M params: query embed in low single-digit ms on one core, ingest several times faster than any 100M+ model; fits a 1-2 GB VM next to Postgres.
3. **768 dims**: same width as today's column and as OpenAI/Gemini at `dimensions=768`, so every space we offer shares one `halfvec(768)` shape.
4. Upgrade path with no query-side change: it is aligned with `snowflake-arctic-embed-m-v1.5`, so an operator with spare CPU can set the *document* encoder to arctic-m-v1.5 (asymmetric, +0.5-0.9 nDCG) while the gateway keeps embedding queries with the 23M model. Or go symmetric arctic-m-v1.5 (55.1) as a "quality" space.
5. Apache-2.0, ungated, pinned by HF revision.

**Fallback default if leaf-ir's ONNX/Dense packaging misbehaves in the spike:** `snowflake-arctic-embed-s` (384) or `bge-small-en-v1.5` (384), both one-liners in fastembed. They are 384-dim, so the schema would need the untyped-`halfvec` variant described at the end of 4.2.

**BYOK option: per-tenant "embedding space"** chosen in Settings: `openai` (any OpenAI-compatible endpoint + model that can return 768 dims: OpenAI 3-small/3-large with `dimensions: 768`, or a self-hosted TEI/vLLM/Ollama model with 768 native dims) and `gemini` (`gemini-embedding-001`, `outputDimensionality: 768`). Uses the existing sealed `tenant_model_keys` store (AES-GCM, tenant AAD) or a second key row of kind `embedding`. Switching space queues a background re-embed; the tenant keeps searching the old space until the new one is complete.

**How Go gets query vectors:**
- Local spaces: `HTTPEmbedder` -> `EMBEDDER_URL` (sidecar on the compose network / same pod), 1 text per call, 250 ms timeout, in-process LRU cache (space + normalised text -> vector, 10k entries) so repeated agent queries cost nothing.
- BYOK spaces: the same OpenAI-compatible client pointed at the tenant's base URL with the tenant's key (or the Gemini client), 2 s timeout, same LRU (keyed per tenant for BYOK).
- On embedder error or timeout: **degrade, don't fail**: hybrid runs keyword-only, the response/debugger carries `vector: "unavailable"`, an audit/metric counter increments, and the answer gate falls back to coverage only. An agent never gets a 500 because the embedder hiccupped.
- `hashing-v1` stays in-process in both languages as space 0: test fixture, CI default for unit suites, and an operator choice for a zero-dependency deployment (`EMBEDDER=none`).

---

## 4. Implementation design

### 4.1 New service `embedder/`

```
embedder/
  Dockerfile            python:3.13-slim + uv; model files COPY'd from a build stage that downloads
                        MongoDB/mdbr-leaf-ir at a pinned revision and checks sha256 of
                        onnx/model_quantized.onnx(+_data), tokenizer.json, 2_Dense/*
  pyproject.toml        onnxruntime, tokenizers, numpy, (starlette + uvicorn or stdlib ThreadingHTTPServer)
  uv.lock
  embedder/server.py    POST /v1/embeddings {model, input:[str], encoding_format?:"float"} ->
                        {data:[{index, embedding}], model, usage}; GET /healthz; GET /v1/models
  embedder/models.py    registry: name -> (onnx path, tokenizer, pooling=mean, dense=(W,b) or None,
                        normalize=True, max_tokens=512); loads once at start (cold start ~0.5-1 s)
  embedder/limits.py    max 256 inputs/request, max 8k chars/input, bounded worker pool, 413/429
  tests/test_server.py  golden fixture: cosine >= 0.999 vs contracts/embedding-leaf-ir.json
```

- Model files are **baked into the image** (no runtime download, works offline, reproducible). `EMBEDDER_MODELS=leaf-ir` selects which to load; `arctic-m-v1.5` optional (+436 MB fp32 / ~110 MB int8, only in a `-quality` image tag).
- ORT session options: `intra_op_num_threads = EMBEDDER_THREADS` (default = min(4, cpus)), `inter_op = 1`, sequential execution; batches padded to the longest input in the batch.
- Prefixes are **not** applied by the sidecar; the client applies `query_prefix` / `doc_prefix` from the space row, so the same client works against TEI/Ollama/OpenAI unchanged.
- Runs as non-root uid, read-only filesystem, no outbound network needed.
- Not exposed on a public port in compose.

### 4.2 Migration `db/migrations/00200_embedding_spaces.sql` (00110-00160 left for other workstreams)

```sql
-- +goose Up
CREATE TABLE embedding_spaces (
    id                 smallint    PRIMARY KEY,
    name               text        NOT NULL UNIQUE,          -- 'hashing-v1', 'leaf-ir-768', ...
    provider           text        NOT NULL CHECK (provider IN ('hashing','local','openai','gemini')),
    model              text        NOT NULL,                 -- 'MongoDB/mdbr-leaf-ir@<rev>' / 'text-embedding-3-small'
    doc_model          text,                                 -- asymmetric: document encoder, NULL = model
    dim                integer     NOT NULL CHECK (dim = 768),
    query_prefix       text        NOT NULL DEFAULT '',
    doc_prefix         text        NOT NULL DEFAULT '',
    min_evidence_score real        NOT NULL,                 -- the answer gate, per space (4.7)
    fingerprint        halfvec(768),                         -- canary vector, set on first use (4.4)
    created_at         timestamptz NOT NULL DEFAULT now()
);
INSERT INTO embedding_spaces (id, name, provider, model, dim, query_prefix, min_evidence_score) VALUES
 (0, 'hashing-v1',          'hashing', 'hashing-v1', 768, '', 0.30),
 (1, 'leaf-ir-768',         'local',   'MongoDB/mdbr-leaf-ir', 768,
     'Represent this sentence for searching relevant passages: ', 0.55),   -- placeholder until calibrated
 (2, 'openai-768',          'openai',  'text-embedding-3-small', 768, '', 0.35),  -- placeholder
 (3, 'gemini-768',          'gemini',  'gemini-embedding-001',   768, '', 0.55);  -- placeholder

CREATE TABLE chunk_embeddings (
    chunk_id   bigint       NOT NULL REFERENCES chunks (id) ON DELETE CASCADE,
    space      smallint     NOT NULL REFERENCES embedding_spaces (id),
    tenant_id  text         NOT NULL,                       -- denormalised like chunks.tenant_id
    embedding  halfvec(768) NOT NULL,
    PRIMARY KEY (chunk_id, space)
);
-- One HNSW graph per space, so a scan never mixes models.
CREATE INDEX chunk_embeddings_s0_hnsw ON chunk_embeddings USING hnsw (embedding halfvec_cosine_ops) WHERE space = 0;
CREATE INDEX chunk_embeddings_s1_hnsw ON chunk_embeddings USING hnsw (embedding halfvec_cosine_ops) WHERE space = 1;
CREATE INDEX chunk_embeddings_s2_hnsw ON chunk_embeddings USING hnsw (embedding halfvec_cosine_ops) WHERE space = 2;
CREATE INDEX chunk_embeddings_s3_hnsw ON chunk_embeddings USING hnsw (embedding halfvec_cosine_ops) WHERE space = 3;
CREATE INDEX chunk_embeddings_tenant_space_idx ON chunk_embeddings (tenant_id, space);

-- Backfill: today's vectors become space 0.
INSERT INTO chunk_embeddings (chunk_id, space, tenant_id, embedding)
SELECT id, 0, tenant_id, embedding::halfvec(768) FROM chunks;

ALTER TABLE settings ADD COLUMN default_space smallint NOT NULL DEFAULT 0 REFERENCES embedding_spaces (id);
ALTER TABLE tenants
    ADD COLUMN embedding_space      smallint REFERENCES embedding_spaces (id),   -- NULL = settings.default_space
    ADD COLUMN embedding_space_next smallint REFERENCES embedding_spaces (id);   -- set while a re-embed runs

ALTER TABLE ingest_jobs ADD COLUMN kind text NOT NULL DEFAULT 'ingest' CHECK (kind IN ('ingest','reembed'));
ALTER TABLE ingest_jobs ADD COLUMN target_space smallint REFERENCES embedding_spaces (id);
-- the one-open-job-per-document unique index must include kind, or a re-embed blocks a re-upload.

ALTER TABLE chunks ALTER COLUMN embedding DROP NOT NULL;  -- writers stop filling it; dropped in 00210

GRANT SELECT ON embedding_spaces TO conduit_gateway, conduit_ingest;
GRANT UPDATE (fingerprint) ON embedding_spaces TO conduit_ingest;
GRANT SELECT ON chunk_embeddings TO conduit_gateway;
GRANT SELECT, INSERT, DELETE ON chunk_embeddings TO conduit_ingest;
GRANT UPDATE (embedding_space, embedding_space_next) ON tenants TO conduit_gateway, conduit_ingest;
-- +goose Down: drop the new objects; chunks.embedding is still populated for space 0 until 00210.
```

`00210_drop_chunks_embedding.sql` (one release later): drop `chunks.embedding` and `chunks_embedding_idx`; `settings.embedding_model/embedding_dim` become derived (kept as a view or removed with the startup check rewritten).

Note on 384-dim fallback models: the `CHECK (dim = 768)` keeps one column shape. If the spike forces a 384-dim default, change the column to plain `halfvec` (no width) and add `(embedding::halfvec(384))` expression partial indexes for that space; pgvector supports this pattern. Decide in the spike, not later.

Partial index + MCP CI: `migrate reset` + `up` in CI exercises the Down path; the backfill is `O(chunks)` and fine at current sizes; for a big instance run it before switching the default.

### 4.3 Gateway (Go) changes

| File | Change |
| --- | --- |
| `internal/embed/embed.go` | Keep `Embedder`; add `Kind` (query/document) param or a `QueryEmbedder` wrapper that applies `query_prefix`. Keep `HashingEmbedder`. |
| `internal/embed/openai.go` (new) | OpenAI-compatible client: `POST {base}/v1/embeddings` with `model`, `input`, `dimensions` (only for providers that accept it), float decode, length + dim check, re-normalise. No redirects, SSRF guard reused from `answer/providers.go` for BYOK base URLs (but allow the configured `EMBEDDER_URL` which is private by design). |
| `internal/embed/gemini.go` (new) | `models/{m}:embedContent` with `outputDimensionality: 768`, `taskType: RETRIEVAL_QUERY`, key in `x-goog-api-key`; re-normalise. |
| `internal/embed/cache.go` (new) | Bounded LRU (`EMBED_CACHE_SIZE`, default 10000) keyed by (space, tenant for BYOK, sha256(normalised text)); singleflight to collapse concurrent identical queries. |
| `internal/embed/spaces.go` (new) | Loads `embedding_spaces`; `Resolver.For(ctx, tenant) (Space, Embedder)` from `tenants.embedding_space` (or default), BYOK keys via the existing sealed key store, 60 s cache. |
| `internal/retrieval/retrieval.go` | `vector()` takes the resolved space; SQL joins `chunk_embeddings e ON e.chunk_id = visible.id AND e.space = $space`, orders by `e.embedding <=> $vec::halfvec`, `1 - distance` as score; `SET LOCAL hnsw.ef_search = $RETRIEVAL_EF_SEARCH (100)` and `hnsw.iterative_scan = relaxed_order` inside a tx (fixes ADR-008's starvation). On embed error: log, metric, return `nil, ErrVectorUnavailable`; `Search` and `Debug` treat it as an empty vector channel and set `Degraded`. `visibleChunks` stops selecting `c.embedding`. Keep everything inside `scopedQuery` so the tenant + ACL filter stays the only path. |
| `internal/answer/answer.go` | `MinScore` comes from the space (`min_evidence_score`), not a constant; `Result` gains `degraded`. |
| `internal/config/config.go` | New env (4.6); drop the "only hashing" assumption. |
| `cmd/gateway/main.go` `checkContract` | Replace the model-name check with: every space a tenant uses is known; for the default local space, call the sidecar once at start (embed the canary, compare to `fingerprint` with cosine >= 0.999 when set; refuse to start on mismatch, warn and continue in degraded mode if the sidecar is merely unreachable, with `/healthz` reporting `embedder: down`). |
| `internal/server/routes_*` + web | Settings: `GET/PUT /v1/settings/embeddings` (space choice, BYOK key, re-embed progress). Debugger shows space name and `degraded`. |
| Tests | `embed/openai_test.go` and `gemini_test.go` against httptest; retrieval isolation tests run on space 0 (deterministic) **and** a fake 768-dim "space 9" seeded with fixed vectors, so the join + partial index path is covered without a model. |

Latency budget: sidecar call for a ~16-token query ~1-4 ms + ~0.2-0.5 ms HTTP on the compose network; cache hits ~0. Expected MCP `search_documents` p95 ~5-8 ms (from 3.2). The CI 10 ms budget is on pipeline overhead **excluding** execute, so it is unaffected; add a separate execute p95 budget (e.g. 25 ms) to the latency eval for the local space.

### 4.4 Ingest (Python) changes

| File | Change |
| --- | --- |
| `ingest/ingest/embed.py` | Keep `HashingEmbedder`. Add `OpenAICompatEmbedder(base_url, model, key, dims=None, doc_prefix)` (stdlib `urllib`, like `storage.py`, no new deps), `GeminiEmbedder` (`batchEmbedContents`, `taskType: RETRIEVAL_DOCUMENT`, <=100 per request). `get_embedder(space, key)` dispatches on `provider`. Retries: 429/5xx/timeout -> the same backoff path as storage outages (not an attempt); 401/403 -> permanent failure with reason "embedding provider rejected the key". |
| `ingest/ingest/worker.py` | Resolve the tenant's space (and `embedding_space_next` if a re-embed is in flight: write **both** spaces for new uploads so the switch never misses a document). Write to `chunk_embeddings` inside the same fenced transaction. `EMBED_BATCH` stays 256 for local; provider-specific cap for BYOK. On first successful embed of a space with NULL `fingerprint`, set it from the canary text. |
| `ingest/ingest/reembed.py` (new) | `kind='reembed'` jobs: read existing chunks of one document, embed with `target_space`, upsert into `chunk_embeddings` (no re-extract, no chunk change), fenced and leased like ingest, fair across tenants via `ingest_tenant_turns`. When the tenant's last re-embed job finishes: in one tx set `embedding_space = embedding_space_next, embedding_space_next = NULL`, then delete the old space's rows for that tenant (unless it is the instance default kept for rollback, configurable). |
| CLI | `python -m ingest.reembed --tenant acme --space leaf-ir-768` and `--all-tenants` for operators changing the instance default. |
| Tests | `test_embed.py`: hashing golden as today; OpenAI/Gemini clients against a local `http.server` fake; `test_reembed.py`: crash mid re-embed resumes, searches keep using the old space until the flip, new uploads during re-embed land in both. |

### 4.5 Contracts

- `contracts/embedding-hashing-v1.json` stays (exact equality, both languages).
- `contracts/embedding-leaf-ir.json` (new): ~8 texts (queries with prefix, passages without) and their expected vectors at 4 decimals plus pairwise cosines. Asserted by `embedder/tests` with **cosine >= 0.999** (ORT results vary in the last bits across CPUs/thread counts; exact equality would be flaky). The canary text's vector is the `fingerprint`.

### 4.6 Config (env)

| Var | Service | Default | Meaning |
| --- | --- | --- | --- |
| `EMBEDDER_URL` | gateway, ingest | `http://embedder:8090` in compose, empty natively | Local sidecar. Empty + default space 0 = hashing-only deployment. |
| `EMBEDDING_DEFAULT_SPACE` | migrate/seed | `leaf-ir-768` (compose), `hashing-v1` (unit tests) | Written to `settings.default_space` by `migrate` (a goose-independent `migrate set-default-space` subcommand so it's not hardcoded in SQL). |
| `EMBED_QUERY_TIMEOUT` | gateway | `250ms` local, `2s` BYOK | |
| `EMBED_CACHE_SIZE` | gateway | `10000` | |
| `RETRIEVAL_EF_SEARCH` | gateway | `100` | `hnsw.ef_search` per search tx |
| `EMBEDDER_MODELS` | embedder | `leaf-ir` | comma list baked into the image |
| `EMBEDDER_THREADS` | embedder | `min(4, nproc)` | ORT intra-op threads |
| `EMBEDDER_MAX_BATCH` | embedder | `256` | |
| `ALLOW_BYOK_EMBEDDINGS` | gateway | `true` | operator kill switch for per-tenant BYOK spaces |
| `EMBEDDING_MODEL`, `EMBEDDING_DIM` | gateway | removed after 00210 | kept as deprecated aliases for one release |

### 4.7 Compose

```yaml
  embedder:
    profiles: [full, embed]
    build: { context: ./embedder }
    image: conduit-embedder
    environment: { EMBEDDER_MODELS: leaf-ir, EMBEDDER_THREADS: "2" }
    expose: ["8090"]
    read_only: true
    healthcheck: { test: ["CMD", "python", "-c", "import urllib.request;urllib.request.urlopen('http://localhost:8090/healthz')"], interval: 5s, retries: 20 }
    deploy: { resources: { limits: { memory: 512m } } }
```

`gateway` and `ingest` get `EMBEDDER_URL: http://embedder:8090` and `depends_on: embedder: condition: service_healthy` (gateway: `service_started` is enough because it degrades). A dev running the gateway natively uses `docker compose --profile embed up embedder` and `EMBEDDER_URL=http://localhost:8090` (publish the port only in that profile). Apple Silicon: arm64 wheels exist for onnxruntime/tokenizers/numpy, so the image builds natively, no emulation.

### 4.8 CI

- **Unit jobs (gateway, ingest)**: stay on space 0 (`hashing-v1`), no model, deterministic, no download. New code paths are covered with fixed vectors and httptest fakes.
- **New `embedder` job**: build the image (model download in a build stage), cache with `actions/cache` keyed on `embedder/MODEL_REVISION` + sha256 list (or docker buildx `cache-to: type=gha`), run `embedder/tests` (golden cosine >= 0.999).
- **Evals job**: start the embedder container as a service (from the image built earlier in the workflow, or `docker run` of the cached build), run `retrieval/run.py --space hashing-v1` **and** `--space leaf-ir-768`, write both rows to `results.md`, and gate on the semantic row (fail if leaf-ir vector recall@5 < agreed floor, e.g. 0.85, or false refusals > 4/22 once calibrated). Security and isolation suites run on both spaces (the canary sweep must stay 0/271 in each).
- **Images job**: build `conduit-embedder` alongside the other three; smoke `POST /v1/embeddings`.
- HF download in CI: anonymous, pinned revision; mirror the 4 files into a GitHub release asset as a fallback if HF rate-limits.

### 4.9 Benchmarks to actually measure (before claiming any number in STATUS.md)

`embedder/bench.py`: p50/p95 single-query latency and batch-256 throughput for leaf-ir int8 vs fp32 (and arctic-m-v1.5 int8) on (a) the Mac, (b) a 2 vCPU / 2 GB VM, threads 1/2/4. Record RSS and cold start. Choose int8 vs fp32 for the default from these plus the eval (int8 quality drop should be ~0-1 point; verify on our eval).

### 4.10 Gate recalibration

1. Grow the eval first: 3 unanswerable questions is too few to set a threshold. Add ~15 unanswerable, including near-misses (topic in the corpus, specific fact not: "What is the refund window for enterprise plans in Germany?"), and ~10 more paraphrased answerables. Keep the ACL set.
2. `evals/retrieval/calibrate.py --space leaf-ir-768`: for every question record max vector score over the top-4 and max coverage; sweep `min_evidence_score` 0.30-0.80 in 0.01 steps; choose the **lowest threshold that refuses all unanswerables** with a margin of 0.02, report the false-refusal count at it; write it to the space row via a migration-free `UPDATE` in the seed (or a tiny `00201` data migration once settled).
3. Consider making the gate `score >= t OR coverage >= c` per space with `c` re-tuned too; with a semantic score, coverage may be removable (it is what lets a lexical near-miss through).
4. Cosine scales differ a lot across models (leaf-ir/arctic relevant pairs often 0.4-0.7; OpenAI 3-small relevant pairs ~0.3-0.6; hashing ~0.1-0.5), hence a per-space threshold, never a global constant.

### 4.11 Expected gains (to verify, not claims)

- Vector recall@5: 0.773 -> ~0.90-0.95 (the 9 paraphrased questions are exactly what a semantic model fixes).
- Hybrid MRR: 0.777 -> >= keyword's 0.833 (today the lexical vector channel only adds noise to RRF; a semantic one adds independent signal).
- False refusals: 9/22 -> target <= 2/22 at 0 unanswerable accepted on the expanded set.
- Latency: MCP `search_documents` p95 ~5-8 ms locally (from 3.2 ms); pipeline overhead unchanged.
- Storage: halfvec halves vector bytes per chunk per space.

### 4.12 Rollout order (suggested PR slices)

1. Spike (1 day): export/load leaf-ir int8 in ORT + Dense projection in numpy; compare to sentence-transformers output (cosine >= 0.999); bench on Mac + VM. Go/no-go vs arctic-s/bge-small fallback.
2. `embedder/` service + compose + CI job + golden contract.
3. Migration 00200 + gateway retrieval on `chunk_embeddings` (space 0 only, behaviour identical, all suites green) + iterative scan.
4. Local space 1 end to end (Go `HTTPEmbedder`, cache, degrade path; Python OpenAI-compat client), eval rerun on both spaces, gate calibration, STATUS/ADR updates (new ADR-009 "Local semantic embeddings by default, BYOK per tenant"; ADR-003 superseded in part).
5. Re-embed jobs + Settings API/UI + BYOK OpenAI-compatible and Gemini spaces.
6. 00210 drop `chunks.embedding`.

---

## 5. Risks

| Risk | Mitigation |
| --- | --- |
| leaf-ir's ONNX export may not include the `2_Dense` 384->768 projection (Transformers.js exports usually stop at the transformer). | Apply mean pooling + Dense (`2_Dense` weights, bias, identity activation) + L2 norm in numpy; verified against sentence-transformers in the spike. Fallback: arctic-embed-s / bge-small (fastembed built-ins). |
| Published BEIR numbers don't transfer to short internal policy/runbook docs. | Decide on our own eval (expanded), with hashing, leaf-ir, arctic-m-v1.5 and (one-off, with a personal key) OpenAI 3-small side by side. |
| New network hop / new service to run; embedder down = no vectors. | Degrade to keyword-only, never fail; healthz shows it; compose healthcheck; tiny image; the gateway's own correctness never depends on it. |
| Non-determinism of ORT floats across CPUs breaks exact tests. | Exact tests only on hashing-v1; semantic tests use cosine tolerance; ranking evals use thresholds not exact lists. Fix ORT thread count in CI. |
| Model silently changed behind a URL (operator swaps TEI model, provider updates a model). | `fingerprint` canary check at gateway start and periodically; mismatch -> refuse (local) or mark the space stale and require re-embed (BYOK). |
| Re-embed load competes with the gateway on one Postgres (ADR-008). | Re-embed jobs run through the fair queue, small batches, `chunk_embeddings` upserts; HNSW insert cost is per row; for an instance-wide switch, schedule off-hours. |
| Partial HNSW index + tenant filter still post-filters within a space. | `hnsw.iterative_scan = relaxed_order` + `ef_search` 100; at a few million rows, partition `chunk_embeddings` by tenant hash. |
| BYOK quality/cost/limits are the tenant's (Gemini free tier ~1k requests/day can't ingest a big corpus). | Show provider, dimension and estimated token count before a switch; batch requests; backoff on 429 without burning attempts. |
| BYOK sends document text to a third party. | Explicit per-tenant opt-in with a warning; default is local; operator kill switch `ALLOW_BYOK_EMBEDDINGS`. |
| Gemma/other custom licenses creep in via "operator options". | Only Apache-2.0/MIT models are baked into our image; anything else is the operator's choice through an OpenAI-compatible endpoint. |
| English-only default (leaf-ir, and FTS config `english`). | Document it; multilingual-e5-small or nomic-v2-moe as a future space together with a per-tenant text-search config. |
| `CHECK (dim = 768)` blocks 1024-dim BYOK models (Voyage, Cohere, Mistral). | v2: untyped `halfvec` column with per-space expression partial indexes; not needed for v1. |
