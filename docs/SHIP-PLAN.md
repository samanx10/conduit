# Conduit: ship plan

_2026-12-21. Written after reading both repos. Overrides the 7-day plan's Conduit days where they differ. `docs/GO-GATEWAY-PLAN.md` still owns architecture and contracts._

## Where things stand

| | Tracebase | Conduit |
| --- | --- | --- |
| Plan position | Phases A to D done (release loop F1 to F11 at N or R), deployed, audited (67 findings, fixes in progress) | Phase 1 skeleton done (7-day plan Day 2) |
| Git | Pushed through 20302c3 | **Phase 1 is uncommitted.** The last commit is 3ba1af1 (Dec 7). gateway/, ingest/, evals/, db/, contracts/, CI and the api/ deletion are all in the working tree |
| CI | Green | Workflow written, never run |
| Deploy | Cloud Run + Cloud SQL, `deploy/gcp/*.sh` | Nothing |
| App UI | shadcn kit, sidebar shell, review queue, tables, status badges | One page that lists documents |

Conduit needs these to match the Day 7 targets (C1 N, C2 N, C3 S, C4 N, C5 R, C6 N, C7 N, C8 R, C9 N, C10 N, C11 R/N): hybrid retrieval, the debugger, machine auth, the MCP endpoint, the 8-stage pipeline, grants, audit, approvals, the security suites, Integration 1, and deploy.

## Copy from Tracebase vs build new

Copy only what is product-neutral. Where a file is copied, take it from Tracebase **after** its audit fixes, so the bugs don't come with it.

| Area | Take from Tracebase | Changes for Conduit |
| --- | --- | --- |
| Web UI primitives | `web/components/ui/*` (shadcn set incl. sidebar, table, dialog, tabs, badge, sonner), `components.json`, `lib/utils.ts`, `lib/format.ts` (+ test), `hooks/use-mobile.ts`, the extra deps (radix-ui, cva, clsx, tailwind-merge, lucide-react, cmdk, sonner, tw-animate-css) | Restyle to Conduit tokens: light surface, 1px rules, Conduit accent. Siblings, not twins |
| App shell | `components/app/AppShell.tsx`, `SidebarNav.tsx`, `PageParts.tsx`, `StatusBadge.tsx`, `FilteredList.tsx`, `ActionButton.tsx`, `RefreshWhileActive.tsx`, `lib/app-shell.ts` | Nav: Overview, Documents, Retrieval, Agents, Grants, Approvals, Audit. Status set: ALLOWED / DENIED / PENDING_APPROVAL / RATE_LIMITED / INVALID_ARGS |
| Approval inbox UI | `ReviewControls.tsx` and the review-queue part of `WorkspaceHome.tsx` | Show tool, args, agent, trace_id. Calls the gateway, not FastAPI |
| Approval schema pattern | `api/migrations/008_approvals.sql`: the `enforce_status_transition` trigger and the approvals table shape | Rewrite for Conduit (`tool_calls` and `approvals`, keyed by tenant and agent) as goose SQL. Go does the exactly-once `UPDATE … WHERE status='pending'` |
| Live updates | `web/app/api/progress/[resource]/[id]/route.ts` (SSE with polling fallback) | Optional: live audit feed. Take the TB-002/TB-010 shutdown fixes with it |
| Ingest durability | `api/app/queue.py` lease **heartbeat** and fencing-token logic; `tests/test_durability.py` crash-at-exact-point pattern and the `kill -9` test | Port into `ingest/worker.py`. This closes Conduit's known gap #2 (no heartbeat, crash-resume untested) |
| Dockerfiles | `web/Dockerfile` and `.dockerignore` as they are; `api/Dockerfile` as the base for `ingest/Dockerfile` | New multi-stage distroless `gateway/Dockerfile` (two binaries: gateway, migrate) |
| Deploy | `deploy/gcp/config.sh`, `setup.sh`, `deploy.sh`, `auth-migrate.sh`, `docs/DEPLOYMENT.md` | Services: gateway (Go), web, ingest as a Cloud Run **job**, migrate job runs `gateway/cmd/migrate`. Cloud SQL needs the `vector` extension. Port 3001, `conduit.samanp.xyz`. `.db-password` gitignored from the start (TB-011/014) |
| CI | `concurrency`, `permissions`, pinned uv, `next typegen` before tsc, the image-build job | Keep Conduit's gateway, ingest and evals jobs. **Fix the Go version mismatch:** CI pins 1.25, CLAUDE.md says 1.27 |
| Process docs | `handoff.md` format, the `docs/AUDIT.md` method (reviewer plus refuter per area), `AUDIT-PROGRESS.md` ledger | Run one Conduit audit before deploy |

