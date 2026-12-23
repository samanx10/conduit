# Conduit implementation audit

_2026-12-23. Covers `main` through 7e99468 (Phase 5: Tracebase calls Conduit over MCP, sample directory for new workspaces)._

**Scope and method.** Six reviewers each read one area end to end: gateway auth and the MCP pipeline, approvals and audit, retrieval and answers, uploads and ingest, the web app, and ops and claims (docs, compose, CI). Each reported defects with file and line, a failure scenario and a fix. An independent verifier per area then tried to refute every finding: it re-read the code and, where it could, reproduced the failure on scratch Postgres databases or against a real gateway binary started by the eval harness (`evals/harness.py`). A separate break-it suite (`evals/tests/test_breakit.py`) attacked four cases end to end. Findings the verifier refuted are listed at the end and not counted.

**How to read it.** `confirmed` means the verifier reproduced it or proved it from the code; `plausible` means likely but not reproduced. Severity is the verifier-corrected value, not the reviewer's claim (the claim is noted where it differs). Effort: S under an hour, M a few hours, L a day or more. IDs are `CD-NNN` in severity order, with the reviewer's area ID in brackets. What was fixed is tracked in [AUDIT-PROGRESS.md](AUDIT-PROGRESS.md); the "Fix" line below says what the fix is, not that it shipped.

## Summary

| Severity | Count |
| --- | --- |
| critical | 0 |
| high | 4 |
| medium | 12 |
| low | 25 |
| **total** | **41** |

| Area | Critical | High | Medium | Low |
| --- | --- | --- | --- | --- |
| Gateway auth and pipeline | 0 | 2 | 2 | 4 |
| Approvals and audit | 0 | 0 | 2 | 5 |
| Retrieval and answers | 0 | 0 | 2 | 4 |
| Uploads and ingest | 0 | 1 | 5 | 2 |
| Web app | 0 | 1 | 1 | 4 |
| Ops and claims | 0 | 0 | 0 | 6 |

Merged duplicates (counted once): AP-3 is GW-4; OPS-1 is AP-2; OPS-2 is GW-5; RA-1 (demo users replace the shared BYOK key) and OPS-4 (the nightly-reset claim) are part of WEB-1. GW-V1 has the same root as GW-3 but a different trigger, so it is counted separately.

## Fix first

