# Audit remediation progress

Two audits: the Phase 6 implementation audit ([AUDIT.md](AUDIT.md), CD-*), first below, and the Phase 8 product audit ([phase-8/AUDIT.md](phase-8/AUDIT.md), CUX/CPR/CBE/XDX), at the end.

## Phase 6 audit

_2026-12-23. Tracks [AUDIT.md](AUDIT.md) (main through 7e99468). Fixed on `phase-6` (54c85f8) and `phase-7`, both merged into main._

**No deployment validation; local tests only.** Every "Fixed" row was checked with the tests named, against local Postgres and Redis and, for the black-box cases, a real gateway binary started by the eval harness. Nothing here has run on a hosted stack.

States: **Fixed (phase-6)** or **Fixed (phase-7)**, **Partly fixed** (what is left is stated), **Open**, **Won't fix (by design)**, **Documented** (behaviour unchanged, now written down).

| Finding | State | Change and evidence |
| --- | --- | --- |
| CD-001 (WEB-1, RA-1, OPS-4) | Fixed (phase-6) | `requireMember` refuses demo tokens with 403 on approve, reject, create agent, revoke, grants (add, delete), upload, model key (set, delete). `demo_test.go` `TestDemoSignInIsReadOnly`: 9 routes 403, reads 200. Nightly-reset wording removed. The demo still shares one `acme` workspace for reads |
| CD-002 (GW-2) | Fixed (phase-6) | `HasGrant` joins `agents.revoked_at IS NULL`. Break-it case: approve was 200 with `reset_count` 1, now 409 with 0 |
| CD-003 (GW-1) | Fixed (phase-6) | Per-IP then per-`client_id` GCRA on `/oauth/token` (`OAUTH_RATE_PER_MINUTE` 10, `OAUTH_RATE_BURST` 5, 429 + `Retry-After`, limiter error 503); hashing under a 2 × GOMAXPROCS try-acquire cap (503, `Retry-After: 1`); `TRUST_PROXY=1` to read `X-Forwarded-For`; `client_id` over 200 chars refused. `oauth_limits_test.go` |
| CD-004 (IN-1) | Fixed (phase-6) | Linear heading pattern, lines over 300 chars skipped. Test: 200,000 spaces under 2 s |
| CD-005 (AP-1) | Fixed (phase-7) | Phase 6: `FOR SHARE OF g, t, a` inside the decide transaction (`TestRevokeDuringApprovalWins`). Phase 7: the grant is checked again under the same locks right before the tool runs; a revoke, grant delete or tool disable committed after the decision stops the run (`approved`, `executed_at` set, `error = REVOKED`, audit `DENIED` at stage `execute`, `get_call_status` `error_detail`). `TestRevokeAfterApprovalStopsTheRun` (agent revoked, grant deleted, revoke still uncommitted; fails with the check disabled) and break-it `test_a_revoke_racing_an_approval_never_runs_unrecorded` (8 races through the binary). Left by design: a revoke committing while the tool is already running doesn't stop that run (at most `executeTimeout`, 30 s) |
| CD-006 (GW-4, AP-3) | Fixed (phase-6) | A hold whose audit write failed is withdrawn (`expired`, reason `audit unavailable`); `LinkAudit` also runs for twins. 4 pipeline tests |
| CD-007 (RA-2) | Fixed (phase-6) | No redirects; dial-time refusal of loopback, private, link-local, multicast, unspecified, CGNAT and IPv4-mapped forms; http only in dev; generic decode error. Redirect and address-table tests. An egress proxy on a private IP is now refused |
| CD-008 (WEB-2) | Fixed (phase-6) | Session first (401), `Content-Length` required (411), 413 before and after parsing, demo 403 |
| CD-009 (IN-2) | Fixed (phase-6) | `INGEST_MAX_CHARS` 5,000,000, `INGEST_MAX_PAGES` 2,000, `INGEST_MAX_CHUNKS` 20,000; embed and insert in batches of 256 in the one fenced transaction. `ingest/tests/test_limits.py`; `test_durability.py` unchanged and passing. A text file over about 5 MB now fails at the character cap (DEPLOYMENT.md) |
| CD-010 (IN-3) | Fixed (phase-6) | Migration 00060 (`not_before`, `storage_retries`); storage errors back off 5 s × 2ⁿ to 300 s without using an attempt. Test: 5 failures, attempts 0, then ready. No re-ingest route yet |
| CD-011 (IN-4) | Fixed (phase-6) | Rune-aware title, `strings.ToValidUTF8`; tests include `Événement.md`, `日本語.md` and a mid-rune 200-byte cut |
| CD-012 (RA-3) | Fixed (phase-6) | Normalised `Contains` refusal check; no valid citation means refused; `[1, 2]`, `[1-3]`, `[1–3]` parsed in Go and in the web's `splitCitations`. Tests both sides |
| CD-013 (AP-2, OPS-1) | Fixed (phase-7) | Phase 6: `BEFORE TRUNCATE` on `tool_calls` (00070). Phase 7: migration 00100 adds NOLOGIN roles `conduit_gateway`, `conduit_ingest`, `conduit_web` with per-table, per-column grants derived from each service's SQL; `migrate logins` creates the runtime logins from `GATEWAY_DB_PASSWORD`/`INGEST_DB_PASSWORD`/`WEB_DB_PASSWORD`; compose, CI, the eval harness and the GCP scripts run services as those logins and only `migrate` as the owner. The gateway refuses to start as a superuser or table owner (warning with `CONDUIT_DEV=1`). `TestGatewayLoginCannotBypassTheGuards` (UPDATE/DELETE/TRUNCATE on `audit_events`, DELETE/TRUNCATE on `tool_calls`, `DISABLE TRIGGER`, `session_replication_role`, DDL: all 42501), `TestIngestLoginReachesOnlyTheQueue`, `TestRuntimeGrantsCoverEveryRelation` (fails on any relation in public without its expected grants). The whole evals suite runs with the gateway as its runtime login. Left: the ingest worker has no owner check; logins use passwords, not Cloud SQL IAM |
| CD-014 (GW-3) | Fixed (phase-7) | Decision: count and summarise. Every authenticated call passes a per-agent limit before the grant stage (`agent_rate_limit`, `AGENT_RATE_PER_MINUTE` 300, `AGENT_RATE_BURST` 60, fails closed). The first `DENIED`/`INVALID_ARGS`/`RATE_LIMITED` per tenant, agent, tool and minute writes a full row; later ones increment `audit_refusal_counts` (00080, one statement, guard trigger: only the count and `last_at` change); unknown tool names share one key. `GET /v1/audit` returns `suppressed_count`; the Audit page shows "and N more like this". `TestAgentLimitRunsBeforeGrant`, `TestRefusalsAreSummarised`, `TestRefusalWindowsInPostgres` (20 concurrent: one row, count 19), `TestRepeatedRefusalsAreSummarised`, eval `test_refusals_are_metered_per_agent_and_summarised`. A summarised refusal's own args and trace id are not kept |
| CD-015 (IN-5) | Fixed (phase-7) | `DELETE /v1/documents/{id}` (member, demo 403, same 404 for other tenants, ACL-hidden and malformed ids): one transaction locks the jobs, deletes the document (chunks and jobs cascade), writes an append-only `document_deletions` trace (actor, title, size, chunks) and a `storage_deletions` outbox row; the gateway deletes the object after commit and a sweeper retries failures (30 s doubling to 6 h). An in-flight ingest ends with `LeaseLost` and no chunks. Tests: gone from listing, every search mode, the debugger, answers, `get_passage` and disk; delete mid-extraction and mid-write; S3 and local deletes, foreign URIs skipped. Web Delete with confirm; privacy page matches |
| CD-016 (IN-6) | Fixed (phase-7) | Per-tenant caps (`TENANT_MAX_DOCUMENTS` 500, `TENANT_MAX_BYTES` 1 GiB) checked under a tenant row lock in the upload transaction (409 when full; the lock test fails without it); per-user `UPLOAD_RATE_PER_HOUR` 30 (429 + `Retry-After`, 503 if Redis fails). The ingest claim orders by the tenant's running jobs, then its last turn (`ingest_tenant_turns`), then job id, still `SKIP LOCKED` with leases and backoff: a single job behind another tenant's 20-job backlog is claimed within two claims. Claim is ~10 ms with 10,160 queued jobs; it grows with the backlog, which the quotas bound |
| CD-017 (WEB-3) | Fixed (phase-7) | `advanced.ipAddress` from `AUTH_IP_HEADERS` and `AUTH_TRUSTED_PROXIES` (`web/lib/client-ip.ts`); the web app refuses to start on a public https origin without `AUTH_IP_HEADERS` except on Vercel (which replaces `X-Forwarded-For`); the GCP script sets `x-forwarded-for` (a client-sent list is skipped, not trusted). 5 tests |
| CD-018 (WEB-4) | Fixed (phase-6) | `disabledPaths: ["/token"]` |
| CD-019 (WEB-5) | Fixed (phase-6) | `EMAIL_LOG_ONLY` refused on a public https origin |
| CD-020 (WEB-V1) | Fixed (phase-6) | Compose passes `RESEND_API_KEY` and `EMAIL_FROM` |
| CD-021 (OPS-7) | Fixed (phase-6) | Placeholder `BETTER_AUTH_SECRET` refused on a public https origin |
| CD-022 (GW-5, OPS-2) | Fixed (phase-6) | `ReadTimeout`/`WriteTimeout` 2 min, `MaxHeaderBytes` 64 KiB, 10 s read deadline on `/oauth/token` |
| CD-023 (OPS-3) | Fixed (phase-6) | Shutdown grace 40 s; `DeadlineExceeded` logged as a warning, exit 0. Stop grace period of at least 45 s documented |
| CD-024 (GW-6) | Fixed (phase-6) | Unknown `kid` triggers a single-flight JWKS refresh, at most every 30 s; known `kid` with a bad signature never refetches. 2 tests |
| CD-025 (GW-7) | Fixed (phase-6) | `AGENT_TOKEN_TTL` must be 1m..24h at startup. `config_test.go` |
| CD-026 (GW-V1) | Fixed (phase-7) | Same change as CD-014: `RATE_LIMITED` refusals are summarised per minute, and the per-agent limit bounds every call |
| CD-027 (AP-4) | Fixed (phase-6) | Native uuid comparisons (was 1.1 ms seq scan against 0.006 ms index at 20,000 rows); non-uuid ids give not found or an empty list |
| CD-028 (AP-5) | Fixed (phase-6) | More secret key fragments masked; `INVALID_ARGS` rows keep schema keys plus `_dropped_keys`. Values still not inspected |
| CD-029 (AP-7) | Fixed (phase-6) | Migration 00070 adds the `finance-admin` directory row and updates `seed_sample_directory` |
| CD-030 (AP-6) | Documented | Audit and approvals pages are point-in-time: a row committing a few ms out of id order can be missed by the next page. The reviewer's 30 s mechanism was refuted |
| CD-031 (AP-V1) | Won't fix (by design) | An approved execution that returns `NOT_FOUND` stays `ALLOWED` with the tool error; `ERROR` is the gateway's own failure. The UI tags empty results since 7e99468 |
| CD-032 (IN-7) | Fixed (phase-6) | NUL stripped from text and PDF pages; 2 tests |
| CD-033 (IN-8) | Fixed (phase-6) | Seed transaction also updates `chunks.acl`; test |
| CD-034 (RA-4) | Fixed (phase-6) | `vector_norm(embedding) > 0` in the vector query (test fails with NaN without it); `writeJSON` marshals first, 500 on failure |
| CD-035 (RA-5) | Fixed (phase-6) | Startup refuses a non-hashing `EMBEDDING_MODEL` and a non-`english` `TEXT_SEARCH_CONFIG` |
| CD-036 (RA-6) | Fixed (phase-6) | `<passage n title>…</passage>` delimiters, forged tags escaped, question after passages; test |
| CD-037 (RA-V1) | Fixed (phase-6) | `refused_by` (`gate`/`model`) and reason (`no_evidence`, `model_declined`, `no_valid_citation`); three wordings in the Ask form |
| CD-038 (OPS-5) | Fixed (phase-6) | README: at-most-once wording; audit stores redacted arguments, not a hash |
| CD-039 (OPS-6) | Fixed (phase-6) | STATUS measured rows name their run |
| CD-040 (OPS-8) | Fixed (phase-6) | `.env` in the root `.gitignore` |
| CD-041 (OPS-9) | Fixed (phase-6) | CI on `phase-*`; `migrate reset` then `up` in the gateway job; `latency.py` fails over a 10 ms pipeline-overhead p95 budget. Green on GitHub |

