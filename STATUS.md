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
| C1 | Upload and extract | N | PyMuPDF for PDFs, markdown and text directly. A corrupt, encrypted or image-only file fails the job with a reason instead of ingesting as empty. **Gap:** no upload endpoint yet; documents are queued by `ingest.seed`, not by the gateway |
| C2 | Chunk and embed | N | Fixed-size windows (900 chars, 150 overlap) that prefer a sentence or line break; `hashing-v1` embeddings, written with the document's ACL in one transaction. Re-ingesting replaces chunks rather than appending. **Gap:** structure-aware chunking is the Phase 3 work |
| C3 | Quality report | N | Per document: pages, empty pages, short chunks, near-duplicates, warnings. Stored as JSONB and shown in `/app`. Near-duplicate detection is exact-after-normalisation, not fuzzy |
| C4 | Cited answers | — | Not started. Needs a model; `/v1/search` returns ranked chunks with citation ids today |
| C5 | Retrieval debugger | S | The landing page draws the four-channel layout; nothing is wired to a query yet |
| C6 | Tool registry | — | Not started |
| C7 | MCP server | S | **Spike passed** (2026-12-12): official Go SDK v1.9.1 over Streamable HTTP, a real client connecting, `tools/list` filtered per agent via a per-request server, `_meta` propagation and JSON Schema arg rejection all verified. ADR-002's fallback is not needed. The endpoint itself is Phase 4 |
| C8 | Grants | — | Not started |
| C9 | Approvals | — | Not started |
| C10 | Audit log | — | Not started |
| C11 | Evals | N | Retrieval: 5 questions, black-box over HTTP against the real gateway binary. Isolation and injection suites are Phase 5; the corpus they need (globex canary, three planted-injection documents) is already seeded |

## Platform

| Area | Level | Where it stands |
| --- | --- | --- |
| Human auth (Google, GitHub, email + password, demo) | R | Better Auth, enumeration-safe, rate-limited, verified-email linking (ADR-001). Synced from `../kit` with `--web-only` |
| Machine auth (agents) | — | Not started. Client-credentials issuance is Phase 4 |
| Gateway `/me` and token verification | R | Go, JWKS-cached, asymmetric algorithms only. 12 tests including key confusion (HS256 signed with the public key), `alg=none`, swapped payloads, and an agent-audience token refused on a human endpoint |
| Admin UI | S | shadcn kit and sidebar shell copied from Tracebase and restyled light. Overview and Documents show real data from the gateway; Retrieval, Ask, Agents, Grants, Approvals, Audit and Settings are routed with honest "Not built yet" states |
| Retrieval | N | Vector only, through one tenant + ACL repository function. A caller with no tenant is refused before any query runs. Hybrid (FTS + RRF) is Phase 3 |
| Schema | R | `db/migrations`, applied with goose as a library (`go run ./cmd/migrate up`). Single owner for both languages |
| Cross-language contract | R | Embedding model, dimension and text-search config in the `settings` row; the gateway refuses to start on a mismatch, including between the migration and the `chunks.embedding` column width. The two embedder implementations are pinned by a golden fixture both test suites read |
| Ingest queue | R | `FOR UPDATE SKIP LOCKED` with a 60-second lease, renewed by a heartbeat thread while a job runs, and a fresh lease token per claim that every write checks in its own transaction (fencing), so a worker that lost its lease gets `LeaseLost` instead of committing. A job whose workers keep dying is given up after 3 attempts. Tested against real Postgres: crashes right after the claim, mid-chunking and after the chunk writes but before mark-done each resume with exactly one set of chunks; a real `kill -9` of a worker subprocess holding an uncommitted write, then a second worker process after the lease runs out, produces exactly one set (`ingest/tests/test_durability.py`) |
| CI | N | GitHub Actions: gateway, ingest, evals, web (lint, `next typegen` + `tsc`, tests, build) and an images job that builds all three images and runs the packaged migrate binary and worker. Gateway, ingest and evals observed green on GitHub; the web pnpm setup fix and the images job are new on `phase-1` |
| Deploy | S | Dockerfiles for gateway (distroless, `gateway` + `migrate`, migrations bundled), ingest (uv, `--drain`) and web (Next standalone, :3001); all three build locally, and the packaged `migrate` and worker were run against the dev database. `docker compose --profile full` defines the whole stack but has not been brought up end to end yet. `deploy/gcp/*.sh` and `docs/DEPLOYMENT.md` are adapted from Tracebase but **never run**: production hosting is deferred |

## Measured numbers

Only what has actually been run. Method next to every number.

| Metric | Value | Method |
| --- | --- | --- |
| recall@5, vector channel | see `evals/retrieval/run.py` | 5 questions, acme corpus (6 documents, 10 chunks), `hashing-v1` embeddings. A smoke test, not a benchmark |

Nothing else is measured yet, so nothing else is published. `web/lib/metrics.ts`
stays `null` until these come from a run.

## Known gaps, worst first

1. **No audit log, grants or approvals.** The pipeline stages that make Conduit
   a *governed* gateway (3 to 8) do not exist; only 1 and 2 (authenticate,
   tenant scope) are implemented, as the admin API's auth path.
2. **`hashing-v1` is lexical, not semantic** (ADR-003). Recall numbers are a
   floor and must be labelled as such until a real embedding model is wired in.
3. **Documents are seeded, not uploaded.** The gateway owns the enqueue path in
   the design; today a Python CLI writes both rows.
4. **Production hosting is deferred.** The deploy scripts exist but have never run.
