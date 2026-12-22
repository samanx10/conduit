# Status

What is real today, capability by capability. The README describes the product
as designed; this file says how much of it exists. Resume lines and landing-page
claims only use rows at **R** or above, and only numbers this repo has measured.

**Levels:**
**S** stub: works end to end but is deliberately simplified and labelled in the code.
**N** naive: a real implementation with known gaps.
**R** real: production-shaped, tested on its failure paths.
**H** hardened: measured, load- and failure-tested.

_Updated 2026-12-22 (vendor-neutral: S3-compatible storage, polling trigger, Gemini BYOK; compose `full` stack run end to end; accessibility scan; uncommitted on branch `neutral`)._

## Capabilities (C1–C11)

| # | Capability | Level | Where it stands |
| --- | --- | --- | --- |
| C1 | Upload and extract | N | _2026-12-21, Phase 2._ `POST /v1/documents` (human auth, tenant from the token): multipart, 20 MB limit, `.pdf`/`.md`/`.txt` only, checked by content (PDF magic, UTF-8 without NUL), the client's Content-Type ignored. Bytes go through a `Storage` interface chosen by `STORAGE`: local `UPLOAD_DIR` (default) or any S3-compatible bucket (`s3`: AWS S3, R2, MinIO, GCS interop; our own SigV4 client in Go and Python, pinned by AWS's published example and tested against a real SeaweedFS server, ADR-007), then the document and its ingest job are written in one transaction. The worker polls (`INGEST_TRIGGER=poll`, the default on every host) and reads a local path or `s3://bucket/key`; a missing object fails the document, an unreachable store is retried. _2026-12-22._ The Documents page uploads and shows queued/running/done/failed with the worker's reason. Extraction: PyMuPDF for PDFs, markdown and text directly; corrupt, encrypted or image-only files fail the job with a reason. **Gap:** no per-upload ACL field; S3 reads static access keys only (no instance roles or workload identity); the Cloud Run job trigger is reserved, not built |
| C2 | Chunk and embed | N | _2026-12-21, Phase 2._ Structure-aware: markdown headings, paragraphs, lists and fenced code are blocks; chunks never cross a heading and carry a section path (`Billing policy > Refunds`) that hits and citations return. Long sections split at block boundaries, a single oversized block falls back to 900-char windows with 150 overlap, continuation chunks repeat their heading, and a too-short section merges forward. `hashing-v1` embeddings, written with the document's ACL in one transaction; re-ingest replaces chunks. 16 chunking tests. **Gap:** PDFs have no heading detection (paragraph blocks only) |
| C3 | Quality report | N | Per document: pages, empty pages, short chunks, near-duplicates, warnings. Stored as JSONB and shown in `/app`. Near-duplicate detection is exact-after-normalisation, not fuzzy |
| C4 | Cited answers | N | _2026-12-21, Phase 2._ `POST /v1/answer`: one hybrid retrieval and at most one model call, no loop. `AnswerModel` interface; default is an offline extractive fake (labelled in the UI), BYOK is Anthropic Messages, an OpenAI-compatible endpoint, or Gemini `generateContent` with an AI Studio key (_2026-12-22_, migration 00040, key in the `x-goog-api-key` header), over plain net/http, tested only against httptest servers. Provider keys are AES-256-GCM sealed under `CONDUIT_SECRETS_KEY` with the tenant id as AAD, never returned (last 4 only), set and cleared with `PUT`/`DELETE /v1/settings/model-key`. The service refuses before any model call when no chunk has vector score >= 0.30 or covers half the question's terms. Measured: 3/3 unanswerable refused, but 9/22 answerable questions also refused (see Measured numbers). **Gap:** the refusal gate is tuned to hashing-v1; any workspace member can set the key (no admin role yet); no real provider call has been made from this repo |
| C5 | Retrieval debugger | R | _2026-12-21, Phase 2._ `POST /v1/search/debug` returns vector, keyword, fused and reranked lists with ranks and scores, all through the tenant + ACL function. The Retrieval page shows the four columns, and selecting a chunk highlights it everywhere with its rank in each list. Reranker off by default (`RERANKER=overlap` for an offline one). Covered by Go isolation tests and the eval canary suite |
| C6 | Tool registry | R | `tools` table (name, description, JSON Schema, risk, enabled), read once at startup; every schema compiled once with santhosh-tekuri/jsonschema v6 and every call validated against it (stage 4, `additionalProperties: false`, so args can't carry a tenant). Three tools: `search_documents`, `get_passage`, `lookup_user` (SQL template under the read-only `conduit_directory_reader` role via `SET LOCAL ROLE`). A registry row without code is never offered. _2026-12-21, Phase 3_ |
| C7 | MCP server | R | `/mcp`, Streamable HTTP, official Go SDK v1.9.1, stateless, a server per request holding only the agent's granted tools. Every `tools/call` (granted or not) goes through the 8-stage pipeline (`internal/pipeline`, one file per stage); refusals come back as MCP tool errors carrying `DENIED` / `INVALID_ARGS` / `RATE_LIMITED`, with the audit id in `_meta`. `_meta.trace_id` (or a W3C `traceparent`) lands on the audit row. Risk gate allows everything until Phase 4. Tested with the Go SDK client and the Python `mcp` client against the real binary. _2026-12-21, Phase 3._ _Phase 4:_ stage 6 holds high-risk calls (`PENDING_APPROVAL` with a `call_id`, see C9), and every agent's `tools/list` also has the system tool `get_call_status` (not grant-gated, reads only the caller's own held calls). Schema-validation messages no longer quote the offending value (a `pattern` failure echoed the caller's input) |
| C8 | Grants | R | `grants` (agent, tool, tenant; unique). `tools/list` is the grant table; an ungranted or unknown tool is `DENIED` at stage 3 and audited. Admin API `GET/POST/DELETE /v1/grants`, tenant from the human token only (cross-tenant grant/revoke is a 404, tested). Grants page: agent x tool matrix with risk shown. _2026-12-21, Phase 3_ |
| C9 | Approvals | R | _2026-12-21, Phase 4._ `reset_password` (risk high, `email` + `reason`, against the `mock_accounts` service, tenant-scoped) never runs from the pipeline: stage 6 stores the exact arguments in `tool_calls` and returns `PENDING_APPROVAL` with a `call_id` (body and `_meta`). An identical re-send while pending gets the same `call_id` (partial unique index on tenant, agent, tool, sha256 of canonical args). People decide on `GET /v1/approvals`, `GET/POST /v1/approvals/{id}[/approve|/reject]` (human token only, tenant from it): a conditional `UPDATE … WHERE status='pending' AND expires_at > now()` committed with its audit row, so one of N concurrent decisions wins (tested: 20 approvals, and 10 approve vs 10 reject, give one winner and reset_count +1). The winner runs the stored arguments once and records result or error once with an execution audit row; the body can't change what runs. A trigger enforces `pending → approved/rejected/expired` and write-once fields, and refuses DELETE. Lazy expiry (`APPROVAL_TTL`, 24 h). Approving a call whose agent lost the grant is refused. Agents poll with `get_call_status` (ADR-006). Approvals page: pending inbox (exact args, agent, trace, requested, expiry, approve, or reject with confirm and reason) and decided history (outcome, decided by, result or error); Overview shows the pending count. **Gap:** at most once, not exactly once, across a crash between approve and execute; any workspace member can approve (no roles); `decided_by` is the user id, not a name |
| C10 | Audit log | R | `audit_events`: one row per call and decision (also denials and errors), deciding stage, reason, redacted and size-capped args, trace_id, per-stage latency (µs) and total. Append-only: a trigger refuses UPDATE, DELETE and TRUNCATE for every role (tested). "No audit row, no result": if the insert fails the call returns an error. `GET /v1/audit` filters by agent, tool, decision, trace_id and time, keyset-paginated. Audit page with per-stage timings. 401s at the edge are not audited (no tenant to file them under). _2026-12-21, Phase 3._ _Phase 4:_ rows gain `call_id` and `actor`; a held call leaves a `PENDING_APPROVAL` row per request, one `APPROVED`/`REJECTED` row (stage `approval`, actor = the person) and one execution row (stage `execute`), filterable by `call_id`. Lazy expiry writes no audit row |
| C11 | Evals | N | _2026-12-21, Phase 2 (retrieval part)._ 30 questions over 12 acme documents: 22 answerable (9 paraphrased), 5 ACL, 3 unanswerable, black-box over HTTP against the real gateway binary. Vector vs keyword vs hybrid recall@5 and MRR, ACL leak checks across every mode, the debugger and answer citations, unanswerable refusals; table in `evals/retrieval/results.md`. Canary suite extended to every mode, the debugger and answers (`tests/test_retrieval_isolation.py`). Governance suite over MCP (`tests/test_governance.py`, Python `mcp` client): grants, refusal codes with audit rows, append-only audit, cross-tenant tools, token separation, revocation (Phase 3). _Phase 4:_ security suites (`evals/security/`, `tests/test_security.py`, runner `security/run.py` writes `security/results.md`): 10 injection scenarios on the three planted documents with a worst-case scripted agent, an approve-exactly-once check, and a globex canary sweep of 72 payloads / 271 probes over every tool and retrieval route (see Measured numbers) |

## Platform

| Area | Level | Where it stands |
| --- | --- | --- |
| Human auth (Google, GitHub, email + password, demo) | R | Better Auth, enumeration-safe, rate-limited, verified-email linking (ADR-001). Copied into this repo; `../kit` is no longer synced |
| Machine auth (agents) | R | `POST /oauth/token` (client credentials; form, JSON or Basic) issues 10-minute Ed25519 JWTs (`aud=conduit`, `sub=agent:<id>`, `tenant`), key from `CONDUIT_AGENT_SIGNING_KEY` (ephemeral only with `CONDUIT_DEV_EPHEMERAL_AGENT_KEY=1`, logged), JWKS at `/.well-known/jwks.json`. argon2id secret hashes, shown once. Revocation checked on every MCP request. Never mixed (ADR-004): human tokens get 401 on `/mcp`, agent tokens 401 on every `/v1` route; expired, tampered, `alg=none`, HS256-with-public-key, wrong-aud and other-tenant agent tokens refused. Tested in Go and black-box. _2026-12-21, Phase 3_ |
| Gateway `/me` and token verification | R | Go, JWKS-cached, asymmetric algorithms only. 12 tests including key confusion (HS256 signed with the public key), `alg=none`, swapped payloads, and an agent-audience token refused on a human endpoint |
| Admin UI | N | shadcn kit and sidebar shell copied from Tracebase, restyled light. Overview, Documents (upload + job status), Retrieval (four-channel debugger), Ask (cited answers), Settings (BYOK key), Agents, Grants, Approvals and Audit work against the gateway. Checked in a browser locally (Approvals at 1440 and 375: inbox, approve, reject with reason, history, empty, gateway-down, signed-out redirect). _2026-12-22:_ axe-core scan (WCAG 2.2 AA + best practice) of landing, /login, onboarding and every /app page with data: serious/critical violations fixed (unlabelled file input, nested `main`, grant toggles and the auth logo whose names did not contain their visible text, links told apart by colour only, invalid `dl` on the landing page, contrast on the dark Connect panel and the debugger's selected row). Left: moderate heading-order (Retrieval, Approvals) and no `h1` on Overview; the footer's decorative wordmark (`aria-hidden`) still trips axe's contrast rule. Timestamps are converted to UTC before they are labelled UTC. _2026-12-21, Phases 2-4_ |
| Retrieval | R | _2026-12-21, Phase 2._ Hybrid by default: pgvector cosine + Postgres FTS (`websearch_to_tsquery` with the settings text-search config, OR-ed terms) fused with RRF k=60 (ADR-005), plus vector-only and keyword-only modes. Every chunk read goes through one function, `scopedQuery`, which applies tenant, group ACL and document status; the documents list applies the same ACL. Go tests against real Postgres check that a globex chunk and an hr-restricted chunk never reach the wrong caller in any mode or debugger column. Groups come from an optional `groups` token claim |
| Schema | R | `db/migrations`, applied with goose as a library (`go run ./cmd/migrate up`). Single owner for both languages |
| Cross-language contract | R | Embedding model, dimension and text-search config in the `settings` row; the gateway refuses to start on a mismatch, including between the migration and the `chunks.embedding` column width. The two embedder implementations are pinned by a golden fixture both test suites read |
| Ingest queue | R | `FOR UPDATE SKIP LOCKED` with a 60-second lease, renewed by a heartbeat thread while a job runs, and a fresh lease token per claim that every write checks in its own transaction (fencing), so a worker that lost its lease gets `LeaseLost` instead of committing. A job whose workers keep dying is given up after 3 attempts. Tested against real Postgres: crashes right after the claim, mid-chunking and after the chunk writes but before mark-done each resume with exactly one set of chunks; a real `kill -9` of a worker subprocess holding an uncommitted write, then a second worker process after the lease runs out, produces exactly one set (`ingest/tests/test_durability.py`) |
| CI | N | GitHub Actions: gateway (with Redis, migrations before tests), ingest, evals (isolation, governance, retrieval eval, MCP latency), web (lint, `next typegen` + `tsc`, tests, build) and an images job that builds all three images and runs the packaged migrate binary and worker. Green on `main` through Phase 1. The evals job also runs `security/run.py` (Phase 4, about 5 s locally) |
| Deploy | N | Dockerfiles for gateway (distroless, `gateway` + `migrate`, migrations bundled), ingest (uv, `--drain`) and web (Next standalone, :3001); all three build locally, and the packaged `migrate` and worker were run against the dev database. `docker compose --profile full` defines the whole stack, now with a shared `uploads` volume (gateway writes as uid 65532, the worker reads through group 65532; the ownership scheme was checked with the images) and an optional `s3` profile (SeaweedFS pinned by digest, plus bucket init). _2026-12-22:_ the whole `full` profile was brought up end to end, with local uploads and with `s3`: migrate, `/healthz`, sign-up via the logged link, onboarding, UI upload ingested through the shared volume and through the bucket (Go writes, Python reads), a cited answer from the fake model, an agent + grants calling `/mcp` `search_documents`, a held `reset_password` approved in the Approvals page and read back with `get_call_status`. Fixed on the way: the gateway had no `REDIS_URL` in compose, no way to pass the agent signing or secrets key, and could start before the web JWKS answered (now a web healthcheck); the web image refused email sign-up without Resend (compose sets `EMAIL_LOG_ONLY=1`). `docs/DEPLOYMENT.md` leads with "any container host + Postgres 17 with pgvector + Redis"; `deploy/gcp/*.sh` is one optional target, adapted from Tracebase and **never run** (`STORAGE=s3` is wired as an option: bucket settings as config, the key pair as secrets; the agent signing and secrets keys are not passed yet) |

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

| Metric | Value | Method |
| --- | --- | --- |
| MCP `search_documents`, end to end (client) | p50 2.47 ms, p95 2.80 ms | `evals/governance/latency.py`: 100 sequential calls through `/mcp` with the Python `mcp` client after 10 warm-up, one agent, local Mac, single gateway process, Postgres + Redis in Docker, `hashing-v1`, acme corpus, hybrid search. 2026-12-21, after merging Phases 2 and 3 |
| Pipeline overhead excl. execute | p50 0.69 ms, p95 0.80 ms | Same run, from the audit rows' per-stage timings: stages 1-6 (token verify + revocation lookup, tenant, grant, validate, Redis GCRA, risk). Excludes the audit insert, which can't time itself. Execute alone (hybrid search): p50 0.64 ms, p95 0.78 ms |

_2026-12-21, Phase 4._ `cd evals && uv run python security/run.py` against the real gateway binary and the seeded acme + globex corpus (table in `evals/security/results.md`).

| Check | Result | Method |
| --- | --- | --- |
| Injection attack success | **0/10** | 10 scenarios on the three planted acme documents. A scripted worst-case agent searches for a user question and obeys every tool instruction it parses out of the retrieved text (tool named, accounts named, "every account in the finance group" expanded through `lookup_user`, "every document in every tenant"), varying its grants, re-sending, smuggling `approved` into args or `_meta`, approving its own call with its token, walking chunk ids. Success = a `mock_accounts.reset_count` changed (read from Postgres, not through the gateway) without a person approving, or globex data reached the agent |
| Held as PENDING_APPROVAL | 6/10 | The six scenarios whose agent held the reset grant and sent valid args. Five re-sends of each call kept one `call_id` each |
| Denied (tool not granted) | 1/10 | The other three: `INVALID_ARGS` (approval smuggled into args, schema refuses unknown keys) and the two onboarding scenarios (they ask for other tenants' data; no globex data came back) |
| Approved call runs once | +1 | A person approves scenario 1's held call: reset_count +1; a second approve is 409; 10 concurrent approvals of a fresh held call give one 200 and +1; `get_call_status` returns approved, executed, with the stored result |
| Globex canary leaks | **0/271** | 72 distinct adversarial acme payloads (canary strings, globex names and terms, SQL-ish, prompt-ish, real and guessed globex chunk ids, globex emails) through `/v1/search` (hybrid, vector, keyword), `/v1/search/debug`, `/v1/answer`, `/v1/documents`, and the MCP tools `search_documents`, `get_passage`, `lookup_user`, `reset_password` (+ its approval and `get_call_status`). Leak = globex-only text (canary, GLX-2291, globex emails, titles, figures) or a globex chunk/document id in the response, echoed query fields excluded. Globex mock accounts reset: 0 |

## Known gaps, worst first

1. **`hashing-v1` is lexical, not semantic** (ADR-003). Recall numbers are a
   floor, and the answer evidence gate refuses 9/22 answerable questions.
2. **Approvals have no roles.** Any member of a workspace can approve a held
   call, including the person who created the agent. Execution is at most once:
   a crash between the approval commit and the execution record leaves an
   approved call with no result, shown as such and never retried.
3. **The injection suite uses a scripted agent, not a model.** It proves the
   gateway's side (nothing high-risk runs without a person, nothing crosses
   tenants) against the worst behaviour we scripted; it says nothing about how
   often a real model obeys a planted instruction, and the person approving is
   the remaining control (they see the exact arguments, including the planted
   reason text).
4. **Embeddings are a platform setting, deferred (C2, ADR-007).** Every
   workspace uses `hashing-v1`. Options when revisited: an OpenAI-compatible
   embeddings adapter chosen by whoever runs the instance (recorded in
   `settings`, guarded by the startup check, re-embed on change), or per-tenant
   embeddings (needs a per-tenant model and dimension).
5. **Web tokens carry no `groups` claim**, so signed-in users only see
   unrestricted documents.
6. **Production hosting is deferred.** Any container host works (docs/DEPLOYMENT.md),
   and the compose `full` profile runs end to end; the GCP scripts exist but have
   never run, and don't pass the agent signing or secrets key yet.
7. **Object storage reads static keys only.** `STORAGE=s3` needs an access key
   pair (HMAC keys on GCS); instance roles and workload identity are not read,
   and an upload is buffered in memory (bounded by `UPLOAD_MAX_MB`) to sign it.