**Tests run for the fixes** (from the fixers' reports): gateway server 26 tests plus the upload, auth, config, pipeline, approvals and store packages, gofmt and vet clean; answer and retrieval 33 tests; ingest 30 + 29 tests, ruff and pyright clean; web `knowledge.test` 3/3 and eslint clean; `evals/tests/test_breakit.py` 3 passing.

**Phase 7** (2026-12-23) closed the six that were open: CD-013, CD-005, CD-015, CD-016, CD-014 with CD-026, and CD-017. Migrations 00080 (refusal summaries), 00090 (deletion trace and outbox, size column, tenant turns) and 00100 (runtime roles, granting every table including those). The full check passed on a fresh database with migrations as the owner, a reset and re-run, the worker draining as `conduit_ingest_login` and the eval harness running the gateway as `conduit_gateway_login`.

**Not run here:** `docker compose --profile full up` and CI's images job (image builds need the keychain over SSH; compose was checked with `docker compose config -q`), and the GCP scripts. Nothing has run on a hosted stack.

## Phase 8 audit

_2026-12-24. Tracks [phase-8/AUDIT.md](phase-8/AUDIT.md), the Conduit (C-*) and cross-product (XDX-*) findings. Fixed on `phase-8/w1` to `phase-8/w5` and `phase-8/w9`, merged on `phase-8/merge`; the plan is [phase-8/PLAN.md](phase-8/PLAN.md) and what was left is [phase-8/LEFTOVERS.md](phase-8/LEFTOVERS.md). Tracebase-only findings (TUX/TPR/TBE) are tracked in Tracebase's own file._

**Local tests only, as above.** The merged branch passed the full check on a fresh database (gateway race tests, ingest, embedder, evals on both embedding spaces, web lint, types, tests and build). Browser passes were made per workstream before the merge, not on the merged app. "dup" rows were fixed with the finding they duplicate.

| Finding | State | Change |
| --- | --- | --- |
| CUX-01, CPR-03 | Fixed (W4) | "Load sample documents" in onboarding and the empty Documents page queues a `sample_load` job; the worker expands the acme corpus into the workspace with progress and a redirect |
| CUX-02, CBE-02, CPR-04 | Fixed (W2) | Per-agent MCP keys (`cak_`, 90 days, revocable) on `/mcp/key`; path-suffixed RFC 9728/8414 metadata for `/mcp`; snippets with no curl+jq. Origin-level discovery deliberately not served (ADR-010) |
| CUX-03, CBE-05, CPR-05 | Fixed (W2) | Presets and grants in the create request, `PUT /v1/agents/{id}/grants`, `POST /v1/grants/batch`, Test connection |
| CUX-04 | Fixed (W2) | Connect tabs for Claude Code, Cursor, Claude Desktop, Tracebase, curl and PowerShell |
| CUX-05, CPR-07, XDX-06 | Fixed (W3) | Polling inbox with a nav badge and tab title, "N new" pill, countdown; webhook, Slack and email channels through an outbox |
| CUX-06, CPR-01 | Fixed (W1) | Better Auth organizations: owner, admin, member; invitations, roles, removal, transfer, workspace switcher |
| CUX-07 | Fixed (W1, all) | `DemoLock` disables write controls with a sign-up link; demo banner; the gateway still 403s |
| CUX-08 | Fixed (W1) | `ApiProblem` split by status (403 role, 404, 409, 429, 5xx) with Retry and a reference id |
| CUX-09, CPR-13 | Fixed (W3) | Audit filters (call_id, actor, since/until presets), linked ids, CSV/NDJSON export |
| CUX-10, CPR-09 | Fixed (W3) | Decisions store the person's name and email ("You" for yourself) |
| CUX-11 | Fixed (W3) | Tool description, risk and effect line on cards; result toast with a View link |
| CUX-12 | Fixed (W3) | j/k/a/r keys, bulk reject with a reason, agent and tool filters |
| CUX-13, CPR-23 | Fixed (W2) | Confirm before granting a high-risk tool; unavailable tools disabled with a reason; tool detail with its schema |
| CUX-14 | Fixed (W2) | Grants filter, sticky first column, row and column menus |
| CUX-15, CPR-06, CBE-16, XDX-11 | Fixed (W2) | Rotate (same id and grants, 10 min overlap), rename, description; last seen and 24 h counts; hide revoked; `TENANT_MAX_AGENTS`; `seed-agent` rotates instead of revoke+create |
| CUX-16 | Fixed (W2) | Secret dialog with an acknowledgement, copy, `.env` download and a leave guard |
| CUX-17, CPR-12 | Fixed (W4) | Several files by picker or drag and drop, per-file progress, inline 409/429, quota above the table |
| CUX-18 | Fixed (W4) | Paged list with status chips and title search; document detail page |
| CUX-19 | Fixed (W4) | Clear asks first; `POST /v1/settings/model-key/test`, run after Save |
| CUX-20, CPR-17 | Fixed (W1) | Rename, usage against caps, owner-only delete workspace |
| CUX-21 | Fixed (W1) | Overview "Get set up" checklist from live data and 24 h tiles |
| CUX-22 | Fixed (W4) | Ask starters and empty state; Retrieval `?q=` and `?doc=` |
| CUX-23 | Fixed (W3) | Live toggle, export, agent Activity link |
| CUX-24 | Fixed (W2) | Last token and last call times, 24 h allowed/denied counts |
| CUX-25 | Fixed (W1) | `error.tsx` and `loading.tsx` inside the shell; header breadcrumb |
| CUX-26 | Fixed (W1, W3, W4) | `RefreshWhileActive` and `FilteredList` used; stale "Day N" and STUB comments gone |
| CUX-27, XDX-24 | Fixed (W1, W2, W3, W9) | Plainer copy ("workspace", not "tenant"); `docs/GLOSSARY.md` shared with Tracebase |
| CPR-02, CBE-06 | **Deferred** | Tenant HTTP tools (00125, `/v1/tools` writes) not started; the upstream MCP proxy was already deferred. The catalog is still the four built-in tools |
| CPR-08 | Fixed (W3) | `approval_policies` (tool, optional agent, allow/hold/deny, TTL, second person), cached at stage 6; 409 `SELF_APPROVAL` |
| CPR-10 | Fixed (W2, merge) | `agents.groups` in the retrieval scope at stage 2 and for approved runs; the web picks them from the workspace's groups and refuses unknown ones |
| CPR-11, CBE-19 | Fixed (W1, W4) | Teams as groups in the JWT `groups` claim; "Visible to" on upload (the caller's teams); `PATCH /v1/documents/{id}/acl` (admin) lists every workspace team and refuses a list that locks the caller out |
| CPR-14 | Fixed (W3) | Per-workspace retention, `migrate prune-audit` as the owner, `audit_prunes` |
| CPR-15 | Fixed (W1, final fixes) | Admin API keys (`cdk_`, read/write/admin), refused on `/mcp`. After review: stored as SHA-256 (argon2id checks of older keys capped at 4 at once), capped at the creator's current role, and bound by the self-approval checks as their creator |
| CPR-16 | Fixed (W2) | The sample directory is opt-in (`is_sample`, tagged results, Settings → Sample data) |
| CPR-18 | Fixed (W3) | `executing` stamped before the run; a sweeper settles crashes as `execution_unknown` (terminal); Re-request. Verified by Go tests, not by killing a live gateway |
| CPR-19 | Fixed (W4) | `GET /v1/documents/deletions` and a Deleted tab |
| CPR-20 | Fixed (W3) | Ring of the last 10 refusal samples on each summary row |
| CPR-21 | Fixed (W4) | PDF headings from the outline or fonts, with fixtures |
| CPR-22 | Fixed (W5), partly | Local leaf-ir embeddings: vector recall@5 0.750 → 1.000, unanswerable refused 13/18 → 18/18. **Left:** 15/32 false refusals at the calibrated gate (in-sample) |
| CPR-24 | Fixed (W2) | Test connection (token, tools/list, optional search) on the dialog and each row |
| CPR-25 | **Deferred** | Per-agent and per-tool rate limits |
| CBE-03 | Fixed (W4) | Extraction in a child process under `INGEST_JOB_TIMEOUT_SECONDS`; a per-job budget stops the heartbeat |
| CBE-04 | Fixed (W5) | `hnsw.iterative_scan = relaxed_order`, `ef_search` 100, per-space partial HNSW; starvation test |
| CBE-07 | Fixed (W1, W3) | `admin_events` (00110) written in the same transaction as each change; "Admin changes" view |
| CBE-08 | Fixed (W3) | Background expirer with `EXPIRED` audit rows and `call.expired` notifications; expiry computed in reads |
| CBE-09 | Fixed (W1, W3, final fixes) | Least role per route (`TestRouteRoleTable`, `TestRouteRoleMatrix`); approve is admin; self-approval guard, which since the review also covers admin API keys and agents a key made, and the inbox disables Approve up front |
| CBE-10 | Fixed (W4) | Keyset paging with totals and quota usage |
| CBE-11 | Fixed (W1, W4), partly | `X-Request-Id`, request-scoped logs, Prometheus `/metrics`, JSON worker logs. **Left:** OpenTelemetry export |
| CBE-12 | Fixed (W1, W5) | `/livez`; `/readyz` checks DB, signing keys, Redis and the embedder (degraded, still ready) |
| CBE-13 | Fixed (W1) | Pool limits, 5 s statement and 2 s lock timeouts |
| CBE-14 | Fixed (W4) | Reconnect with backoff, SIGTERM hand-back without using an attempt, owner refused without `CONDUIT_DEV=1` |
| CBE-15, XDX-12 | Fixed (W2; W9 on the Tracebase side) | `OAUTH_IP_RATE_PER_MINUTE` 300, charged only by failed attempts |
| CBE-17 | Fixed (W2) | Optional `CONDUIT_SECRET_PEPPER`: HMAC-SHA256 for new secrets, rehash on login (ADR-010) |
| CBE-18 | Fixed (W3), partly | Indexes (00141) and retention. **Left:** monthly partitioning |
| CBE-20 | Fixed (W4) | `content_sha256` dedupe (200 with `duplicate_of`); `POST /v1/documents/{id}/reingest` |
| CBE-21 | Partly fixed (W2) | Add or remove the sample directory; no list or import of directory rows |
| CBE-22 | Fixed (W1) | Recover middleware (500 with the id); a panic in a stage is an audited `ERROR`. A panic inside an approved run's execution returns 500 without its own audit row |
| CBE-23, XDX-23 | Fixed (W2; specs in the version hash on the Tracebase side) | `retry_after_ms`, `destructiveHint`, `_meta` `conduit/risk` and `conduit/approval` |
| CBE-24 | Fixed (W1, W4) | Strict config without `CONDUIT_DEV=1` in the gateway and the worker |
| CBE-25 | Fixed (W3, W4) | Deletion trace readable, refusal ring, decided_by name |
| CBE-01 | Refuted | See the audit's Refuted section |
| XDX-01 | Fixed (W2, W9) | Tracebase preset with a `conduit-connect:v1:` connection string and "Open in Tracebase" |
| XDX-03 | Fixed (W2, merge) | Snippets from `GATEWAY_PUBLIC_URL`, never the request; compose sets it to `http://localhost:8001` |
| XDX-04 | Fixed (W4, W9) | The sample corpus loads self-serve, so INV-5512 exists in a new workspace |
| XDX-05 | Fixed (W3; W9 calls it from Tracebase) | `withdraw_call`; a withdrawn call can't be approved |
| XDX-07 | Fixed (W3) | `trace_url` and `caller` stored and shown; "Open run in Tracebase" |
| XDX-14 | Fixed (W3) | Repeated `get_call_status` polls collapsed; system tools hidden by default |
| XDX-18 | Fixed (W9), not yet run on GitHub | `mint-dev-token`, golden MCP exchanges in `contracts/mcp/`, the joint workflow in Tracebase |
| XDX-19 | Fixed (merge) | README: `ingest.seed` usage, the Tracebase link claim, roles and embeddings rows; `scripts/docs-lint.sh` in CI |
| XDX-20 | Fixed (W4) | In-app hints no longer assume a source checkout (dev-only hints behind `NODE_ENV=development`) |
| XDX-25 | **Deferred** | Shared UI kit and cross-navigation beyond the Tracebase links |
| XDX-02, XDX-08, XDX-09, XDX-10, XDX-13, XDX-15, XDX-16, XDX-17, XDX-21, XDX-22 | Tracebase side | Fixed or tracked in Tracebase's AUDIT-PROGRESS |

**Found after the merge** (QA pass and code review, no audit id; details in [phase-8/LEFTOVERS.md](phase-8/LEFTOVERS.md) C-L38 to C-L50): fixed are the empty demo workspace on a fresh compose stack, file-name titles for the sample documents, Approve enabled for the agent's creator, admin API keys approving their creator's agents' calls, the worker holding the tenant row through embedding calls, restricted titles in the admin change log, the gateway's missing retry grant on `reembed_jobs`, unbounded argon2id checks for a known key id, demoted admins keeping admin keys, DNS rebinding of the worker's BYOK check, and `ingest.reembed` needing INSERT on `tenants`. Not done: a pass with a real MCP client and real notification delivery.

**Also left from Phase 8** (no finding id): migration `00210` (dropping `chunks.embedding`) not written; BYOK embedding gates are placeholders; email notifications have no rate limit; deploy/gcp would not start a Phase 8 gateway (no `REDIS_URL` or signing key). All in [phase-8/LEFTOVERS.md](phase-8/LEFTOVERS.md).