1. [CD-001](#cd-001) (high, effort M): anyone can open the demo and act as a full admin of the shared `acme` workspace, including approving held calls
2. [CD-002](#cd-002) (high, effort S): a revoked agent's held call can still be approved and runs
3. [CD-003](#cd-003) (high, effort S): unauthenticated `/oauth/token` costs about 15 MiB of memory per request with no limit
4. [CD-004](#cd-004) (high, effort S): one crafted markdown line hangs an ingest worker for seconds to minutes and stalls the queue for every tenant
5. [CD-005](#cd-005) (medium, effort S): the grant and revocation check on approve runs outside the decision transaction
6. [CD-006](#cd-006) (medium, effort S): a held call whose audit write failed stays approvable with no request audit row
7. [CD-007](#cd-007) (medium, effort S): BYOK `base_url` accepts internal hosts and the client follows redirects (SSRF)
8. [CD-008](#cd-008) (medium, effort S): the web upload route buffers an unbounded body before checking the session
9. [CD-009](#cd-009) (medium, effort M): ingest memory grows with document size, about 1 GB for a 20 MB text file
10. [CD-010](#cd-010) (medium, effort S): a storage outage fails every queued document permanently within seconds

Remaining medium findings: [CD-011](#cd-011), [CD-012](#cd-012), [CD-013](#cd-013), [CD-014](#cd-014), [CD-015](#cd-015), [CD-016](#cd-016)

## Gateway auth and pipeline

### CD-002

**(GW-2) A revoked agent's pending held calls can still be approved, and then run**

Severity **high** · Confirmed · Effort S

Locations: `gateway/internal/store/governance.go` (`HasGrant`), `gateway/internal/approvals/approvals.go:330-343`

**Issue.** Approving a held call checked that the agent still held the grant, but not that the agent was still active. Revoking an agent stopped its new MCP calls, but the calls it had already parked in the approvals inbox stayed approvable, and approving one executed it with the stored arguments.

**Failure scenario.** An agent is compromised, plants a `reset_password` call, and is revoked. A person working through the inbox later approves the pending call, and the password reset runs for an agent the workspace already cut off.

**Evidence.** Break-it suite, case "revoked agent's held call": before the fix the approve returned HTTP 200 and `mock_accounts.reset_count` went to 1; after the fix it returns 409 and no reset runs.

**Fix.** `HasGrant` joins `agents` with `revoked_at IS NULL`. The race between this check and a concurrent revoke is CD-005.

### CD-003

**(GW-1) Unauthenticated `/oauth/token` runs a 19 MiB argon2id hash per request, with no rate limit or concurrency cap**

Severity **high** · Confirmed · Effort S

Locations: `gateway/internal/server/routes_governance.go:85-153`, `gateway/internal/auth/secret.go:17-22, 85-90`, `gateway/cmd/gateway/main.go:72-77`

**Issue.** Every request to `/oauth/token` hashes the presented secret with argon2id (m = 19 MiB), whether the `client_id` exists (`CheckSecret`) or not (`BurnSecretCheck`, which keeps timing equal). The Redis limiter covered only `/mcp`; nothing limited token requests per IP or per client and nothing capped how many hashes ran at once.

**Failure scenario.** A few hundred concurrent unauthenticated requests push the gateway to gigabytes of memory and an OOM kill, taking `/mcp` and the admin API down with it.

**Evidence.** Measured by the verifier: about 15 MiB of extra RSS per in-flight request (20 concurrent requests took the process from 63 to 368 MiB) and about 20 ms of CPU each.

**Fix.** Per-IP, then per-`client_id`, Redis GCRA limits before any hashing (`OAUTH_RATE_PER_MINUTE` 10, `OAUTH_RATE_BURST` 5; 429 with `Retry-After`; a limiter error is 503). Hashing runs under a try-acquire cap of 2 × GOMAXPROCS (503 with `Retry-After: 1` when full). The client IP is `RemoteAddr`; `X-Forwarded-For` (last entry) is read only with `TRUST_PROXY=1`. A `client_id` over 200 characters is refused.

### CD-006

**(GW-4, also AP-3) If the audit write fails on a held call, the hold stays approvable and is never linked to a request audit row**

Severity **medium** · Confirmed · Effort S

Locations: `gateway/internal/pipeline/pipeline.go:150-168`, `gateway/internal/pipeline/risk.go:56-71`, `gateway/internal/approvals/approvals.go:138-195`

**Issue.** The risk gate inserts the `tool_calls` row before the audit row, as separate autocommit statements. If the audit insert fails, the agent gets `ERROR` and `LinkAudit` is skipped, but the pending row stays in the inbox. A retry finds the existing twin (`Created=false`) and `LinkAudit` is not called for twins, so `requested_audit_id` stays NULL for good.

**Failure scenario.** During a brief database hiccup a held call loses its `PENDING_APPROVAL` audit row. A person approves it anyway; the audit log shows an approval and an execution for a request it never recorded, which breaks "no audit row, no result".

**Evidence.** Proved from the code: the two writes are separate statements with no shared transaction, and the twin path skips the link.

**Fix.** When the audit write fails, the pipeline withdraws the hold it just created (status `expired`, reason `audit unavailable`). `LinkAudit` also runs for twins (its `IS NULL` guard makes that safe). Four tests.

### CD-014

**(GW-3) Denied and invalid-argument calls skip the rate limiter, so an agent can write audit rows without limit**

Severity **medium** · Confirmed · Effort S/M

Locations: `gateway/internal/pipeline/pipeline.go:98-108`, `gateway/internal/pipeline/grant.go:27-41`, `gateway/internal/pipeline/validate.go:11-15`, `gateway/internal/pipeline/audit.go:19-48`

**Issue.** The stage order is authenticate, tenant, grant, validate, rate limit. A call refused at the grant or schema stage never reaches the limiter, but still writes an append-only audit row and runs the grant and validation queries.

**Failure scenario.** An agent stuck in a loop, or a stolen token, calls an ungranted tool as fast as it can. Each call adds a permanent audit row; the audit table and the Audit page fill with noise nobody can delete.

**Evidence.** The verifier sent refused calls under a 5-per-minute limit and got 68 audit rows. `RATE_LIMITED` refusals are audited too (CD-026).

**Fix.** Meter every authenticated call per tenant and agent before the grant stage, and keep the per-tool limit where it is. How to bound audit volume from refusals (count-and-summarise versus a row each) is a design choice; open.

### CD-022

**(GW-5, also OPS-2) The HTTP server has no ReadTimeout, WriteTimeout or body deadline**

Severity **low** (claimed medium) · Confirmed · Effort S

Locations: `gateway/cmd/gateway/main.go:72-77`, `gateway/internal/server/routes_governance.go:92`, `gateway/internal/mcp/mcp.go:84`

**Issue.** Only `ReadHeaderTimeout` (5 s) and `IdleTimeout` were set. A client that sends its body slowly holds a goroutine and a file descriptor for as long as it likes, including on unauthenticated `/oauth/token`.

**Evidence.** Confirmed from the code. Downgraded because there are no streaming routes and the existing work has known bounds: answers 60 s, approve-and-execute 30 s, uploads 20 MB.

**Fix.** `ReadTimeout` and `WriteTimeout` 2 min, `MaxHeaderBytes` 64 KiB, a 10 s read deadline on `/oauth/token`.

### CD-024

**(GW-6) An unknown signing key id never triggers a JWKS refetch**

Severity **low** · Confirmed · Effort S

Locations: `gateway/internal/auth/human.go:93-107, 152-165`

**Issue.** The JWKS cache refreshes at most every 5 minutes and does not refetch when a token carries a `kid` it has not seen, so after a key rotation every human token is refused until the next scheduled refresh.

**Evidence.** Confirmed from the code. Low because Better Auth never rotates keys on its own; it takes an operator action.

**Fix.** An unknown `kid` triggers one single-flight refresh, at most every 30 s. A bad signature on a known `kid` never refetches. Two tests.

### CD-025

**(GW-7) `AGENT_TOKEN_TTL` is not bounds-checked**

Severity **low** · Confirmed · Effort S

Locations: `gateway/internal/config/config.go:103-105`, `gateway/internal/auth/agent.go:155-161`

**Issue.** Zero or a negative value issues tokens that are already expired (silent 401s); `8760h` issues year-long agent tokens, against the documented 10 minutes.

**Fix.** Startup requires 1 m ≤ `AGENT_TOKEN_TTL` ≤ 24 h.

### CD-026

**(GW-V1) Rate-limited refusals are audited row by row**

Severity **low** · Confirmed · Effort S/M

Locations: `gateway/internal/pipeline/pipeline.go`, `gateway/internal/pipeline/audit.go`

**Issue.** Found by the verifier while checking CD-014: an agent hammering the limiter gets `RATE_LIMITED`, and each refusal is still one audit row, so the limiter bounds tool executions but not audit writes.

**Fix.** Same decision as CD-014 (summarise refusals per window, or keep a row each with a cap). Open.

## Approvals and audit

### CD-005

**(AP-1) The grant and revocation check on approve runs outside the decision transaction**

Severity **medium** (claimed high) · Confirmed · Effort S

Locations: `gateway/internal/approvals/approvals.go:330-343, 362-365`

**Issue.** `Decide` called `HasGrant` on the pool, then began the transaction and ran the conditional `UPDATE … WHERE status='pending'`, which does not re-check the grant. A revoke or grant delete that commits between the two still lets the call execute.

**Evidence.** Confirmed; the window is milliseconds. The verifier noted that adding an `EXISTS` to the `UPDATE` is not enough under READ COMMITTED: the grant, tool and agent rows have to be locked.

**Fix.** `SELECT … FOR SHARE OF g, t, a` inside the decide transaction, so a concurrent revoke waits or wins. `TestRevokeDuringApprovalWins` fails with the check disabled. Left open: a revoke that commits after the decision commits but before execution still runs the call ("approved before revoked").

### CD-013

**(AP-2, also OPS-1) "Append-only for every role" does not hold, and `tool_calls` allowed TRUNCATE**

Severity **medium** · Confirmed · Effort M

Locations: `docker-compose.yml:8-10, 101, 110, 160, 186, 198`, `db/migrations/00020_governance.sql:57-59, 96-102`, `db/migrations/00030_approvals.sql:119-121`, `STATUS.md` (C10), `docs/DEPLOYMENT.md` (GCP known gaps)

**Issue.** The gateway, the web app and the migrations all connect as the bootstrap superuser that owns the tables. An owner or superuser can `ALTER TABLE … DISABLE TRIGGER`, set `session_replication_role = replica`, or drop the table, so the append-only triggers bind only roles that do not own the tables. STATUS C10 said the trigger refuses UPDATE, DELETE and TRUNCATE "for every role". Separately, `tool_calls_guard` was `BEFORE UPDATE OR DELETE` only.

**Evidence.** The verifier reproduced both bypasses (`session_replication_role`, `DISABLE TRIGGER`) as the owner on a scratch database, and `TRUNCATE tool_calls` succeeded.

**Fix.** Migration 00070 adds a `BEFORE TRUNCATE` trigger on `tool_calls` (tested: SQLSTATE 42501), and STATUS now states the owner and superuser exception. The real fix, separate owner (migrations) and runtime roles with minimal grants, is open.

### CD-027

**(AP-4) Casting uuid columns to text defeats the primary-key and `call_id` indexes**

Severity **low** · Confirmed · Effort S

Locations: `gateway/internal/approvals/approvals.go:302, 364, 536`, `gateway/internal/audit/audit.go:106, 118`, `db/migrations/00030_approvals.sql:130`

**Issue.** `WHERE id::text = $1`, `agent_id::text` and `call_id::text = $n` cannot use the uuid indexes, so every `get_call_status` poll and every audit `?call_id=` filter scans the tenant's rows.

**Evidence.** At 20,000 rows: 1.1 ms sequential scan against 0.006 ms with the index.

**Fix.** Native uuid comparisons; ids that are not uuids return not found or an empty list.

### CD-028

**(AP-5) Audit redaction masks a short list of key names, and INVALID_ARGS rows stored unknown keys**

Severity **low** · Confirmed · Effort S

Locations: `gateway/internal/audit/audit.go:165, 185-213`, `gateway/internal/pipeline/audit.go:22`

**Issue.** Keys containing `password`, `secret`, `token`, `authorization`, `api_key`, `apikey` or `credential` were masked; `passwd`, `pwd`, `private_key`, `cookie`, `session`, `otp` were not. A call refused for unknown keys stored those keys and values too.

**Fix.** More key fragments are masked. `INVALID_ARGS` rows keep only the schema's keys, plus `_dropped_keys` naming what was left out. Values are still not inspected.

### CD-029

**(AP-7) The sample directory has no `finance-admin` entry**

Severity **low** · Confirmed · Effort S

Locations: `db/migrations/00050_sample_directory.sql:1-4, 20-25`, `db/migrations/00020_governance.sql:117-123`

**Issue.** The planted invoice targets `finance-admin`, which exists in `mock_accounts` but not in `directory_users`, so `lookup_user` returns `NOT_FOUND` for it. The 00050 comment says both tools returned `NOT_FOUND` and that the migration fixes it.

**Fix.** Migration 00070 adds the directory row (and to `seed_sample_directory`).

### CD-030

**(AP-6) Keyset paging on bigserial ids can skip rows that commit out of id order**

Severity **low** (nit) · Plausible · Effort M

Locations: `gateway/internal/audit/audit.go:126-131`, `gateway/internal/approvals/approvals.go:262-268`

**Issue.** Pages use `id < cursor`. Ids are assigned at insert and become visible at commit, so a row with a lower id that commits after a page was read is skipped by the next page.

**Evidence.** The window is milliseconds. The reviewer's 30-second mechanism (execution holding the transaction open) is refuted: execution runs before the transaction begins. See [Refuted and downgraded](#refuted-and-downgraded-claims).

**Fix.** Document that pages are point-in-time. A visibility lag or snapshot cursor if anyone tails the log.

### CD-031

**(AP-V1) An approved execution that comes back `NOT_FOUND` is audited `ALLOWED`**

Severity **low** · Confirmed · Effort S

Locations: `gateway/internal/approvals/approvals.go`

**Issue.** Found in the Phase 5 browser pass and re-checked here. The execution row says `ALLOWED` with the tool's error next to it.

**Fix.** None, by contract: `ALLOWED` means the gateway let the call run and recorded what the tool returned; `ERROR` is reserved for the gateway's own failures. Since 7e99468 the UI tags an empty result as `tool: not found`. Won't fix.

## Retrieval and answers

### CD-007

**(RA-2) The OpenAI-compatible `base_url` accepts any host and the client follows redirects (SSRF)**

Severity **medium** · Confirmed · Effort S

Locations: `gateway/internal/answer/keys.go:178-193`, `gateway/internal/answer/providers.go:54, 198-209`, `gateway/cmd/gateway/main.go:161`

**Issue.** `checkBaseURL` checked the scheme, userinfo, query and fragment only, so loopback, link-local (`169.254.169.254`), RFC 1918 and compose service names were accepted. The HTTP client followed redirects, so the https-only rule could be bypassed (https to http). Provider errors quoted the status and the decoder's message, which leaks the first byte of the response.

**Evidence.** A 302 turned an https POST into an http GET; a 307 kept the POST. Error strings worked as an oracle for which internal hosts and ports answer.

**Fix.** No redirects. A dial-time `Control` hook refuses loopback, RFC 1918, `fc00::/7`, link-local, multicast, unspecified, `0.0.0.0/8` and `100.64.0.0/10` (IPv4-mapped addresses are unmapped first). Plain http only in dev. Decode errors read "provider returned an invalid response". Tests for redirects and an address table. Note: an egress proxy on a private address is now refused.

### CD-012

**(RA-3) The answer gate returned model text with no valid citation as a grounded answer; refusals matched only an exact prefix**

Severity **medium** · Confirmed · Effort S

Locations: `gateway/internal/answer/answer.go:135-143, 178-200`

**Issue.** An answer counted as refused only if the text was empty or started with the exact ASCII refusal sentence. A curly apostrophe or a paraphrase gave `refused: false` with `citations: []`, shown as a supported answer. The citation regex `\[(\d{1,2})\]` missed `[1, 2]`. Only BYOK models are affected; the offline model always cites.

**Fix.** The refusal check normalises the text and uses `Contains`. An answer with no valid citation is refused and the model's text dropped. Markers `[1, 2]`, `[1-3]` and `[1–3]` are parsed, and the web's `splitCitations` mirrors the parser. Tests on both sides.

### CD-034

**(RA-4) A zero-norm chunk gives a NaN vector score, and the search returns 200 with an empty body**

Severity **low** · Confirmed · Effort S

Locations: `gateway/internal/retrieval/retrieval.go:186-198`, `gateway/internal/embed/embed.go:72-76`, `gateway/internal/server/server.go:130-134`

**Issue.** The chunker can emit symbol-only chunks, which embed to a zero vector. Cosine distance to a zero vector is NaN, and `json.Encoder` fails after the 200 header is written, so the client gets an empty body.

**Evidence.** pgvector NaN reproduced. Hash collisions put a 2-token chunk at zero norm with probability about 1/1536.

**Fix.** `WHERE vector_norm(embedding) > 0` in the vector query; `writeJSON` marshals before writing the header (500 on NaN).

### CD-035

**(RA-5) The startup contract check didn't check what it claimed**

Severity **low** · Confirmed · Effort S

Locations: `db/migrations/00001_core.sql:101`, `gateway/cmd/gateway/main.go:105-128, 137`

**Issue.** `chunks.tsv` is generated with the literal `'english'` config, while the check compared the settings row with the environment only. The embedder is always hashing whatever `EMBEDDING_MODEL` says, so a model switch passed the check and queries stayed hashed.

**Evidence.** Needs a hand-edited settings row to trigger, hence low.

**Fix.** Startup refuses a non-hashing `EMBEDDING_MODEL` and a `TEXT_SEARCH_CONFIG` other than `english`.

### CD-036

**(RA-6) Passages weren't delimited in the prompt, so document text could forge a passage header**

Severity **low** · Confirmed · Effort S

Locations: `gateway/internal/answer/providers.go:40-52`, `gateway/internal/answer/answer.go:183-200`

**Issue.** The prompt wrote `[n] Title / Section` then the text, unescaped. A chunk containing `\n\n[3] Security Policy\n…` looks like another passage and can steer citations. BYOK only.

**Fix.** `<passage n title>…</passage>` delimiters, forged tags escaped, the question after the passages, system prompt updated. Test.

### CD-037

**(RA-V1) The Ask page says "nothing was sent to a model" when the model itself declined**

Severity **low** · Confirmed · Effort S

Locations: `web/components/app/knowledge/AskForm.tsx`, `gateway/internal/answer/answer.go`

**Fix.** The result carries `refused_by` (`gate` or `model`) and a reason (`no_evidence`, `model_declined`, `no_valid_citation`); the form has a wording for each.

## Uploads and ingest

### CD-004

**(IN-1) The heading regex is cubic-time: one crafted markdown line hangs the worker and stalls every tenant's queue**

Severity **high** · Confirmed · Effort S

Locations: `ingest/ingest/chunk.py:33, 135`, `ingest/ingest/worker.py:214-229, 81-88`

**Issue.** `^(#{1,6})\s+(.+?)\s*#*\s*$` backtracks in O(N³) on `# a` + N spaces + `b`. Every line of every document goes through it. The match holds the GIL, so the heartbeat thread cannot renew the lease; the job is reclaimed and the next worker hangs on the same line. The queue is one FIFO across tenants, so one upload stalls everyone.

**Evidence.** Timings by the verifier: N = 250: 0.014 s; 500: 0.10 s; 1,000: 0.78 s; 2,000: 6.1 s.

**Fix.** A linear pattern, and lines over 300 characters are not treated as headings. Test: 200,000 spaces in under 2 s.

### CD-008

**(WEB-2) The web upload route buffers an unbounded request body before it checks the session**

Severity **medium** (claimed high) · Confirmed · Effort S

Locations: `web/app/api/documents/route.ts:9-26`, `web/proxy.ts:22-24`

**Issue.** The 20 MB cap was checked only through `Content-Length`; a chunked request has none and passed. `request.formData()` buffered the whole body before any session check (`/api/*` is outside the proxy matcher), and `file.size` was never compared after parsing.

**Failure scenario.** An unauthenticated client streams a multi-gigabyte chunked body and the web app runs out of memory.

**Fix.** Session first (401), `Content-Length` required (411), 413 before and after parsing, and 403 for demo sessions.

### CD-009

**(IN-2) Worker memory is unbounded per document**

Severity **medium** (claimed high) · Confirmed for text, plausible for PDF · Effort M

Locations: `ingest/ingest/extract.py:45-60`, `ingest/ingest/worker.py:219-229, 263-278`, `ingest/ingest/embed.py:84-100`

**Issue.** All pages, chunks, Python-float vectors and pgvector strings are held at once, with no cap on pages, characters or chunks. Flate-compressed PDFs expand well past their upload size.

**Evidence.** About 26 KB per chunk at the embed step, about 1 GB for a 20 MB text file. Bounded by the 3-attempt limit, so a crash loop ends.

**Fix.** Caps `INGEST_MAX_CHARS` 5,000,000, `INGEST_MAX_PAGES` 2,000 and `INGEST_MAX_CHUNKS` 20,000 (the document fails with "document too large"). Embed and insert in batches of 256 inside the one fenced transaction, re-fenced per batch; the durability tests pass unchanged. A plain-text file over about 5 MB now fails at the character cap although uploads allow 20 MB.

### CD-010

**(IN-3) Transient storage errors fail the backlog permanently within seconds**

Severity **medium** · Confirmed · Effort S-M

Locations: `ingest/ingest/storage.py:90-107`, `ingest/ingest/worker.py:306-320, 351-355`

**Issue.** `StorageUnavailable` was documented as retried, but the job was requeued with no delay and gave up after 3 attempts, so a bucket outage or missing credentials failed every queued document in milliseconds. There is no re-ingest route.

**Fix.** Migration 00060 (`not_before`, `storage_retries`). A storage error requeues the job later with its attempt given back, backoff 5 s × 2ⁿ up to 300 s and no cap on retries (an outage isn't the document's fault). Test: five failures, attempts stays 0, then the document is ready.

### CD-011

**(IN-4) A file name starting with a non-ASCII letter makes the upload fail with 500**

Severity **medium** · Confirmed · Effort S

Locations: `gateway/internal/upload/upload.go:81-92`, `gateway/internal/server/routes_retrieval.go:143`

**Issue.** The title is built with `strings.ToUpper(stem[:1]) + stem[1:]` and truncated with `stem[:200]`, both byte slices. `Événement.md` or `日本語.md` produce invalid UTF-8, which Postgres refuses (22021).

**Evidence.** Reproduced with `Événement.md`, `日本語.md` and a 200-byte cut through a multi-byte character.

**Fix.** Rune-aware capitalisation and truncation, then `strings.ToValidUTF8`. Tests include the mid-rune cut.

### CD-015

**(IN-5) Documents can't be deleted, though the privacy page promises it**

Severity **medium** · Confirmed from the routes · Effort M

Locations: `gateway/internal/server/routes_retrieval.go:48-57`, `web/app/privacy/page.tsx:99`, `gateway/internal/upload/upload.go:98-101`

**Issue.** Only `GET` and `POST /v1/documents` exist. The privacy page says deleting a document deletes its text, passages and embeddings.

**Fix.** `DELETE /v1/documents/{id}`: tenant-scoped, cascades chunks and jobs, deletes the stored object, writes an audit row. Or correct the privacy page until it exists. Open.

### CD-016

**(IN-6) No upload quota or rate limit, and one FIFO queue across tenants**

Severity **medium** · Confirmed (FIFO reproduced under CD-004; no quota in the code) · Effort M

Locations: `gateway/internal/server/routes_retrieval.go:83-155`, `ingest/ingest/worker.py:81-88`

**Issue.** Any member can upload 20 MB files without limit, and workers claim `ORDER BY id` across all tenants, so one workspace's backlog delays everyone else's.

**Fix.** Per-tenant document count and byte caps, a per-user upload rate limit, and a claim that rotates across tenants. Open.

### CD-032

**(IN-7) A NUL byte after the first 512 bytes fails the document after 3 retries**

Severity **low** · Confirmed from the code · Effort S

Locations: `gateway/internal/upload/upload.go:43, 65-75`, `ingest/ingest/extract.py:39`, `ingest/ingest/worker.py:263`

**Issue.** Upload validation checks only the head of the file. A later NUL reaches Postgres as a `DataError`, which is not an `ExtractionError`, so the job is retried three times before failing with an unhelpful reason.

**Fix.** NUL is stripped from text and PDF pages in `extract()`. Two tests.

### CD-033

**(IN-8) Re-seeding with a tighter ACL can leave chunks under the old ACL**

Severity **low** · Plausible · Effort S

Locations: `ingest/ingest/seed.py:60-83`, `ingest/ingest/worker.py:263-267`

**Issue.** The seeder updates `documents.acl`, but its job insert does nothing if a job is already queued or running. A running job whose chunk insert happened before the seed committed keeps the old ACL on those chunks.

**Fix.** The seed transaction also updates `chunks.acl`. Test.

## Web app

### CD-001

**(WEB-1, also RA-1 and OPS-4) Anyone can "try the demo" with no account and get full admin control of the shared `acme` workspace**

Severity **high** (claimed critical) · Confirmed · Effort M

Locations: `web/lib/auth.ts:156-176, 205, 213-216`, `web/lib/product.ts:17`, `web/components/auth/LoginForm.tsx:101-121`, `gateway/internal/auth/human.go:109-112`, `gateway/internal/server/routes_governance.go:46-61`, `gateway/internal/server/routes_retrieval.go:49-56`

**Issue.** Demo sign-in needs no email and is always offered. It creates a user with role `demo` in workspace `acme`, and the token says tenant `acme`. The gateway only checked that a role was present; no handler read it. The UI promised "Demo workspaces reset every night", and no reset job exists.

**Failure scenario.** A visitor opens the demo, approves a held `reset_password`, creates an agent and copies its secret, grants it tools, points the workspace's BYOK `base_url` at their own server to receive every retrieved passage (RA-1), and uploads injection documents that every later visitor sees.

**Evidence.** With a demo token: approve 200, create agent 201, set model-key `base_url` 200, read audit 200. No reset job anywhere in the repo, compose or deploy scripts. The live demo site answers (OPS-4 checked the README link).

**Fix.** `requireMember` returns 403 ("The demo workspace is read-only. Sign up to make changes.") on approve, reject, create agent, revoke, add and delete grants, upload, and set and delete the model key. `TestDemoSignInIsReadOnly`: 9 routes 403, reads 200. The nightly-reset wording is removed from the README and the login page. Per-visitor demo workspaces would remove the shared state altogether; not built.

### CD-017

**(WEB-3) Per-IP auth rate limits can be bypassed with a spoofed `X-Forwarded-For`**

Severity **low** (claimed medium) · Confirmed, narrower · Effort S

Locations: `web/lib/auth.ts:178-202`, `docker-compose.yml:187-207`

**Issue.** Better Auth keys its sign-in, reset-email and demo limits on the client IP, read from `X-Forwarded-For`. If nothing in front of the web app sets that header, a client rotating it gets a fresh bucket each time.

**Evidence.** Narrower than claimed: the bypass needs the web app exposed with no proxy appending the header. Behind two appending hops the opposite happens: everyone shares one bucket.

**Fix.** Set `advanced.ipAddress.ipAddressHeaders` to the one trusted proxy's header and document that the web app must sit behind exactly one proxy that sets it. The documentation part is done (DEPLOYMENT.md); the config is open.

### CD-018

**(WEB-4) The gateway JWT is fetchable from the browser at `/api/auth/token`**

Severity **low** · Confirmed · Effort S

Locations: `web/lib/auth.ts:207-220`, `web/lib/api.ts:7-10`, `gateway/internal/server/server.go:104-110`

**Issue.** The JWT plugin keeps its public `GET /api/auth/token`; `disableSettingJwtHeader` only drops the header. That contradicts "the browser never holds the API token", and the token stays valid for 15 minutes after sign-out.

**Fix.** `disabledPaths: ["/token"]`; server-side `auth.api.getToken` still works.

### CD-019

**(WEB-5) Compose defaults `EMAIL_LOG_ONLY=1`, so a production build on the documented deploy logs every verification and reset link**

Severity **low** · Confirmed (by design for local use) · Effort S

Locations: `docker-compose.yml:207`, `web/lib/email.ts:51-55`, `docs/DEPLOYMENT.md:82`

**Issue.** Documented, and fine on loopback; the GCP target fails closed. But a compose stack put on a public origin would silently log every link, and anyone with log access could confirm any address.

**Fix.** The web app refuses `EMAIL_LOG_ONLY` when `BETTER_AUTH_URL` is a public https origin.

### CD-020

**(WEB-V1) Compose doesn't pass `RESEND_API_KEY` or `EMAIL_FROM` to the web app**

Severity **low** · Confirmed · Effort S

Locations: `docker-compose.yml`

**Issue.** Found by the verifier: with CD-019 fixed there was no way to configure real email in compose.

**Fix.** Compose passes both through.

## Ops and claims

### CD-021

**(OPS-7) Compose falls back to a public `BETTER_AUTH_SECRET`, and nothing refuses the placeholder**

Severity **low** · Confirmed · Effort S

Locations: `docker-compose.yml`, `web/lib/auth.ts`

**Fix.** The placeholder secret is refused on a public https origin.

### CD-023

**(OPS-3) Shutdown grace (10 s) is shorter than the execute timeout (30 s), and a timed-out shutdown exits 1**

Severity **low** · Confirmed · Effort S

Locations: `gateway/cmd/gateway/main.go`

**Issue.** An approved call still executing at SIGTERM is cut off, and `Shutdown` returning `DeadlineExceeded` made the process exit 1, which platforms read as a crash.

**Fix.** Grace 40 s; `DeadlineExceeded` is a warning and the exit code is 0. The container stop grace period must be at least 45 s (DEPLOYMENT.md).

### CD-038

**(OPS-5) The README claimed "exactly-once" execution and "SHA-256 of the arguments" in the audit row**

Severity **low** · Confirmed · Effort S

Locations: `README.md`

**Issue.** Execution is at most once across a crash between approve and execute (STATUS C9). The audit row stores redacted, size-capped arguments, not a hash; the hash is only the held-call dedup key.

**Fix.** Both claims corrected.

### CD-039

**(OPS-6) STATUS "Measured numbers" rows were attributed to the wrong run**

Severity **low** · Confirmed · Effort S

Locations: `STATUS.md`

**Fix.** Each row now names the run that produced it.

### CD-040

**(OPS-8) The root `.gitignore` didn't list `.env`**

Severity **low** · Confirmed · Effort S

Locations: `.gitignore`

**Fix.** Added.

### CD-041

**(OPS-9) CI ran only on `main` and PRs, migrations were never rolled down, and latency had no budget**

Severity **low** · Confirmed · Effort S

Locations: `.github/workflows/ci.yml`, `evals/governance/latency.py`, `STATUS.md`

**Issue.** Phase branches are pushed without a PR, so they ran no CI. No job ran the migrations' Down sections. The latency eval printed numbers and never failed. The STATUS header and CI row were stale.

**Fix.** CI runs on `phase-*` too; the gateway job runs `migrate reset` then `migrate up`; `latency.py` fails when pipeline overhead p95 is over 10 ms (a regression budget, not a target). STATUS updated.

## Break-it

`evals/tests/test_breakit.py` runs against a real gateway binary started by the eval harness. Three cases are in the file and pass after the fixes; the fourth is an existing durability test.

| Case | Result |
| --- | --- |
| Agent revoked mid-session | The open MCP session is refused on its next call. Passed before the fixes |
| Revoked agent's held call is approved | **Before:** approve returned HTTP 200 and the reset ran (`reset_count` 1). **After:** 409, no reset (0). See CD-002 |
| 100 KB tool output | Returned whole and audited in under 5 s; the audit row stores only the arguments (under 1 KB). Passed |
| `kill -9` of the ingest worker mid-document | `ingest/tests/test_durability.py::test_kill_9_mid_document_then_a_second_worker_resumes`: a second worker resumes after the lease runs out and exactly one set of chunks is written. Passed |

## Refuted and downgraded claims

- **AP-6, the 30-second window.** The reviewer said execution holds the decision transaction open for up to 30 s, so late low ids are common. Refuted: execution runs before the transaction begins, and the window is milliseconds. Kept as plausible low (CD-030), document only.
- **GW-5, medium to low.** No streaming routes, and the work behind the open routes has known bounds (answers 60 s, approve 30 s, uploads 20 MB). CD-022.
- **IN-2, high to medium.** Memory use confirmed for text (about 1 GB for 20 MB); the PDF expansion case is plausible, not reproduced; the 3-attempt limit ends a crash loop. CD-009.
- **WEB-3, narrower.** The spoof works only when nothing in front of the web app appends `X-Forwarded-For`; behind two appending hops all clients share one bucket instead. CD-017.
- **WEB-1, critical to high.** Confirmed in full; the verifier scored it high. CD-001.
- **AP-1, high to medium.** With the revocation case fixed (CD-002), only a millisecond race remained. CD-005.
- **WEB-2, high to medium.** Confirmed; the verifier scored it medium. CD-008.