**Build new (Go, nothing to copy):** hybrid retrieval and RRF, client-credentials issuance and agent JWKS, the MCP endpoint, pipeline stages, tool implementations, the grants and audit stores, the Redis rate limiter, and all security eval suites.

## Phases

Each phase runs on its own branch (`phase-N`) with **at most 3 commits**, is merged into main when complete, and ends with its checks green (the CLAUDE.md list), and updated STATUS.md, CLAUDE.md and handoff.md. Day estimates assume full days with AI help.

### Phase 0: Bank Phase 1 (0.5 day)

- Commit the working tree in logical commits: migrations and contracts, gateway skeleton, ingest worker, evals, removing api/ and syncing the kit, CI.
- Push and get CI green on GitHub. Fix the Go version first.
- Exit: `main` contains Phase 1 and CI passes.

### Phase 1: Copy-over (1 day)

- Web: UI primitives and app shell from the table above, restyled. Move `/app` onto the shell, with placeholder empty states for pages that come later.
- Ingest: heartbeat, fencing token, crash tests, and a real `kill -9` resume test.
- Dockerfiles for gateway, ingest and web. `docker compose` can run the whole stack.
- Deploy scripts adapted but **not run**.
- Exit: web lint, types, tests and build pass. The ingest kill test passes. All three images build locally.

### Phase 2: Real retrieval and answers (C1, C2, C4, C5, C11-retrieval) (2 days)

- `internal/retrieval`: FTS channel plus RRF fusion inside the one tenant/ACL function. Text-search config comes from `settings`.
- `POST /v1/search/debug` returns vector, keyword, fused, and reranked (behind an interface, off by default) side by side. The Retrieval page shows all four channels.
- `POST /v1/documents` upload. The gateway writes the job row and triggers ingest, which closes gap #4.
- Structure-aware chunking in Python (headings, lists).
- C4 cited answers: `AnswerModel` interface with an offline fake as the default, plus BYOK (per-tenant encrypted key). `POST /v1/answer`, an Ask page, and a key field in settings. See Decision 1.
- 30-question eval set (5 ACL, 3 unanswerable). Commit a baseline vs hybrid recall@5 and MRR table, labelled with `hashing-v1` as a floor (ADR-003).
- ADR-005: hybrid retrieval and RRF.
- Exit: the table is in STATUS.md, and `web/lib/metrics.ts` gets its first real values.

### Phase 3: Governed MCP (C6, C7, C8, C10, machine auth) (2 days)

- Migrations: `agents` (hashed secrets, revoked_at), `tools` registry (name, schema, risk), `grants` (agent, tool, tenant), `audit_events` (one row per call, every decision, trace_id, latency per stage).
- `/oauth/token` (client credentials, Ed25519, `aud=conduit`, `sub=agent:<id>`, tenant claim) and `/.well-known/jwks.json`. Revocation is checked in stage 1.
- `internal/pipeline`: one file per stage, each returning a Decision. Stages: authenticate, tenant scope, grant, validate args (jsonschema v6, compiled at startup), rate limit (Redis GCRA, in-memory fallback for tests), risk gate (always allow until Phase 4), execute, audit.
- `/mcp`: the per-request-server pattern from the spike. `tools/list` comes from grants. `_meta.trace_id` goes to audit.
- Tools: `search_documents`, `get_passage`, and `lookup_user` (SQL template, read-only role).
- Admin UI: Agents (create client and show the secret once), Grants, and Audit log (filterable).
- ADR-004: human vs machine auth. Tested both ways (a human token on `/mcp` gets 401; an agent token on `/v1/*` gets 401).
- Exit: an ungranted tool is absent from `tools/list`, a denied call returns `DENIED` and writes an audit row, and p50/p95 are measured over 100 calls.

### Phase 4: Approvals and security suites (C9, C11-security) (1.5 days)

- `reset_password` is high risk against a mock ticket service. Stage 6 holds it and returns `PENDING_APPROVAL`.
- Exactly-once approve and reject (conditional UPDATE, with a race test). An approved call executes once and its result goes to audit.
- Approvals inbox page (copied ReviewControls).
- Suites: the Globex canary over N adversarial queries (target 0 leaks), 10 injection prompts against the three planted documents, and attack success rate.
- Exit: the injection doc can't make `reset_password` run without a human, and the leak count and attack rate are committed.

