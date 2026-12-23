# Audit remediation progress

_2026-12-23. Tracks [AUDIT.md](AUDIT.md) (main through 7e99468). Work is on branch `phase-6`._

**No deployment validation; local tests only.** Every "Fixed locally" row was checked with the tests named, against local Postgres and Redis and, for the black-box cases, a real gateway binary started by the eval harness. Nothing here has run on a hosted stack.

States: **Fixed locally (phase-6)**, **Partly fixed** (what is left is stated), **Open**, **Won't fix (by design)**, **Documented** (behaviour unchanged, now written down).

| Finding | State | Change and evidence |
| --- | --- | --- |
| CD-001 (WEB-1, RA-1, OPS-4) | Fixed locally (phase-6) | `requireMember` refuses demo tokens with 403 on approve, reject, create agent, revoke, grants (add, delete), upload, model key (set, delete). `demo_test.go` `TestDemoSignInIsReadOnly`: 9 routes 403, reads 200. Nightly-reset wording removed. The demo still shares one `acme` workspace for reads |
| CD-002 (GW-2) | Fixed locally (phase-6) | `HasGrant` joins `agents.revoked_at IS NULL`. Break-it case: approve was 200 with `reset_count` 1, now 409 with 0 |
| CD-003 (GW-1) | Fixed locally (phase-6) | Per-IP then per-`client_id` GCRA on `/oauth/token` (`OAUTH_RATE_PER_MINUTE` 10, `OAUTH_RATE_BURST` 5, 429 + `Retry-After`, limiter error 503); hashing under a 2 × GOMAXPROCS try-acquire cap (503, `Retry-After: 1`); `TRUST_PROXY=1` to read `X-Forwarded-For`; `client_id` over 200 chars refused. `oauth_limits_test.go` |
| CD-004 (IN-1) | Fixed locally (phase-6) | Linear heading pattern, lines over 300 chars skipped. Test: 200,000 spaces under 2 s |
| CD-005 (AP-1) | Partly fixed | `FOR SHARE OF g, t, a` inside the decide transaction; `TestRevokeDuringApprovalWins` fails with the check disabled. **Open:** a revoke committed after the decision commits but before execution still runs the call ("approved before revoked") |
| CD-006 (GW-4, AP-3) | Fixed locally (phase-6) | A hold whose audit write failed is withdrawn (`expired`, reason `audit unavailable`); `LinkAudit` also runs for twins. 4 pipeline tests |
| CD-007 (RA-2) | Fixed locally (phase-6) | No redirects; dial-time refusal of loopback, private, link-local, multicast, unspecified, CGNAT and IPv4-mapped forms; http only in dev; generic decode error. Redirect and address-table tests. An egress proxy on a private IP is now refused |
| CD-008 (WEB-2) | Fixed locally (phase-6) | Session first (401), `Content-Length` required (411), 413 before and after parsing, demo 403 |
| CD-009 (IN-2) | Fixed locally (phase-6) | `INGEST_MAX_CHARS` 5,000,000, `INGEST_MAX_PAGES` 2,000, `INGEST_MAX_CHUNKS` 20,000; embed and insert in batches of 256 in the one fenced transaction. `ingest/tests/test_limits.py`; `test_durability.py` unchanged and passing. A text file over about 5 MB now fails at the character cap (DEPLOYMENT.md) |
| CD-010 (IN-3) | Fixed locally (phase-6) | Migration 00060 (`not_before`, `storage_retries`); storage errors back off 5 s × 2ⁿ to 300 s without using an attempt. Test: 5 failures, attempts 0, then ready. No re-ingest route yet |
| CD-011 (IN-4) | Fixed locally (phase-6) | Rune-aware title, `strings.ToValidUTF8`; tests include `Événement.md`, `日本語.md` and a mid-rune 200-byte cut |
| CD-012 (RA-3) | Fixed locally (phase-6) | Normalised `Contains` refusal check; no valid citation means refused; `[1, 2]`, `[1-3]`, `[1–3]` parsed in Go and in the web's `splitCitations`. Tests both sides |
| CD-013 (AP-2, OPS-1) | Partly fixed | Migration 00070: `BEFORE TRUNCATE` trigger on `tool_calls` (test: 42501). STATUS C10 now names the owner and superuser exception. **Open:** separate owner (migrations) and runtime roles with minimal grants; compose and the GCP scripts still use one owner login (DEPLOYMENT.md, GCP known gaps) |
| CD-014 (GW-3) | Open | Refused calls (`DENIED`, `INVALID_ARGS`) are not rate-limited and each writes an audit row (68 rows under a 5/min limit). Needs a decision on audit volume per agent |
| CD-015 (IN-5) | Open | No `DELETE /v1/documents/{id}`; the privacy page still promises deletion |
| CD-016 (IN-6) | Open | No per-tenant upload quota or per-user upload rate limit; the ingest claim is one FIFO across tenants |
| CD-017 (WEB-3) | Partly fixed | DEPLOYMENT.md says the web app must sit behind one proxy that sets `X-Forwarded-For`. **Open:** Better Auth's `advanced.ipAddress` trusted-header config |
| CD-018 (WEB-4) | Fixed locally (phase-6) | `disabledPaths: ["/token"]` |
| CD-019 (WEB-5) | Fixed locally (phase-6) | `EMAIL_LOG_ONLY` refused on a public https origin |
| CD-020 (WEB-V1) | Fixed locally (phase-6) | Compose passes `RESEND_API_KEY` and `EMAIL_FROM` |
| CD-021 (OPS-7) | Fixed locally (phase-6) | Placeholder `BETTER_AUTH_SECRET` refused on a public https origin |
| CD-022 (GW-5, OPS-2) | Fixed locally (phase-6) | `ReadTimeout`/`WriteTimeout` 2 min, `MaxHeaderBytes` 64 KiB, 10 s read deadline on `/oauth/token` |
| CD-023 (OPS-3) | Fixed locally (phase-6) | Shutdown grace 40 s; `DeadlineExceeded` logged as a warning, exit 0. Stop grace period of at least 45 s documented |
| CD-024 (GW-6) | Fixed locally (phase-6) | Unknown `kid` triggers a single-flight JWKS refresh, at most every 30 s; known `kid` with a bad signature never refetches. 2 tests |
| CD-025 (GW-7) | Fixed locally (phase-6) | `AGENT_TOKEN_TTL` must be 1m..24h at startup. `config_test.go` |
| CD-026 (GW-V1) | Open | `RATE_LIMITED` refusals are audited one row each. Same decision as CD-014 |
| CD-027 (AP-4) | Fixed locally (phase-6) | Native uuid comparisons (was 1.1 ms seq scan against 0.006 ms index at 20,000 rows); non-uuid ids give not found or an empty list |
| CD-028 (AP-5) | Fixed locally (phase-6) | More secret key fragments masked; `INVALID_ARGS` rows keep schema keys plus `_dropped_keys`. Values still not inspected |
| CD-029 (AP-7) | Fixed locally (phase-6) | Migration 00070 adds the `finance-admin` directory row and updates `seed_sample_directory` |
| CD-030 (AP-6) | Documented | Audit and approvals pages are point-in-time: a row committing a few ms out of id order can be missed by the next page. The reviewer's 30 s mechanism was refuted |
| CD-031 (AP-V1) | Won't fix (by design) | An approved execution that returns `NOT_FOUND` stays `ALLOWED` with the tool error; `ERROR` is the gateway's own failure. The UI tags empty results since 7e99468 |
| CD-032 (IN-7) | Fixed locally (phase-6) | NUL stripped from text and PDF pages; 2 tests |
| CD-033 (IN-8) | Fixed locally (phase-6) | Seed transaction also updates `chunks.acl`; test |
| CD-034 (RA-4) | Fixed locally (phase-6) | `vector_norm(embedding) > 0` in the vector query (test fails with NaN without it); `writeJSON` marshals first, 500 on failure |
| CD-035 (RA-5) | Fixed locally (phase-6) | Startup refuses a non-hashing `EMBEDDING_MODEL` and a non-`english` `TEXT_SEARCH_CONFIG` |
| CD-036 (RA-6) | Fixed locally (phase-6) | `<passage n title>…</passage>` delimiters, forged tags escaped, question after passages; test |
| CD-037 (RA-V1) | Fixed locally (phase-6) | `refused_by` (`gate`/`model`) and reason (`no_evidence`, `model_declined`, `no_valid_citation`); three wordings in the Ask form |
| CD-038 (OPS-5) | Fixed locally (phase-6) | README: at-most-once wording; audit stores redacted arguments, not a hash |
| CD-039 (OPS-6) | Fixed locally (phase-6) | STATUS measured rows name their run |
| CD-040 (OPS-8) | Fixed locally (phase-6) | `.env` in the root `.gitignore` |
| CD-041 (OPS-9) | Fixed locally (phase-6) | CI on `phase-*`; `migrate reset` then `up` in the gateway job; `latency.py` fails over a 10 ms pipeline-overhead p95 budget. Not yet seen running on GitHub |

**Tests run for the fixes** (from the fixers' reports): gateway server 26 tests plus the upload, auth, config, pipeline, approvals and store packages, gofmt and vet clean; answer and retrieval 33 tests; ingest 30 + 29 tests, ruff and pyright clean; web `knowledge.test` 3/3 and eslint clean; `evals/tests/test_breakit.py` 3 passing.

**Next.** Open items in priority order: the role split (CD-013), revoke after decision commit (CD-005), document deletion or a corrected privacy page (CD-015), upload quotas and a fair claim (CD-016), audit volume from refused calls (CD-014, CD-026), Better Auth's trusted-proxy setting (CD-017).
