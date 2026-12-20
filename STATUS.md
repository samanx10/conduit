# Status

What is real today, capability by capability. The README describes the product
as designed; this file says how much of it exists. Resume lines and landing-page
claims only use rows at **R** or above, and only numbers this repo has measured.

**Levels:**
**S** stub: works end to end but is deliberately simplified and labelled in the code.
**N** naive: a real implementation with known gaps.
**R** real: production-shaped, tested on its failure paths.
**H** hardened: measured, load- and failure-tested.

_Updated 2026-12-21 (ship plan Phase 1: copy-over from Tracebase)._

## Capabilities (C1–C11)

| # | Capability | Level | Where it stands |
| --- | --- | --- | --- |
| C1 | Upload and extract | N | _2026-12-21, Phase 2._ `POST /v1/documents` (human auth, tenant from the token): multipart, 20 MB limit, `.pdf`/`.md`/`.txt` only, checked by content (PDF magic, UTF-8 without NUL), the client's Content-Type ignored. Bytes go through a `Storage` interface (local `UPLOAD_DIR` today), then the document and its ingest job are written in one transaction; the worker polls, and a `Trigger` hook is where a Cloud Run job execution goes. The Documents page uploads and shows queued/running/done/failed with the worker's reason. Extraction: PyMuPDF for PDFs, markdown and text directly; corrupt, encrypted or image-only files fail the job with a reason. **Gap:** no GCS storage (the worker opens a local path), no per-upload ACL field |
| C2 | Chunk and embed | N | _2026-12-21, Phase 2._ Structure-aware: markdown headings, paragraphs, lists and fenced code are blocks; chunks never cross a heading and carry a section path (`Billing policy > Refunds`) that hits and citations return. Long sections split at block boundaries, a single oversized block falls back to 900-char windows with 150 overlap, continuation chunks repeat their heading, and a too-short section merges forward. `hashing-v1` embeddings, written with the document's ACL in one transaction; re-ingest replaces chunks. 16 chunking tests. **Gap:** PDFs have no heading detection (paragraph blocks only) |
| C3 | Quality report | N | Per document: pages, empty pages, short chunks, near-duplicates, warnings. Stored as JSONB and shown in `/app`. Near-duplicate detection is exact-after-normalisation, not fuzzy |
| C4 | Cited answers | N | _2026-12-21, Phase 2._ `POST /v1/answer`: one hybrid retrieval and at most one model call, no loop. `AnswerModel` interface; default is an offline extractive fake (labelled in the UI), BYOK is Anthropic Messages or an OpenAI-compatible endpoint over plain net/http, tested only against httptest servers. Provider keys are AES-256-GCM sealed under `CONDUIT_SECRETS_KEY` with the tenant id as AAD, never returned (last 4 only), set and cleared with `PUT`/`DELETE /v1/settings/model-key`. The service refuses before any model call when no chunk has vector score >= 0.30 or covers half the question's terms. Measured: 3/3 unanswerable refused, but 9/22 answerable questions also refused (see Measured numbers). **Gap:** the refusal gate is tuned to hashing-v1; any workspace member can set the key (no admin role yet); no real provider call has been made from this repo |
| C5 | Retrieval debugger | R | _2026-12-21, Phase 2._ `POST /v1/search/debug` returns vector, keyword, fused and reranked lists with ranks and scores, all through the tenant + ACL function. The Retrieval page shows the four columns, and selecting a chunk highlights it everywhere with its rank in each list. Reranker off by default (`RERANKER=overlap` for an offline one). Covered by Go isolation tests and the eval canary suite |
| C6 | Tool registry | — | Not started |
| C7 | MCP server | S | **Spike passed** (2026-12-12): official Go SDK v1.9.1 over Streamable HTTP, a real client connecting, `tools/list` filtered per agent via a per-request server, `_meta` propagation and JSON Schema arg rejection all verified. ADR-002's fallback is not needed. The endpoint itself is Phase 4 |
| C8 | Grants | — | Not started |
| C9 | Approvals | — | Not started |
| C10 | Audit log | — | Not started |
| C11 | Evals | N | _2026-12-21, Phase 2 (retrieval part)._ 30 questions over 12 acme documents: 22 answerable (9 paraphrased), 5 ACL, 3 unanswerable, black-box over HTTP against the real gateway binary. Vector vs keyword vs hybrid recall@5 and MRR, ACL leak checks across every mode, the debugger and answer citations, unanswerable refusals; table in `evals/retrieval/results.md`. Canary suite extended to every mode, the debugger and answers (`tests/test_retrieval_isolation.py`). Injection suites are Phase 4 |

## Platform