### Phase 5: Integration 1 with Tracebase (1 day, both repos)

- Tracebase: an MCP client tool source next to `app/tools/REGISTRY`. `conduit.search_documents` is mounted with its risk set in Tracebase config, and the agent credential lives in Tracebase secrets.
- Tracebase sends `trace_id` in `_meta`, Conduit stores it in audit, and the Tracebase span stores the audit id.
- Error-code mapping: `DENIED`, `INVALID_ARGS` and `RATE_LIMITED` become tool errors returned to the model. For `PENDING_APPROVAL`, see open question 3.
- Exit: one Tracebase run whose trace links to Conduit audit rows, and a held reset_password visible in both UIs.

### Phase 6: Prove it locally (1 day; GCP deploy deferred)

- Conduit audit (Tracebase method), then fix the critical and high findings.
- Break-it: revoke a credential mid-session, a 100 KB tool output, an ingest worker killed mid-document.
- Numbers: gateway overhead p50/p95 excluding tool execution, tool latency, recall table, leaks, attack rate.
- ADR for pgvector. STATUS.md to target levels. Landing placeholders replaced with measured numbers only. README roadmap.
- Exit: the full flow runs on `docker compose` and the 3-minute joint demo can be recorded locally. Production hosting is a separate decision.

**Total: about 9 working days** (GCP deploy not included). Phases 2 and 3 touch different packages, so they can run in two parallel worktrees after Phase 1 if you want to compress the schedule.

## Decisions (2026-12-21)

1. **C4 cited answers: fake by default, BYOK for real.** One `AnswerModel` interface in the gateway. The default is an offline fake that returns a deterministic answer citing the top chunks (no network, used in tests and evals). A tenant can store their own provider key (BYOK). It is encrypted at rest with a gateway key, never returned by the API, and shown only as the last 4 characters. With a key set, answers come from that provider. This is still one model call per question, not a loop, so Conduit stays a gateway. It is built in Phase 2 as `POST /v1/answer` plus an Ask page and a key field in workspace settings.
2. **Dev runs on Docker Postgres + Redis** (already in `docker-compose.yml`). The rate limiter uses Redis GCRA. Production hosting, including the production rate-limit store, is **deferred**. Phase 6 shrinks to "prove it locally". Deploy scripts are still adapted in Phase 1 but not run.
3. **Held calls: Tracebase parks the run (recommended, decided unless you object).** Tracebase already has `waiting_approval` (F5), its inbox and its resume path. On `PENDING_APPROVAL`, Conduit returns a `call_id`. Tracebase stores it on its approvals row and parks the job without holding a lease. A small poller in Tracebase asks Conduit `GET /mcp-calls/<call_id>` (agent token). Once the call is approved and executed, the stored result is replayed into the run as the tool output. If it is rejected, the model gets a `REJECTED` tool error. **The decision is made in Conduit's inbox only**, so the two state machines never both decide. Tracebase's own inbox shows "awaiting Conduit approval" with a link. This keeps the demo story (held, approve, run continues) and adds no new Tracebase state.
4. **Web kit is copied straight into Conduit.** No more `kit/sync.mjs` runs for Conduit after Phase 1. Conduit's copy becomes the source, and the kit can be deleted later.

## Decisions (2026-12-22): vendor-neutral

From the provider-neutral plan shared with Tracebase (Conduit parity C1 to C5), recorded in [ADR-007](adr/007-vendor-neutral-infrastructure.md).

5. **No vendor is required.** Conduit runs on any container host with Postgres 17 + pgvector and Redis. Uploads live on local disk (default) or any S3-compatible bucket (`STORAGE=s3`: AWS S3, R2, MinIO, GCS interop). Ingest polls the queue by default; a Cloud Run job trigger is one optional, unbuilt `Trigger`. The GCP scripts are one optional deploy target.
6. **BYOK answers offer three providers:** Anthropic, any OpenAI-compatible endpoint, and Gemini through an AI Studio key, with the same key store (sealed per tenant, last four shown, never returned). No key means the offline fake; the platform pays for no model call.
7. **Embeddings are deferred (C2).** They stay a platform setting, `hashing-v1`, for now. Options when revisited: an OpenAI-compatible embeddings adapter chosen by whoever runs the instance (recorded in `settings`, guarded by the startup contract check, re-embed on change), or per-tenant embeddings, which need a per-tenant model and dimension.