| Area | Level | Where it stands |
| --- | --- | --- |
| Human auth (Google, GitHub, email + password, demo) | R | Better Auth, enumeration-safe, rate-limited, verified-email linking (ADR-001). Synced from `../kit` with `--web-only` |
| Machine auth (agents) | — | Not started. Client-credentials issuance is Phase 4 |
| Gateway `/me` and token verification | R | Go, JWKS-cached, asymmetric algorithms only. 12 tests including key confusion (HS256 signed with the public key), `alg=none`, swapped payloads, and an agent-audience token refused on a human endpoint |
| Admin UI | S | shadcn kit and sidebar shell copied from Tracebase and restyled light. Overview and Documents show real data from the gateway; Retrieval, Ask, Agents, Grants, Approvals, Audit and Settings are routed with honest "Not built yet" states |
| Retrieval | R | _2026-12-21, Phase 2._ Hybrid by default: pgvector cosine + Postgres FTS (`websearch_to_tsquery` with the settings text-search config, OR-ed terms) fused with RRF k=60 (ADR-005), plus vector-only and keyword-only modes. Every chunk read goes through one function, `scopedQuery`, which applies tenant, group ACL and document status; the documents list applies the same ACL. Go tests against real Postgres check that a globex chunk and an hr-restricted chunk never reach the wrong caller in any mode or debugger column. Groups come from an optional `groups` token claim |
| Schema | R | `db/migrations`, applied with goose as a library (`go run ./cmd/migrate up`). Single owner for both languages |
| Cross-language contract | R | Embedding model, dimension and text-search config in the `settings` row; the gateway refuses to start on a mismatch, including between the migration and the `chunks.embedding` column width. The two embedder implementations are pinned by a golden fixture both test suites read |
| Ingest queue | R | `FOR UPDATE SKIP LOCKED` with a 60-second lease, renewed by a heartbeat thread while a job runs, and a fresh lease token per claim that every write checks in its own transaction (fencing), so a worker that lost its lease gets `LeaseLost` instead of committing. A job whose workers keep dying is given up after 3 attempts. Tested against real Postgres: crashes right after the claim, mid-chunking and after the chunk writes but before mark-done each resume with exactly one set of chunks; a real `kill -9` of a worker subprocess holding an uncommitted write, then a second worker process after the lease runs out, produces exactly one set (`ingest/tests/test_durability.py`) |
| CI | N | GitHub Actions: gateway, ingest, evals, web (lint, `next typegen` + `tsc`, tests, build) and an images job that builds all three images and runs the packaged migrate binary and worker. Gateway, ingest and evals observed green on GitHub; the web pnpm setup fix and the images job are new on `phase-1` |
| Deploy | S | Dockerfiles for gateway (distroless, `gateway` + `migrate`, migrations bundled), ingest (uv, `--drain`) and web (Next standalone, :3001); all three build locally, and the packaged `migrate` and worker were run against the dev database. `docker compose --profile full` defines the whole stack but has not been brought up end to end yet. `deploy/gcp/*.sh` and `docs/DEPLOYMENT.md` are adapted from Tracebase but **never run**: production hosting is deferred |

## Measured numbers

Only what has actually been run. Method next to every number.

_2026-12-21, Phase 2._ `cd evals && uv run python retrieval/run.py` against the real gateway binary. Corpus: acme, 12 documents. **Embeddings: `hashing-v1` (lexical, ADR-003): these are a floor, not a semantic benchmark.** 22 answerable questions, 9 of them paraphrased.

| Channel | recall@5 | MRR |
| --- | --- | --- |
| Vector (baseline) | 0.773 | 0.686 |
| Keyword (FTS) | 0.955 | 0.833 |
| Hybrid (RRF, k=60) | 0.955 | 0.777 |

| Check | Result | Method |
| --- | --- | --- |
| ACL | 5/5 pass | A group-restricted document never reaches a caller outside the group (vector, keyword, hybrid, debugger, answer citations) and is found by a member (hybrid, top 5) |
| Unanswerable refused | 3/3 | `/v1/answer` refuses (offline fake model, evidence gate) |
| False refusals | 9/22 | Answerable questions the evidence gate refused: the cost of 3/3 above with a lexical embedder |

With a lexical embedder, hybrid equals keyword on recall and trails it on MRR (ADR-005 records why hybrid stays the default). `web/lib/metrics.ts` carries the recall and MRR rows from this run.

## Known gaps, worst first

1. **No audit log, grants or approvals.** The pipeline stages that make Conduit
   a *governed* gateway (3 to 8) do not exist; only 1 and 2 (authenticate,
   tenant scope) are implemented, as the admin API's auth path.
2. **`hashing-v1` is lexical, not semantic** (ADR-003). Recall numbers are a
   floor and must be labelled as such until a real embedding model is wired in.
3. **Documents are seeded, not uploaded.** The gateway owns the enqueue path in
   the design; today a Python CLI writes both rows.
4. **Production hosting is deferred.** The deploy scripts exist but have never run.
