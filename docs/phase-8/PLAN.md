> Copied into the repo on 2026-12-24 from the Phase 8 planning folder. File names here: `AUDIT-2.md` is [AUDIT.md](AUDIT.md), `PHASE-8-PLAN.md` is this file. What shipped and what was deferred: [LEFTOVERS.md](LEFTOVERS.md) and [../AUDIT-PROGRESS.md](../AUDIT-PROGRESS.md#phase-8-audit).

# Phase 8 plan: from demo to self-serve product (Conduit + Tracebase)

Date: 2026-12-23. Inputs: `AUDIT-2.md` (173 kept findings, 1 refuted), `EMBEDDINGS-RESEARCH.md` (embedding decision), `LEFTOVERS.md` (documented blockers).
Repos: `C:/tmp/ng-audit/conduit` (head `a25d159`, latest migration `00100`) and `C:/tmp/ng-audit/tracebase` (head `c0d23e6`, latest migration `011`).

## 0. Goal

A busy person must be able to go from sign-up to a governed, observable agent in minutes, with no terminal:
- **Conduit**: one click loads a sample corpus. Creating an agent from a preset gives it grants and a client-ready config that doesn't expire after 10 minutes. Held calls notify a second person, who is a real teammate with a role. Every admin change is audited. Retrieval is semantic.
- **Tracebase**: create your own agent from a template, with input and output not tied to IT triage. Try a version, build a case suite in bulk, find old runs, cancel runs. Evals survive provider hiccups and can be driven from CI with an API token.
- **Together**: "Connect Tracebase" takes one paste. Cancelling a run withdraws its Conduit hold. Approvers can open the run that asked.

Out of scope for Phase 8: hosting and deployment (Cloud Run, GCP scripts, IAM DB auth, workload identity), live calls to paid providers (all provider adapters tested against httptest or local fakes), legal and privacy review, the demo video, and a shared UI-kit package.

## 1. Assumptions (made by the lead, stated so they can be overturned)

**Identity and roles**
- A1. A **workspace** is a Better Auth **organization** in each product's web database (Better Auth organization plugin, tables created by `auth migrate`). `workspaceId` on the user row is migrated to "active organization id". The JWT claim `tenant` (Conduit) / workspace claim (Tracebase) keeps its current value, so existing gateway and API data needs no change.
- A2. Roles are **owner / admin / member** in both products. There is one owner per workspace (transferable). Demo users keep `role=demo` (read-only).
- A3. Conduit permissions: members can read everything, upload documents, Ask and Retrieve. **admin+** can manage agents, grants, tools, the model key, notification channels, approval policies, API keys and members, delete documents, and **approve/reject**. Only the **owner** can delete the workspace or transfer ownership. By default a person **cannot approve a call made by an agent they created**, unless they are the workspace's only admin. A workspace setting can relax this.
- A4. Tracebase permissions: members can run, create agents, versions and cases, start evals and set personal keys. **admin+** can manage workspace model keys, the Conduit connection, spend cap, webhooks, API tokens and members. By default admin+ can also promote and roll back (per-project toggle "members may promote", default off).
- A5. **Groups for document ACLs = Better Auth organization teams.** The JWT gets a `groups` claim with team slugs (≤ 20). Agents get `agents.groups` in Conduit.
- A6. Invites go by email link through the existing `sendEmail` (Resend). `EMAIL_LOG_ONLY` in dev prints the link.

**Getting started**
- A7. Conduit **agent presets** (server-defined, `GET /v1/presets`):
  - `knowledge-reader`: search_documents, get_passage
  - `support-triage`: + lookup_user
  - `helpdesk-with-approval`: + reset_password (held for approval)
  - `tracebase`: search_documents, get_passage, reset_password (what Tracebase's Conduit sample needs)
  - `custom`: a checkbox list from `/v1/tools` with risk badges
  The name defaults to the preset slug, with a numeric suffix if it is taken.
- A8. Tracebase **agent templates**: IT triage (local tools, triage output); IT triage via Conduit; Docs Q&A via Conduit (free-text output, `conduit.search_documents`); JSON extractor (JSON Schema output); Blank. Each template carries a prompt, tools, output preset, `sample_input` and optional starter cases.
- A9. The **sample corpus** stays where it is (`conduit/ingest/corpus/acme`). Loading it into a tenant is a `sample_load` ingest job that the worker expands into normal document+job rows. No corpus copy goes into the gateway image. The sample directory (`directory_users`, `mock_accounts`) is seeded **only** by sample load, or by an explicit "add sample people" toggle on the helpdesk/tracebase presets. Rows are tagged `is_sample`.
- A10. **MCP client configs**. For clients that can't do client_credentials, Conduit issues an opt-in, per-agent, long-lived **MCP key** (`cak_<id>_<secret>`): hashed, default expiry 90 days, revocable, shown once, accepted **only** on `/mcp`, and checked against agent revocation on every request (ADR-010). Snippets (verify exact syntax against each client's current docs when implementing):
  - Claude Code: `claude mcp add --transport http conduit <GATEWAY_PUBLIC_URL>/mcp --header "Authorization: Bearer $CONDUIT_MCP_KEY"`
  - Cursor `.cursor/mcp.json`: `{"mcpServers":{"conduit":{"url":"<url>/mcp","headers":{"Authorization":"Bearer ${env:CONDUIT_MCP_KEY}"}}}}`
  - Claude Desktop: a stdio bridge such as `npx -y mcp-remote <url>/mcp --header "Authorization:Bearer ${CONDUIT_MCP_KEY}"`, with an env block
  - Tracebase: a connection string (A11)
  - curl in bash and PowerShell: the client_credentials exchange
  RFC 9728/8414 metadata is also served, for clients that support client_credentials.
- A11. **Connection string** (Conduit to Tracebase): `conduit-connect:v1:<base64url(JSON{gateway_url, web_url, client_id, client_secret})>`. The deep link `<TRACEBASE_WEB>/app/settings#conduit=<same string>` keeps the secret in the URL fragment only (never sent to a server). Tracebase parses it client-side and fills the form.
- A12. **Notifications**. Conduit channels: `webhook` (generic JSON, HMAC-SHA256 header `X-Conduit-Signature`), `slack` (incoming-webhook formatter) and `email` (recipient list stored on the channel; the UI pre-fills it with the workspace's admins at creation, sent via Resend HTTP from the gateway, `EMAIL_LOG_ONLY` honoured). Events: `call.held`, `call.decided`, `call.expired`, `call.withdrawn`. Tracebase: per-project webhooks with events `eval.finished`, `approval.requested`, `run.failed`. Tracebase email is deferred.
- A13. **Embeddings**: per `EMBEDDINGS-RESEARCH.md` §3. The local `embedder` sidecar runs `MongoDB/mdbr-leaf-ir` int8 ONNX at 768 dims, with hashing-v1 kept as space 0. If the embedder fails, search degrades to keyword-only and never fails. BYOK OpenAI-compatible and Gemini spaces are per tenant. Fallback model: arctic-embed-s / bge-small.
- A14. Tracebase **generic I/O**: run input is a string or object (`ticket` kept as an alias). Output contract presets: `triage` (default, current TriageResult), `text` (any non-empty text), `json` (JSON Schema). Case expectations become JSON-path checks, with the triage category as one preset. LLM-judge scoring is deferred.
- A15. No paid provider calls anywhere in tests or CI. "Test key" endpoints exist, but their tests use httptest.
- A16. Retention defaults: Conduit audit keeps everything (retention unset). Tracebase runs keep everything (`RUN_RETENTION_DAYS` unset). Both are opt-in.

## 2. Working method

### 2.1 Worktrees and branches
- One git worktree per workstream: `C:/tmp/ng-audit/wt/<repo>-w<N>`, branch `phase-8/w<N>-<slug>`, from the current head of each repo. XW-LINK (W9) has a worktree in **both** repos.
- Following the user's feature-commit rule: one commit per feature item (Conventional Commits, no AI co-author trailer), grouped on the workstream branch, so each branch is a reviewable stack.
- Each workstream runs its repo's full checks before handing back:
  - Conduit: `go test ./...` and `go vet` (gateway), `uv run pytest` (ingest, evals/tests where touched), web `pnpm lint && pnpm exec tsc --noEmit && pnpm test && pnpm build`.
  - Tracebase: api `uv run pytest`, `uv run ruff check`, `uv run pyright`; web lint, tsc, test, build.

### 2.2 Files only the lead edits (at merge time)
`README.md`, `STATUS.md`, `PRODUCT.md`, `handoff.md`, `docs/AUDIT-PROGRESS.md`, `docs/DEVELOPMENT.md`, `docs/DEPLOYMENT.md`, `.env.example`, `docker-compose.yml` (Tracebase), and `deploy/gcp/**`, in both repos.
**Exception:** W5 owns Conduit's `docker-compose.yml`, because it adds the `embedder` service. Other Conduit workstreams list the compose env lines they need, and the lead applies them.
Each workstream commits `docs/merge-notes/phase-8-w<N>.md` in its repo. It lists: STATUS rows to change, README/DEVELOPMENT/DEPLOYMENT text, new env vars with defaults, compose lines, slot wiring still to do, and known gaps. The lead applies it and deletes the note in the merge commit.

### 2.3 Patterns that keep overlap small
- **New routes go in new files.** Conduit: `routes_<area>.go` with its own `register<Area>(mux)`; the lead adds the single call in `server.go`. Tracebase: a new `APIRouter` module; the lead adds one `include_router` line in `server.py`.
- **Slot components.** When a page owned by one workstream needs UI from another, the provider builds a self-contained component (for example `RunControls`) and the page owner leaves a marked slot (`{/* slot: W7 RunControls */}`). Whichever branch merges second wires it. The lead checks every slot at the end.
- **Settings pages are compositions.** In both products, Settings renders a list of section components from `components/app/settings/`. A workstream adds its section file, and the import line is wired at merge.
- **Config.** `config.go` (Conduit) and `config.py` (Tracebase) are append-only for workstreams: add a sub-struct or a field block in your own clearly marked hunk, with validation in your own function. The lead resolves textual conflicts.
- **Tolerant reads across workstreams.** Code that reads a column another workstream adds must default safely when the column is absent from the row (Tracebase `dict.get`), so branches test independently.
- **Demo lock.** W1 (Conduit) and W8 (Tracebase, existing `is_demo`) provide the helper. Every workstream disables its own write controls for demo users (CUX-07 acceptance applies to all).

### 2.4 Migrations

| Repo | Number | Workstream | Content |
| --- | --- | --- | --- |
| Conduit | `00110_workspace_access.sql` | W1 | `workspace_settings`, `admin_api_keys`, `admin_events` (append-only trigger + runtime grants) |
| Conduit | `00120_agent_lifecycle.sql` | W2 | agents: `description`, `groups text[]`, `last_token_at`, `last_call_at`, `secret_hash_alg`, `prev_secret_hash` + `prev_secret_expires_at`; `agent_mcp_keys`; `directory_users/mock_accounts.is_sample` |
| Conduit | `00125_tenant_tools.sql` | W2 | `tools.tenant_id` (NULL = built-in), `kind` (builtin/http), `http_config jsonb`, sealed headers; unique (tenant_id, name) |
| Conduit | `00130_approval_lifecycle.sql` | W3 | tool_calls states `executing`, `execution_unknown`, `withdrawn` (trigger update); `decided_by_name/email`, `trace_url`, `caller jsonb`; audit decisions `EXPIRED`, `WITHDRAWN` |
| Conduit | `00140_oversight.sql` | W3 | `approval_policies`, `notification_channels`, `notification_outbox`, refusal sample ring on `audit_refusal_counts`, `audit_prunes`, `workspace_settings.audit_retention_days` (column on W1's table) |
| Conduit | `00141_audit_indexes.sql` | W3 | `-- +goose NO TRANSACTION`, `CREATE INDEX CONCURRENTLY` on audit_events (agent, decision, tool) |
| Conduit | `00150_documents_ops.sql` | W4 | `documents.content_sha256` + unique partial index, job kinds `sample_load` and `reingest`, `ingest_jobs.timeout_at` if needed |
| Conduit | `00200_embedding_spaces.sql` | W5 | per EMBEDDINGS-RESEARCH §4.2 |
| Conduit | `00210_drop_chunks_embedding.sql` | W5 | **only** after parity tests pass; else deferred |
| Tracebase | `012_agent_authoring.sql` | W6 | agents: `archived_at`, `sample_input jsonb`, `release_policy jsonb`; versions: `output_schema jsonb`; runs: `playground bool`, `idempotency_key`; eval_runs: `idempotency_key`; unique partial indexes |
| Tracebase | `013_case_authoring.sql` | W6 | cases: `expectations jsonb`, `source` (run/import/manual), nullable `run_id`, `updated_at` |
| Tracebase | `014_run_control.sql` | W7 | runs and eval_runs `cancel_requested_at`; eval status `cancelled`; `jobs.project_id` (backfilled) + fair-claim index; runs list index `(project_id, created_at DESC) WHERE eval_id IS NULL` |
| Tracebase | `015_notifications.sql` | W7 | `webhook_endpoints`, `notification_outbox`, `project_settings` (run retention, queue caps) |
| Tracebase | `016_api_tokens.sql` | W8 | `api_tokens`, `settings_events` (append-only) |
| Tracebase | `017` | W8 | reserved |
| Tracebase | `018_conduit_link.sql` | W9 | conduit_connections: nullable `agent_id` (unique with project), `last_checked_at`, `last_error`; approvals: `withdraw_state`, `withdraw_error`; decision value `rejected` |

**Ordering rule.** Conduit's goose refuses a lower-numbered migration that arrives after a higher one was applied. Conduit branches therefore **merge in migration order** (W1, W2, W3, W4, W5). A branch that is ready early waits or is merged with dev databases reset. Tracebase's migrator applies any unapplied file in sorted order, so its branches can merge in any order. Each workstream must also extend the runtime-role grants test (`TestRuntimeGrantsCoverEveryRelation` in Conduit) for every new relation.

### 2.5 Merge order
1. **W1 slice A** (Conduit, early, within the first day): `requireRole`, new claims parsing, `00110`, the `adminlog.Record` helper, and the demo-lock helper. Every other Conduit branch rebases on it. The route-gating edits touch every registration line, so they go first to avoid conflicts.
2. **W8 slice A** (Tracebase, early): the auth hardening port (XDX-17) and `require_role` plus the role claim, because other Tracebase branches gate on them.
3. Conduit: W1 (rest), W2, W3, W4, W5.
4. Tracebase: W7, then W6 (W6 calls `quotas.py` and places W7 slots), then W8 (rest), then W9 last (it touches small hunks in W6/W7 files and needs Conduit W2/W3 for withdraw, connection strings and risk meta).
5. The lead's final pass: wire slots, apply merge notes, update STATUS/README/handoff, run the full checks in both repos and the joint stack test (W9).

## 3. Shared contracts (agree before coding)

**K1. Conduit human JWT claims (W1).** `sub`, `tenant`, `role` (`owner|admin|member|demo`), `groups` (string[] ≤ 20, slugs), `name`, `email`. Gateway `auth.Principal` gains `Role`, `Groups`, `Name`, `Email`. Middleware: `requireRole(auth.RoleAdmin)` and similar; `requireMember` becomes `requireRole(RoleMember)`, which still refuses demo on writes. Admin API keys (`cdk_`) resolve to a Principal with `Kind=apikey`, a role from scope (read=member read-only, write=member, admin=admin) and `Subject=apikey:<id>`.

**K2. Conduit admin events (W1 table and helper, every workstream writes).** `adminlog.Record(ctx, tx, adminlog.Event{Tenant, Actor, ActorName, Action, TargetType, TargetID, Detail map})`, written in the same transaction as the change. Actions: `agent.create|revoke|rotate|rename|groups`, `agent.mcp_key.create|revoke`, `grant.add|remove|batch`, `tool.create|update|disable`, `model_key.set|clear`, `document.delete|acl`, `member.invite|role|remove`, `apikey.create|revoke`, `policy.set`, `channel.create|delete`, `workspace.rename|delete`. W3 builds the read API and the UI.

**K3. Conduit MCP additions.** W3 adds the system tool `withdraw_call {call_id: uuid, reason?: string≤500}`. Only the calling agent's own call; pending goes to `withdrawn`, with an audit row (stage `approval`, actor `agent:<id>`). Idempotent: an already terminal call returns its status. Unknown id gives `NOT_FOUND`. The request `_meta` accepts `trace_id`, `trace_url` (http(s), ≤ 2048 characters), `caller` (`{product, agent, version}`, ≤ 1 KiB) and `idempotency_key` (≤ 200). W2 adds tool `_meta`: `conduit/risk: low|high` and `conduit/approval: required|none`, plus `DestructiveHint` on high risk and `retry_after_ms` on RATE_LIMITED. W9 publishes golden fixtures for all of these.

**K4. Conduit presets and connect payload (W2).** `POST /v1/agents {name?, preset?, grants?: string[], groups?: string[], description?}` returns `{agent, client_secret, grants, connect: {gateway_url, mcp_url, token_url, web_url, connection_string, snippets: {claude_code, cursor, claude_desktop, curl_bash, curl_pwsh}}}`. Also `GET /.well-known/conduit` returns `{web_url, mcp_url, token_url, version}`.

**K5. Tracebase run and version API (W6 owns the API, W7 the runtime).**
- `POST /agents/{id}/runs {input: string|object, ticket?: string (alias), version_id?: string}` with optional header `Idempotency-Key`. A run on a non-live version is `playground=true`.
- VersionFields gains `output_schema: {preset: "triage"|"text"|"json", schema?: object}`. It is absent for triage (hash unchanged for existing versions). When present it goes into content_hash, and the old formula stays in equivalent_hashes.
- Case `expectations: {checks: [{path: "$.category", op: "equals"|"contains"|"one_of"|"exists", value?}], must_call?: string[], must_not_call?: string[]}`. A legacy `expected_category` maps to one equals check.
- W7 provides `runtime/output.py: parse_output(version, text) -> OutputResult(ok, value, error_code)` and `runtime/expectations.py: score(expectations, value, tool_calls)`, defaulting to triage when `output_schema` is missing.

**K6. Tracebase quotas (W7).** `app/quotas.py: async def check_run_quota(conn, scope, kind: "run"|"eval")` raises `HTTPException(429, code=quota_exceeded, retry_after)`. W6 calls it in start_run and start_eval.

**K7. Tracebase slots.** W7: `components/app/RunControls.tsx`, `EvalControls.tsx`, `settings/Webhooks.tsx`, actions in `app/app/run-control-actions.ts`. W8: `settings/Members.tsx`, `ApiTokens.tsx`, `Project.tsx`, `<Toaster/>` in AppShell, `CommandPalette.tsx`. W9: `components/app/conduit/HoldPanel.tsx`, `settings/ConduitConnection.tsx`, `app/app/conduit-actions.ts`. W6 owns the pages that host them.

**K8. Safe HTTP transport (W8).** `app/net.py: safe_async_client(allow_private: bool, timeout) -> httpx.AsyncClient`, which validates every connected peer address (non-global refused unless allowed) and turns redirects off. W8 wires it into the model clients; W9 wires ConduitClient.

---

## 4. Workstreams

Items are ordered by value inside each workstream. "P1" is the must-ship core; "P2" should ship; "P3" ships if time allows, otherwise it moves to LEFTOVERS.

### W1. CW-FOUNDATION: workspaces, roles, shell and gateway ops (Conduit)

**Goal:** real multi-person workspaces with roles, groups and API keys; a shell that never dead-ends; and a gateway that can be operated (ids, readiness, pool, recover, strict config).

**Findings:** CPR-01, CUX-06, CBE-09, CPR-11 (groups claim), CBE-19 (claim), CPR-15, CUX-20, CPR-17, CUX-07 (helper + banner + AppShell/Overview/Settings), CUX-08, CUX-21, CUX-25, CUX-26 (product.ts, onboarding/actions comments), CUX-27 (Overview copy), CBE-07 (table + helper), CBE-11, CBE-12, CBE-13, CBE-22, CBE-24, XDX-24 (Conduit copy: tenant → workspace).

**Items**
1. P1 slice A (merge first): K1 claims, `requireRole`, every route's registration switched to the role table in A3, `00110`, `adminlog.Record` (K2), `DemoLock` component and `useWorkspace()` context in `app/app/layout.tsx`.
2. P1 Organizations: enable the Better Auth organization plugin (owner/admin/member, teams). Onboarding creates an org; existing users are migrated (a script creates an org per existing `workspaceId`, same id). JWT `definePayload` reads the active membership (tenant, role, groups, name, email). Workspace switcher in the sidebar footer.
3. P1 Settings → Members: invite by email (role picker), pending invites, change role, remove, transfer ownership (owner). Settings → Groups: create teams and assign members (feeds ACL).
4. P1 Shell: `app/app/error.tsx` and `loading.tsx` in the shell; header with page title/breadcrumb, a persistent demo banner with "Create your workspace", an approvals bell slot (W3 PendingBadge), Toaster mounted; ApiProblem split by status with a Retry button and dev-only hints; Settings uses ApiProblem.
5. P1 Overview "Get set up" checklist from live data (docs ready, agent exists, has a grant, first audit event with live polling, first decision), plus tiles for agents active, 24 h calls by decision and the latest 5 audit rows. Plain copy.
6. P2 Settings → Workspace: inline rename, copy tenant id, usage meter (`GET /v1/workspace/usage`: documents, bytes, agents vs caps, uploads this hour), owner-only Delete workspace (revokes agents, queues document deletes through the outbox, marks `workspace_settings.closed_at`; closed tenants get 403 on every route).
7. P2 Admin API keys (`cdk_`): table, create/list/revoke `/v1/settings/api-keys`, accepted by requireHuman as K1, refused on `/mcp`, last_used_at throttled, Settings section with copy-once display and curl examples.
8. P2 Gateway ops: request-id middleware (X-Request-Id in/out, slog ctx, tenant/agent/trace on `/mcp`), recover middleware plus a pipeline recover that still audits, `/livez` `/readyz` `/healthz`=readyz (DB, Redis PING cached 2 s, JWKS loaded, embedder status hook for W5), pgx pool config (`DB_MAX_CONNS`=20, idle, health check, AfterConnect statement_timeout 5 s, lock_timeout 2 s, per-handler overrides), strict config when `CONDUIT_DEV` is unset (fail fast listing every missing var), and a redacted config summary at startup.
9. P3 `/metrics` Prometheus (decision counter by code/stage, stage latency histogram, Redis/DB error counters) and OpenTelemetry behind `OTEL_EXPORTER_OTLP_ENDPOINT` (otelhttp, pgx tracer, a span per stage).

**Owns (Conduit):** `web/lib/{auth.ts, auth-policy.ts, session.ts, api.ts, app-shell.ts, product.ts}`, `web/app/onboarding/actions.ts`, `web/app/app/{layout.tsx, error.tsx, loading.tsx, page.tsx, actions.ts}`, `web/app/app/settings/**`, `web/components/app/{AppShell.tsx, SidebarNav.tsx, WorkspaceGate.tsx, PageParts.tsx, DemoLock.tsx(new), WorkspaceSwitcher.tsx(new)}`, `web/components/app/governance/ApiProblem.tsx`, `web/components/app/pages/{OverviewPage.tsx, SettingsPage.tsx}`, `web/components/app/settings/{Members,Groups,Workspace,ApiKeys}.tsx` (new), `gateway/internal/server/server.go`, `gateway/internal/server/routes_workspace.go` (new), `gateway/internal/auth/{human.go, apikey.go(new), principal.go}`, `gateway/internal/adminlog/**` (new), `gateway/internal/store/{store.go, workspace.go(new)}`, `gateway/internal/obs/**` (new, request id, metrics), `gateway/internal/pipeline/pipeline.go` (recover only), `gateway/internal/config/config.go` (shared append), `db/migrations/00110_*`.
**Migrations:** 00110.
**Acceptance:** a second user invited by email joins with role member and sees the workspace; a member gets 403 `FORBIDDEN_ROLE` on approve, grants and model key, with UI controls disabled and explained; an agent's creator can't approve its call while another admin exists; groups appear in the JWT and in `/me`; a demo user sees disabled controls with a sign-up link and the gateway still 403s; any thrown page error renders inside the shell; Overview checklist steps tick from real data; `/readyz` reports Redis down as 503 with JSON detail; a missing `REDIS_URL` without `CONDUIT_DEV` fails startup listing every missing var; every response carries `X-Request-Id`, and the log line has the same id.
**Tests:** Go: requireRole matrix (every `/v1` route × role, generated from the mux, so a new unlisted route fails), API-key principal accept/refuse on `/mcp`, self-approval guard (shared with W3), recover middleware writes the audit row, readyz with Redis down, config fail-fast, pool settings applied (`SHOW statement_timeout`). Web: auth-policy role tests, claim payload tests, ApiProblem status mapping tests. Black-box eval: invite flow through the web API (dev email log).

### W2. CW-AGENTS: agent onboarding, MCP connection and tools (Conduit)

**Goal:** a usable, connected agent in one screen. It has presets, grants in the same request, a secret you can't lose by accident, configs for every common client that keep working, test connection, rotation, last-seen data, and the first custom-tool type.

**Findings:** CUX-03, CPR-05, CBE-05, CBE-02, CUX-02, CPR-04, CUX-04, CUX-16, CPR-24, CUX-15, CPR-06, CBE-16, XDX-11, CUX-24, CPR-10, CUX-13, CPR-23, CUX-14, CPR-16, CBE-21, CBE-15, CBE-17, CBE-23, XDX-03, XDX-01 (Conduit side), XDX-12 (Conduit side), XDX-23 (Conduit side), CUX-27 (Agents/Grants copy), CPR-02/CBE-06 (http tool MVP).

**Items**
1. P1 Presets and one-shot create (K4): `GET /v1/presets`; `POST /v1/agents` with preset/grants/groups in one transaction; `PUT /v1/agents/{id}/grants`; `POST /v1/grants/batch`; admin events. UI: preset cards, a custom checklist with risk badges, name defaulted.
2. P1 Secret dialog: a modal with an "I've saved it" acknowledgement, CopyButton on the raw secret, "Download .env", beforeunload guard, and connect tabs (Claude Code, Cursor, Claude Desktop, Tracebase, curl bash/PowerShell) built from `connect.snippets`; TTL explained.
3. P1 MCP auth: `/.well-known/oauth-protected-resource` and `/.well-known/oauth-authorization-server` (client_credentials only), `resource_metadata` on 401, `/.well-known/conduit`; per-agent MCP keys `cak_` (A10): create/list/revoke `/v1/agents/{id}/mcp-keys`, verified at `/mcp` with revocation and expiry, ADR-010 written.
4. P1 Test connection: a server action does client_credentials, then tools/list, then optionally one `search_documents("hello")`. Shows the granted tools, the audit link, and "no grants"/"revoked" flags; in the dialog and on each row.
5. P1 Lifecycle: `POST /v1/agents/{id}/rotate-secret` (overlap window `ROTATE_OVERLAP` default 10 min, `prev_secret_hash`), `PATCH /v1/agents/{id}` (name, description, groups), `last_token_at`/`last_call_at` (throttled to once a minute), 24 h ALLOWED/DENIED counts in the list, "Never connected" hint, hide-revoked toggle, row menu (Rotate, Rename, Groups, Activity link to `/app/audit?agent_id=`, Revoke), `TENANT_MAX_AGENTS`=100, create hash inside hashSlots; `seed-agent` rotates instead of revoke+create.
6. P1 Tracebase preset + connection string (A11) + "Open in Tracebase" deep link (XDX-01 Conduit side).
7. P2 Grants page: high-risk confirm popover ("calls will be held in Approvals"), `disabled` with a reason for unavailable/disabled tools, tool detail popover (schema, example), name filter, sticky first column, row/column bulk menus; "Sample tools (mock data)" labels.
8. P2 Sample directory opt-in: remove the auto-seed from CreateAgent; seeded by W4's sample load or by a preset toggle; `is_sample` tags in tool results; "Remove sample data" settings section (calls a new `DELETE /v1/sample-directory`).
9. P2 Agent groups (CPR-10): Scope.Groups from `agents.groups` at stage 2; tag on the row, validated against the workspace teams list passed by the web.
10. P2 Token endpoint: separate `OAUTH_IP_RATE_PER_MINUTE` (default 300), the IP bucket charged only on invalid_client; HMAC-SHA256 with a pepper (`CONDUIT_SECRET_PEPPER`) for new secrets with rehash on login; ADR. Refusal payloads: `retry_after_ms`, DestructiveHint, approval note in descriptions, `_meta conduit/risk` and `conduit/approval` (K3).
11. P2 `GATEWAY_PUBLIC_URL` used for every snippet, with no API_URL fallback (compose and env lines go in merge notes).
12. P3 Tenant HTTP tools (CPR-02 MVP): `00125`; `POST/GET/PATCH /v1/tools` (admin): method, URL template, JSON Schema compiled on create, sealed headers (secrets box, tenant AAD), SSRF guard reused from answer/providers, 1 MiB response cap, 10 s timeout, risk; a per-tenant registry cache (30 s TTL, invalidated on write); "Add tool" wizard with paste-schema and test call. The MCP-upstream proxy is deferred.

**Owns (Conduit):** `web/lib/{governance.ts, governance-format.ts}`, `web/components/app/governance/**` except ApiProblem, `web/components/app/pages/{AgentsPage.tsx, GrantsPage.tsx}`, `web/app/app/{agents/**, grants/**, governance-actions.ts}`, `web/components/app/settings/SampleData.tsx` (new), `gateway/internal/server/{routes_governance.go, routes_agents.go(new), routes_tools.go(new), routes_wellknown.go(new)}`, `gateway/internal/store/governance.go`, `gateway/internal/auth/{agent.go, secret.go, mcpkey.go(new)}`, `gateway/internal/mcp/mcp.go`, `gateway/internal/tools/**`, `gateway/internal/pipeline/{tenant.go, grant.go, ratelimit.go}`, `gateway/cmd/{seed-agent/**, gateway/governance.go}`, `db/migrations/00120_*, 00125_*`, `docs/adr/010-*` (new).
**Migrations:** 00120, 00125.
**Acceptance:** from an empty workspace, "Read-only knowledge agent", then Create, then the Claude Code tab gives a command that connects with a `cak_` key and lists exactly search_documents and get_passage (eval harness with the Python MCP client using the static header); the connection still works after 11 minutes (TTL shortened in the test); rotation keeps the agent id and grants and refuses the old secret after the overlap; Test connection reports "no grants" for an agent without grants; the Tracebase preset's connection string round-trips (decoded by a W9 unit test); a new agent in a real workspace no longer seeds Acme people.
**Tests:** Go: create with preset/grants is atomic (failure rolls back), batch grants, rotate overlap and expiry, mcp-key hash/expiry/revocation and refusal on `/v1`, well-known documents, 401 header shape, IP vs client buckets, HMAC rehash path, agent groups in Scope (isolation test with ACL'd chunks), sample-directory opt-in; HTTP tool SSRF refusal, schema validation, size cap (httptest). Web: snippet generator tests per client (including PowerShell), connection-string encode/decode. Eval: `evals/governance` case for presets and static-key MCP.

### W3. CW-OVERSIGHT: approvals, notifications and audit (Conduit)

**Goal:** the human-in-the-loop flow actually loops. People are notified, the inbox updates by itself, decisions show names and context, there are policies, every call ends in a terminal state (including withdrawn and unknown outcomes), and audit is filterable, linkable, exportable and has a retention policy.

**Findings:** CUX-05, CPR-07, CBE-08, XDX-06 (Conduit side), CUX-10, CPR-09, CUX-11, CUX-12, CPR-08, CPR-18, XDX-05 (withdraw_call), XDX-07 (store and render trace_url/caller), XDX-14, CBE-07 (read API and UI), CUX-09, CPR-13, CUX-23, CBE-18, CPR-14, CPR-20, CBE-25 (refusal ring, decided_by), CUX-26 (RefreshWhileActive), CUX-27 (Audit copy).

**Items**
1. P1 Live inbox: `GET /v1/approvals/count`; `PendingBadge` (polls 15 s, visibility-aware, updates the nav `trailing` and the document title); Approvals page refresh with a "N new held calls" pill; client-side expiry countdown; optional browser Notification permission.
2. P1 Decision context: `decided_by_name/email` from claims at decide time ("You" for self); tool description, risk and a plain effect line on cards; toast with the result and a View link after approve/reject; links from each card/history row to `/app/audit?call_id=`; "Open run in Tracebase" when `trace_url` exists, with the caller name shown.
3. P1 Notifications (A12): channels CRUD `/v1/settings/notifications` (admin), outbox, a dispatcher goroutine (retries 30 s doubling to 1 h, HMAC signing, Slack formatter, Resend email with `EMAIL_LOG_ONLY`), events held/decided/expired/withdrawn, deep links to `/app/approvals?call=<id>`; Settings section with "Send test".
4. P1 Terminal states: a background expirer (30 s, SKIP LOCKED) writing `EXPIRED` audit rows, with expiry removed from read paths ("effectively expired" computed in SELECTs); `executing` stamped before Run plus a sweeper to `execution_unknown` (default 5 min) with an audit row and a terminal `get_call_status`; UI "Outcome unknown: check the target system" plus Re-request (a new held call needing fresh approval); `withdraw_call` system tool (K3) with "Withdrawn by the agent" in history.
5. P1 Audit filters and links: call_id, since/until with presets (15 m, 1 h, 24 h, 7 d, custom), actor and call_id in the types (new `web/lib/audit.ts`, `audit-format.ts`), clickable trace/call/agent filter links, "Admin changes" view over `admin_events` (`GET /v1/audit/admin`).
6. P2 Policies (CPR-08): `approval_policies` (tool, optional agent, mode allow/hold/deny, ttl, require_distinct_from_creator), cached per tenant at stage 6 and invalidated on write; 409 `SELF_APPROVAL` in decide; a "Requires approval" and TTL editor (a section on the Approvals page, to avoid touching W2's GrantsPage).
7. P2 Inbox speed: j/k/a/r shortcuts, multi-select "Reject selected (reason)", agent/tool filters on pending and decided (`listApprovals` params), "Revoke this agent" on a card (calls W2's endpoint).
8. P2 Audit export and live tail: `GET /v1/audit/export?format=csv|ndjson` streaming keyset with the same filters and a 100k row cap; "Live" toggle polling newer rows; system tools (`get_call_status`, `withdraw_call`) hidden by default; repeated unchanged `get_call_status` polls collapsed into a counter row per call_id.
9. P2 Audit scale: `00141` concurrent indexes; refusal sample ring (last 10 of trace_id, args_sha256, redacted preview, at) expanded in the UI.
10. P3 Retention: `workspace_settings.audit_retention_days`, `migrate prune-audit` (owner connection) deleting by created_at in batches and writing `audit_prunes`; Settings section showing the policy and the last prune. Monthly partitioning is deferred.

**Owns (Conduit):** `web/components/app/pages/{ApprovalsPage.tsx, AuditPage.tsx}`, `web/components/app/{ApprovalsTabs.tsx, ReviewControls.tsx, RefreshWhileActive.tsx}`, `web/components/app/oversight/**` (new: PendingBadge, LiveTail, ExportButton, PolicyEditor), `web/components/app/settings/{Notifications,Retention}.tsx` (new), `web/app/app/{approvals/**, audit/**, approval-actions.ts}`, `web/app/api/audit/**` (new), `web/lib/{approvals.ts, approvals-format.ts, decisions.ts, call-stream.ts, audit.ts(new), audit-format.ts(new)}`, `gateway/internal/approvals/**`, `gateway/internal/audit/**`, `gateway/internal/notify/**` (new), `gateway/internal/pipeline/{audit.go, approval.go/stage 6 file}`, `gateway/internal/server/{routes_approvals.go, routes_oversight.go(new)}`, `gateway/cmd/migrate/main.go` (prune-audit), `gateway/cmd/gateway/main.go` (start expirer/dispatcher; shared with W5's contract check: separate functions, the lead resolves), `db/migrations/00130_*, 00140_*, 00141_*`.
**Migrations:** 00130, 00140, 00141.
**Acceptance:** with the Approvals page closed, a held call raises the nav badge within 15 s and posts a signed webhook (verified by a test receiver) and a log-only email; a call left pending past its TTL gets an `EXPIRED` audit row without anyone reading; a tool panic or kill between approve and execute ends `execution_unknown` within the sweep window; `withdraw_call` from the owning agent withdraws it, and one from another agent gets NOT_FOUND; the history shows "Priya (priya@…)"; audit can be filtered by the last hour and by call_id, and exported as CSV of the same rows; an agent's creator gets 409 SELF_APPROVAL when the policy is on.
**Tests:** Go: expirer idempotency and concurrency (two gateways), outbox retry/backoff and HMAC, Slack/email formatters (httptest), sweeper states and trigger transitions (including refused illegal ones), withdraw scoping, policy cache invalidation, export streaming and cap, collapsed polls, refusal ring bound under 20 concurrent refusals, prune as the owner only (the runtime login gets 42501). Web: countdown and badge formatters, filter-key round trip. Eval: governance suite case "held call notifies and expires with audit".

### W4. CW-KNOWLEDGE: sample corpus, documents and ingest robustness (Conduit)

**Goal:** first-run data in one click; documents that can be found, inspected, retried, deduplicated and access-controlled; and an ingest worker that survives hangs, restarts and DB blips.

**Findings:** CUX-01, CPR-03, XDX-04 (Conduit side), CBE-10, CUX-17, CPR-12, CBE-20, CUX-18, CPR-19, CPR-11 (upload ACL and PATCH), CBE-19 (upload part), CPR-21, CBE-03, CBE-14, CUX-19, CUX-22, XDX-20 (Conduit side), CUX-26 (FilteredList, onboarding stub), CBE-24 (ingest config).

**Items**
1. P1 Sample corpus: `POST /v1/workspace/sample` (member, idempotent per tenant) queues a `sample_load` job; the worker reads `corpus/acme` (including `acl.json` mapped to the tenant's teams when they exist, otherwise unrestricted) and creates documents+jobs through the normal path; it also calls `seed_sample_directory` (A9). The onboarding sample step and the Documents empty state get a real button with progress (RefreshWhilePending) and redirect to /app/documents. The "Noted." copy and terminal snippets are removed (dev-only hint kept behind `NODE_ENV=development`). Overview's `sampleRequested` path is removed.
2. P1 Document list: keyset cursor, status filter, title search, `GET /v1/documents/{id}`, totals and quota usage in the response; status chips via FilteredList; "Load more".
3. P1 Upload: `multiple` plus drag-and-drop queue, per-file XHR progress, remaining hourly quota and caps shown above the table, clear 409/429 messages.
4. P1 Retry and dedupe: `POST /v1/documents/{id}/reingest` (member; fresh job, attempts reset), "Retry" on failed rows; `content_sha256` computed while streaming, with duplicates returning 200 and `{duplicate_of}` and a toast "Already uploaded as …".
5. P1 Worker robustness: extract+chunk in a spawned child under `INGEST_JOB_TIMEOUT_SECONDS` (300), killed and failed as "extraction timed out" (no retry); heartbeat stops past budget; reconnect with backoff on OperationalError; SIGTERM grace then release the lease without consuming the attempt; refuse superuser/owner unless `CONDUIT_DEV=1`; strict config without `CONDUIT_DEV`; JSON logs with job_id/tenant/document_id.
6. P2 Document detail `/app/documents/[id]`: quality report, chunk list with section paths, ACL, job history, "Search within" link to Retrieval.
7. P2 ACL in product: "Visible to" team multi-select on upload (`groups` multipart field, validated slugs ≤ 20), `PATCH /v1/documents/{id}/acl` updating documents and chunks in one transaction (admin event), ACL column.
8. P2 Deletion trace: `GET /v1/documents/deletions` (keyset) and a "Deleted" tab.
9. P2 Model key: inline confirm on Clear; `POST /v1/settings/model-key/test` (one tiny completion through the existing provider clients; tests use httptest), run automatically after Save, showing ok/latency/error.
10. P2 Ask/Retrieval: `/app/retrieval?q=` prefill and auto-run; no-documents empty state with an upload/sample CTA; 3 starter chips when the sample corpus is loaded.
11. P3 PDF headings: `doc.get_toc()` when present, else span heuristics (size > body median by 15%, or bold short lines), heading blocks into the chunker; fixtures for both.

**Owns (Conduit):** `web/app/onboarding/{page.tsx, sample-actions.ts(new)}`, `web/components/app/pages/{DocumentsPage.tsx, AskPage.tsx, RetrievalPage.tsx}`, `web/components/app/knowledge/**`, `web/components/app/FilteredList.tsx`, `web/app/app/{documents/**, ask/**, retrieval/**}`, `web/app/api/documents/**`, `web/lib/{documents.ts, knowledge.ts, knowledge-actions.ts, providers.ts}`, `gateway/internal/server/{routes_retrieval.go, documents_delete.go, routes_documents.go(new)}`, `gateway/internal/store/{documents.go, uploads.go, deletions.go}`, `gateway/internal/upload/**`, `gateway/internal/answer/keys.go` plus a new `keytest.go`, `ingest/ingest/{worker.py, extract.py, chunk.py, seed.py, db.py, storage.py, sample.py(new), runner.py(new child process)}`, `ingest/tests/**` except embed tests, `db/migrations/00150_*`.
**Migrations:** 00150.
**Acceptance:** a brand-new workspace clicks "Load sample documents" in onboarding and within a minute (worker running) sees 12 acme documents ready, and Ask answers an acme question; uploading the same file twice yields one document; a failed document can be retried; a 300-document tenant can page through and delete its oldest; a PDF whose extraction sleeps forever fails with "extraction timed out" and the next job is processed; SIGTERM mid-job leaves attempts unchanged; a worker started with the owner URL exits unless `CONDUIT_DEV=1`; uploading with "Visible to: hr" hides the document from members and agents without hr.
**Tests:** pytest: sample_load idempotency and tenant isolation, timeout child kill (sleeping extractor), SIGTERM release, reconnect after a terminated backend, owner refusal, PDF heading fixtures (outline and font-size). Go: cursor paging, dedupe, reingest, ACL patch transaction plus retrieval isolation, deletions listing, key test via httptest. Web: upload queue reducer tests. Eval: retrieval canary with ACL'd uploads.

### W5. CW-EMBED: semantic retrieval (Conduit)

**Goal:** close the 9/22 false-refusal gap with local semantic embeddings by default, fix HNSW starvation, and make the model switchable per tenant (BYOK) without downtime. Follows `EMBEDDINGS-RESEARCH.md` §4 exactly; deviations get recorded in ADR-009.

**Findings:** CPR-22, CBE-04, STATUS known gaps 1 and 4, ADR-008 mitigation.

**Items (rollout slices from research §4.12)**
1. P1 Spike: load leaf-ir int8 ONNX, apply mean pooling, Dense projection and L2 norm in numpy, compare against sentence-transformers (cosine ≥ 0.999), and benchmark. Go/no-go against the arctic-embed-s / bge-small fallback. Record the outcome in ADR-009.
2. P1 `embedder/` service (OpenAI-compatible `POST /v1/embeddings`, healthz, models, limits), model files baked into the image with checksums, non-root, read-only filesystem; compose service (W5 owns compose); CI job; golden contract `contracts/embedding-leaf-ir.json`.
3. P1 Migration `00200`: `embedding_spaces`, `chunk_embeddings halfvec(768)` with per-space partial HNSW, `tenants.embedding_space`/`embedding_space_next`; gateway retrieval on `chunk_embeddings` for space 0 (behaviour identical, all suites green) plus `SET LOCAL hnsw.iterative_scan = relaxed_order`, `ef_search` 100, re-sort; pgvector image pinned at ≥ 0.8. This fixes CBE-04 even before semantic embeddings ship.
4. P1 Local space end to end: Go `HTTPEmbedder` (250 ms timeout), LRU cache with singleflight, degrade path (keyword-only, `degraded` in debugger and answer, metric); Python OpenAI-compatible client in ingest; dual-write during a re-embed; startup fingerprint canary check (refuse on mismatch, degrade if unreachable, `/readyz` reports `embedder: down` through W1's hook).
5. P1 Re-run the retrieval evals on hashing and leaf-ir, then calibrate the gate per space (`evals/retrieval/calibrate.py`: lowest threshold refusing every unanswerable with a 0.02 margin). Report false refusals at that threshold (target ≤ 3/22, to verify, not claim) and store it on the space row.
6. P2 Re-embed jobs (`kind='reembed'`, fenced, fair across tenants) and the CLI `python -m ingest.reembed --tenant|--all-tenants --space`; the flip happens in one transaction when the tenant's last job finishes.
7. P2 Settings API/UI `GET/PUT /v1/settings/embeddings` (admin): space choice, BYOK OpenAI-compatible (base URL, model, dims 768) or Gemini (`outputDimensionality` 768) using sealed keys, re-embed progress, explicit warning that document text goes to the provider, operator kill switch `ALLOW_BYOK_EMBEDDINGS`.
8. P3 `00210` drops `chunks.embedding`, only after every suite passes on `chunk_embeddings` and one soak run; otherwise moved to LEFTOVERS.

**Owns (Conduit):** `embedder/**` (new), `contracts/embedding-*.json`, `gateway/internal/embed/**`, `gateway/internal/retrieval/**`, `gateway/internal/answer/answer.go` (gate threshold, degraded), `gateway/internal/server/routes_embeddings.go` (new), `gateway/cmd/gateway/main.go` `checkContract` function only, `web/components/app/settings/Embeddings.tsx` (new), the debugger "space/degraded" badge (a small component `knowledge/SpaceBadge.tsx` that W4's RetrievalDebugger imports, wired at merge), `ingest/ingest/{embed.py, vectors.py(new), reembed.py(new)}`, `ingest/tests/{test_embed.py, test_reembed.py}`, `evals/retrieval/**`, `docker-compose.yml`, `.github/workflows/ci.yml` (embedder job hunk), `docs/adr/{008 note, 009-*}`, `db/migrations/00200_*, 00210_*`.
**Migrations:** 00200, 00210 (conditional).
**Conflict:** `ingest/ingest/worker.py` belongs to W4. W5 changes it at a single call site (`vectors.write_embeddings(...)`) and rebases after W4 merges.
**Acceptance:** with `EMBEDDER=local`, the retrieval eval shows a measured improvement over hashing (numbers recorded with method, no prior claims); false refusals at the calibrated threshold are reported; stopping the embedder container leaves search working (keyword-only, `degraded: true`) and Ask refusing rather than erroring; a small tenant beside 5k foreign chunks still gets top-k vector hits; switching a tenant's space keeps search on the old space until the flip; `EMBEDDER=none` keeps today's behaviour.
**Tests:** embedder golden (cosine ≥ 0.999, fixed thread count), Go httptest for OpenAI/Gemini clients, isolation on space 0 plus a fixed-vector fake space 9, iterative-scan starvation test, degrade path, pytest re-embed crash/resume and dual-write.

### W6. TW-AUTHORING: agents, versions, cases, runs and release UX (Tracebase)

**Goal:** anyone can create their own agent from a template, try versions on one input, build and maintain a case suite in bulk, find any run, and release with confidence.

**Findings:** TUX-01, TPR-01, TPR-02/TBE-02/TUX-02 (API, hash and UI parts per K5), TUX-03, TUX-13, TUX-22, TPR-17, TBE-11 (rename/archive), TPR-03, TUX-04, TUX-05, TUX-09, TPR-16, TUX-08, TUX-19 (toasts and "Save and eval"), TPR-14, TPR-06, TUX-07, TUX-06, TUX-20, TPR-21, TUX-26, TUX-27, TPR-15, TUX-10, TPR-05 (UI), TBE-10 (evals/promotions paging, agent counts), TUX-12, TUX-18, TUX-24, TUX-23, TUX-21 (split-pane run page), TBE-12, TBE-17, TBE-18, XDX-06 (Tracebase hold age on home).

**Items**
1. P1 New agent (A8): `/app/agents/new` with templates, auto-slug and numeric suffix on 409, model defaulting to the first verified provider else `fake:triage`, template tools pre-ticked, optional starter cases; "+ New agent" in the Overview header and the empty state (sidebar link added by W8 per slot); redirect to the agent with the run form focused.
2. P1 Generic input/output (K5): `input` with the `ticket` alias, `sample_input` per agent (templates and sample endpoints fill it), "Input" label, output preset select in the version editor (triage/text/JSON Schema with validation), hash back-compat via equivalent_hashes.
3. P1 Run form on the agent page with `sample_input` prefill and per-agent example chips (including "Planted instruction" for Conduit agents), the `?run=prefill` redirect; the Overview becomes a compact agent list with a Run button.
4. P1 Try a version: `version_id` on RunCreate, `playground` runs excluded from live metrics, a version picker in the agent-page run form.
5. P1 Runs list: `/app/runs` with agent/status/version chips, search and Load more (W7 API), and a "Recent runs" section on the agent page with "Save as case" on failed rows; the empty-cases hint links there.
6. P1 Cases at scale: `POST /agents/{id}/cases/import` (JSONL/CSV ≤ 500, per-row report, downloadable template), `PATCH /cases/{id}` (name, expectations; stales gates), input-only save from older-version runs (with a warning), `cases/export.jsonl` (round-trips), the Add-cases sheet (paste one input per line), the SaveCaseForm fixes (required category without a suggestion, tool checkboxes, Name), JSON-path expectation editor for non-triage agents.
7. P1 Version editor: full page `/app/agents/[id]/versions/new?base=vN` with a localStorage draft and a dirty-close confirm, live line diff vs base, status bar, Save disabled when unchanged, "Save and eval against live"; "New version from vN" on versions and on blocked evals.
8. P1 Safe release: confirms on Promote and Roll back stating the evidence; toasts (Toaster from W8); "Rerun without cache" only on error/blocked or under "…" with a cost confirm; the eval header shows the agent name and created time.
9. P2 Per-agent release policy (tolerance, trials) on the agent page, stored in `release_policy`, copied into the eval (W7 reads it).
10. P2 Request hygiene: `Idempotency-Key` on runs and evals (the web sends a UUID per submit), model-key preflight (409 `model_key_missing` with a Settings link), `check_run_quota` calls (K6), the Conduit snapshot moved outside the DB connection.
11. P2 Agent management: rename, archive (hidden from sidebar/Overview/metrics, refuses new runs), "Show archived".
12. P2 Run page: split pane (resizable span tree with depth from parent_id, detail panel), payload copy and wrap/raw toggle, `#span-<id>` anchors with Copy link, slots for W7 RunControls and W9 HoldPanel, the save-case gating (`is_live_version`), expiry shown on reviews; `trace.json` download.
13. P2 Overview: poller when anything is active or pending; approval queue with expiry countdown and inline Approve/Deny for local holds; hold age for Conduit holds; first-run checklist (TUX-13) with the "Try a bad change" and "Add a risky tool" preset versions.
14. P3 Metrics: known cost plus unpriced count, eval spend per eval and per day, daily series, cost on the eval page; `<TimeAgo>` everywhere; multi-hunk version diff with `?a=&b=`; evals and promotions keyset paging; agent stats via LATERAL.

**Owns (Tracebase):** `api/app/{agents.py, release.py, metrics.py, sample_agent.py, cases_io.py(new), templates.py(new)}`, `api/tests/{test_release_api.py, test_case_maintenance.py, test_authoring.py(new), test_cases_io.py(new)}`, `api/migrations/012_*, 013_*`, `web/app/app/{page.tsx, agents/**, evals/**, runs/**, metrics/**, release-actions.ts, run-actions.ts}`, `web/components/app/{WorkspaceHome.tsx, RunForm.tsx, RunsTable.tsx, SaveCaseForm.tsx, VersionComparison.tsx, VersionForm.tsx, ActionButton.tsx, FilteredList.tsx, StatusBadge.tsx, ReviewControls.tsx, NewAgentForm.tsx(new), CaseImport.tsx(new), ConfirmAction.tsx(new), TimeAgo.tsx(new), SpanTree.tsx(new), ExpectationEditor.tsx(new)}`, `web/lib/{release.ts, runs.ts, prompt-change.ts, comparison.ts, models.ts, format.ts, loop.ts, sample-gate.ts, sample-trace.ts, templates.ts(new)}`.
**Migrations:** 012, 013.
**Acceptance:** a new user creates "Invoice extractor" from the JSON extractor template, runs it on its sample input and sees a valid JSON result (W7 runtime); imports 20 cases from CSV and gets per-row errors for bad rows; tries v2 on one input without an eval; finds a run from 30 runs ago through `/app/runs`; can't lose a half-typed prompt by pressing Escape; Promote asks for confirmation with the evidence; a double-submitted run creates one run.
**Tests:** API: template create, slug suffix, input alias, output_schema hash back-compat (existing versions keep their hashes), version_id validation (other agent's version gives 404), playground excluded from metrics, import parsing and limits, PATCH staling gates, export/import round trip, idempotency (concurrent same key gives one run), preflight 409, archive refuses runs. Web: template/slug utils, diff hunks, draft storage, CSV parser.

### W7. TW-RUNTIME: execution control, resilience and ops (Tracebase)

**Goal:** runs and evals can be stopped, survive provider hiccups and stalls, are fair across projects, run fast, emit notifications, and the API can be operated (readiness, logs, pools, SSE limits).

**Findings:** TBE-01, TPR-04, TUX-11 (components), TPR-09, TBE-09, TPR-10, TBE-08, TPR-11, TPR-12, TBE-04 (loop decoupling), TBE-05, TBE-06, TBE-07, TBE-14, TBE-15, TBE-21, TPR-19, TPR-22, TBE-11 (retention sweep), TPR-05/TBE-10 (runs and approvals API), TPR-02/TBE-02 (runtime parse and scoring per K5).

**Items**
1. P1 Cancel and rerun: `api/app/run_control.py` with `POST /runs/{id}/cancel`, `/runs/{id}/rerun` (same or live version), `/evals/{id}/cancel`, `/evals/{id}/resume`; queued runs cancel immediately; running runs set `cancel_requested_at`, checked in `fenced()` before each model turn and tool batch; spans closed; eval children closed as cancelled; Conduit withdraw hook (`conduit.holds.withdraw(run)`, implemented by W9; tolerant no-op until merged); `RunControls`/`EvalControls` components with confirms; "Edit and run" opens RunForm prefilled.
2. P1 Resilient evals: model_rate_limited, model_timeout and model_error re-enqueue the eval job with backoff, honouring Retry-After (cached trials make resume cheap); auth/not_found/bad_request/key_missing/spend_cap stay terminal; runs get the same retryable treatment on early attempts (TBE-09); 402/insufficient_quota terminal.
3. P1 Generic output runtime (K5): `runtime/output.py` and `runtime/expectations.py`; the loop seeds from `input` (string or object); success is decided by the output contract; scoring uses expectations with the legacy category fallback.
4. P1 Worker loop: hold polling and approval expiry move to their own background task (W9 makes `poll_due` concurrent); per-row savepoints in `expire_pending` with a poison-row test; `RUN_DEADLINE_SECONDS` 900, `EVAL_DEADLINE_SECONDS` 7200, `TOOL_TIMEOUT_SECONDS` 30 (sync tools via `asyncio.to_thread`) with terminal codes `run_deadline_exceeded` and `tool_timeout`.
5. P1 Runs API: filters (status, error_code, version_id, agent_id, q over input/output text, since), keyset `before` cursor, `next_cursor`, total; the same for `/approvals`; `014` indexes.
6. P2 Replay policy (TB-007): strict for high-risk and Conduit tools; low-risk local read-only tools fall back to live with `replay=live_fallback`, matching name+args regardless of position; fallbacks are gate "changes", not blockers. Documented in merge notes for DEVELOPMENT.md.
7. P2 Eval speed: bounded concurrency (Semaphore, default 4, project setting) with deterministic aggregation; progress unchanged.
8. P2 Fairness and quotas: `jobs.project_id` backfill and a fair claim (oldest due among projects under `PROJECT_MAX_RUNNING` 2), `quotas.py` (K6) with a per-project queued+running cap (default 50) and a token bucket on creation.
9. P2 Ops: refuse to start on pending migrations (`ALLOW_PENDING_MIGRATIONS=1` opt-out), `/readyz` (SELECT 1, listener ready, worker alive, queue depth, oldest queued age), JSON logging with `LOG_LEVEL`, request-id middleware and a contextvar filter adding request/run/job ids, a dedicated worker pool (timeout 5 s, check_connection, max_lifetime, lease ≥ 3× timeout validated), SSE max lifetime 15 min with `event: reauth`, `retry: 3000`, per-user stream cap 10.
10. P2 Webhooks (TPR-19, A12): `015`, endpoints CRUD (admin, via W8's role dependency), sealed secret, an outbox drained by the worker with retries, HMAC header, events eval.finished / approval.requested / run.failed; `settings/Webhooks.tsx` with "Send test".
11. P3 Idempotency key `${run_id}:${step}:${index}` passed to local tools (signature extended, default ignored), documented meaning of "low risk = safe to retry"; `RUN_RETENTION_DAYS` sweep keeping eval-referenced runs.

**Owns (Tracebase):** `api/app/{worker.py, queue.py, runs.py, progress.py, db.py, server.py, serve.py, main.py, run_control.py(new), quotas.py(new), notify.py(new), webhooks.py(new), logging_setup.py(new)}`, `api/app/runtime/**` (except provider client construction edits that W8 makes for the safe transport, and the `cache_key` hunk W9 edits), `api/app/tools/**`, `api/app/config.py` (shared append), `api/migrations/014_*, 015_*`, `api/tests/{test_durability.py, test_runtime_units.py, test_eval_trials.py, test_eval_behavior_failures.py, test_progress.py, test_server_shutdown.py, test_approvals.py, test_model_deadline.py, test_step_limit.py, test_budgets.py, test_runs_api.py, test_migrations.py}` plus new tests, `web/components/app/{RunControls.tsx, EvalControls.tsx, RefreshWhileActive.tsx}` (new or owned), `web/components/app/settings/Webhooks.tsx`, `web/app/app/run-control-actions.ts`.
**Migrations:** 014, 015.
**Acceptance:** a running looping run stops within one step of Cancel, and its spans close; a queued run cancels instantly; an eval hitting a stubbed 429 at trial 10 resumes and reaches a verdict without user action; an eval can be cancelled and shows "cancelled", not "error"; a stand-in Conduit that blackholes requests doesn't delay job claims (claim latency test); one bad approval row no longer blocks other expiries; a project with 100 queued runs doesn't block another project's single run beyond one claim; `/readyz` is 503 with pending migrations; a free-text agent's run succeeds.
**Tests:** cancel at each state (queued, running mid-model, between tools, waiting_approval), lease fencing with cancel, retry_later with Retry-After, eval resume with cached trials, deadlines, poison-row expiry, fair-claim ordering, quota 429, readyz, log record fields, SSE lifetime, webhook outbox retry/HMAC, replay fallback scoring, output parsing presets, expectation scoring (equals/contains/one_of/exists).

### W8. TW-FOUNDATION: auth, members, tokens, security and shell (Tracebase)

**Goal:** Tracebase gets Conduit's auth hardening, real team workspaces with roles, API tokens for CI, SSRF protection at connect time, and a shell with a page bar, command palette, error boundary, instant demo and feedback toasts.

**Findings:** XDX-17, TPR-18, TUX-15, TBE-13, TBE-03, TPR-13, TBE-16, XDX-22 (transport module), TBE-20, TUX-14, TUX-16, TUX-19 (Toaster), TUX-21 (page bar and palette), TUX-25, TPR-24, XDX-25 (Conduit sidebar link and auth-file diff check).

**Items**
1. P1 slice A (merge early): port `disabledPaths: ["/token"]`, `authSecret`/`isPublicOrigin` placeholder refusal, `client-ip.ts` with tests; `require_role` dependency and role claim parsing (K1 equivalent: owner/admin/member/demo); admin gating on workspace keys, Conduit settings, spend cap and promote/rollback (per-project "members may promote" toggle); `settings_events` audit; CI check `scripts/check-shared-auth.sh` that diffs the shared auth files against a recorded Conduit hash and fails on unexplained drift.
2. P1 Members: Better Auth organization plugin (A1/A2), migration of existing workspace ids, invites by email, Settings → Members, workspace switcher; "Project" section with rename; teammate copy now true; key scope defaults to workspace.
3. P1 API tokens: `016`, `tbk_<id>_<secret>` sha256, scopes `read|runs:write|evals:write|admin`, create/list/revoke, last_used_at, accepted by `current_principal` as role `service` bound to the project; copy-once UI with a curl snippet; `docs/CI-GATE.md` (new) with a GitHub Action example (create version, start eval, poll, exit 1 with the gate reasons); the README line about `tracebase gate --explain` is reworded through merge notes.
4. P1 Shell: Toaster mounted; page bar with breadcrumb and an actions slot replacing the "Ctrl B" hint (hidden on touch); `app/app/error.tsx` with Retry and Back to Overview; sidebar "+ New agent" link (to W6's route) and a "Conduit" link to `web_url` when connected.
5. P1 `/demo` route: anonymous sign-in, sample agent, redirect with the run form focused; `site.links.demo` points to it.
6. P2 SSRF at connect time: `app/net.py` (K8) wired into the OpenAI-compatible, Anthropic and Gemini clients (`http_client=`), redirects off; W9 wires ConduitClient.
7. P2 Keys UX: verify on save, prefix-mismatch warnings (`sk-ant-`, `AIza`, `sk-`), "Try it" CTA into the version editor with the provider preselected.
8. P2 Authz route matrix test from `app.routes` (project B gets 404 everywhere; writes change nothing; new unlisted routes fail).
9. P3 Command palette (Ctrl+K, cmdk) over agents, runs, evals and settings, plus `g o`/`g r`/`g m`/`g s` shortcuts; `site.ts` env overrides `SITE_GITHUB_URL`/`SITE_CONTACT` with the Source link hidden when unset; the 15rem section label column replaced in PageParts.

**Owns (Tracebase):** `api/app/{auth.py, deps.py, model_keys.py, keys.py, net.py(new), api_tokens.py(new), settings_audit.py(new)}`, the provider client construction lines in `api/app/runtime/{openai_model.py, anthropic_model.py, gemini_model.py}` (small hunks, flagged), `api/migrations/016_*`, `api/tests/{test_byok.py, test_me.py, test_demo_isolation.py, test_authz_matrix.py(new), test_api_tokens.py(new), test_net.py(new)}`, `web/lib/{auth.ts, auth-client.ts, auth-policy.ts, auth-errors.ts, session.ts, action-session.ts, client-ip.ts(new), site.ts, app-shell.ts, product.ts}`, `web/app/{onboarding/**, demo/**(new), (auth routes), app/layout.tsx, app/error.tsx(new), app/settings/page.tsx}`, `web/app/app/settings-actions.ts` (model keys and spend part; Conduit actions move to W9's file), `web/components/{auth/**, landing/FinalCta.tsx}`, `web/components/app/{AppShell.tsx, SidebarNav.tsx, PageParts.tsx, CommandPalette.tsx(new)}`, `web/components/app/settings/{ProviderKeys.tsx, SpendCap.tsx, Members.tsx, ApiTokens.tsx, Project.tsx}`, `scripts/check-shared-auth.sh` (new), `docs/CI-GATE.md` (new).
**Migrations:** 016 (017 reserved).
**Acceptance:** `GET /api/auth/token` gives 404; the placeholder secret on a public https origin refuses to start; a member can't promote when the toggle is off (403, button disabled with a reason); an invited teammate sees the same agents; a `tbk_` token starts an eval and polls the verdict from curl; a saved base URL whose DNS later points at 127.0.0.1 is refused at call time; `/demo` lands on a trace within two clicks; a page throw renders inside the shell.
**Tests:** auth-policy and client-ip tests (ported), role dependency tests, token hash/scope/revocation, SSRF transport (resolver stub returning private addresses, redirects), authz matrix, demo route action test.

### W9. XW-LINK: Conduit and Tracebase integration (both repos, mostly Tracebase)

**Goal:** connecting takes one paste and stays honest about its health. Cancelling withdraws the hold, approvals resume quickly, transient failures retry, every Tracebase agent can have its own least-privilege Conduit identity, and CI proves the joint contract.

**Findings:** XDX-01 (Tracebase side), XDX-02, XDX-08, XDX-09, XDX-10, TUX-17, XDX-16, XDX-12 (Tracebase side), XDX-13, XDX-15, XDX-18, XDX-19 (docs-lint and notes), XDX-20 (Tracebase side), XDX-21, XDX-23 (Tracebase side), XDX-24, XDX-04 (Tracebase check), XDX-05 and TPR-08 (Tracebase side), XDX-07 (send trace_url/caller), TPR-07, TBE-19, TBE-04 (concurrent poll_due), XDX-22 (wire the safe transport), TPR-22 (Conduit `_meta.idempotency_key`).

**Items**
1. P1 Paste to connect: "Paste connection string" field and `#conduit=` fragment prefill (client-side parse, A11) on Settings; Save tests first (token + tools/list) with the specific error and "Save anyway"; `last_checked_at`/`last_error` updated by Test and by run-time auth failures; "Connected · credentials rejected 3 min ago" in Settings and the version form; secret optional on PUT (keeps the stored one).
2. P1 URL hygiene: strip `/mcp` and `/oauth/token` with a notice, refuse other paths and queries; field-named errors; token 404 gives "doesn't look like a Conduit gateway"; malformed token JSON gives `conduit_protocol`; "localhost means the Tracebase server" hint when the API runs in Docker.
3. P1 Withdraw on cancel (XDX-05/TPR-08): implement `holds.withdraw(run)` (W7's hook) calling Conduit `withdraw_call` (K3) best-effort after cancel_waiting commits; `withdraw_state` pending/done/failed with retries from the poller; run page copy updated and the Conduit link kept for cancelled holds; Disconnect confirm with the held-run count; on disconnect, resolve holds as `conduit_disconnected` with a clear tool error.
4. P1 Fast resume: `POST /runs/{id}/conduit/refresh` (sets next_poll_at = now) called on run-page visibility and from a "Check Conduit now" button in `HoldPanel`; backoff capped at 15 s while a run page is open (heartbeat flag); `poll_due` with bounded concurrency (5) and a 5 s per-call timeout.
5. P1 Context for approvers: send `_meta.trace_url` (the run URL from `TRACEBASE_WEB_URL`), `caller {product, agent, version}` and `idempotency_key` on every Conduit call.
6. P1 Joint fixes: `up.sh seed` passes DATABASE_URL (or execs in gateway), validates tenant and tool names, and has a CI smoke step; structured `conduit_not_granted {missing}` with a "Grant these in Conduit" link to `${web_url}/app/grants` or a search-only sample variant; after loading the Conduit sample, check `search_documents("INV-5512")` and, if it is missing, show "Load Conduit's sample documents first" with a link to Conduit onboarding.
7. P2 Resilience: low-risk Conduit tools retry connect/502/503/504 ×3 with jitter; high-risk retries only pre-send connect errors; 429/503 honour Retry-After (≤ 5 s) with code `conduit_rate_limited`; jittered token refresh; `conduit_transient` spans excluded from case saving; the safe transport (K8) wired into ConduitClient.
8. P2 Version hash and risk: tool-spec hash in content_hash (old formula kept in equivalent_hashes), `spec_hash` in eval `cache_key`, a "Conduit tools changed since vN" banner with one-click refresh, risk read from `_meta conduit/risk` with readOnlyHint fallback; Conduit outcomes stored as `rejected` (not `denied`).
9. P2 Per-agent Conduit identity (XDX-15): nullable `agent_id` override on conduit_connections (lookup agent first, then workspace), the agent page shows the effective Conduit agent with "Use a dedicated Conduit agent" (paste a connection string).
10. P2 Contract CI: `conduit/gateway/internal/mcp/contract_test.go` emits golden JSON for ok / held / refused / withdraw / get_call_status into `conduit/contracts/mcp/`; the Tracebase stand-in gateway loads the same fixtures (copied by a sync script with a CI drift check); `conduit/gateway/cmd/mint-dev-token` (refuses without `CONDUIT_DEV=1`); `tracebase/.github/workflows/joint.yml` (scheduled and manual: checks out both repos, `deploy/joint/up.sh`, seeds, mints the token, runs `test_conduit_live.py`).
11. P3 `docs/GLOSSARY.md` in both repos (workspace, held, approved/rejected/expired/withdrawn) and a docs-lint step running fenced shell blocks marked `# ci-check`; the XDX-19 text fixes are written into merge notes for the lead (README and DEVELOPMENT lines).

**Owns:** Tracebase: `api/app/conduit/**`, `api/tests/{test_conduit.py, test_conduit_live.py, test_conduit_contract.py(new)}`, `api/migrations/018_*`, `deploy/joint/**`, `web/lib/conduit.ts`, `web/components/app/settings/ConduitConnection.tsx`, `web/components/app/conduit/**` (new: HoldPanel, PasteConnection), `web/app/app/conduit-actions.ts` (new; the lead removes the old Conduit actions from settings-actions.ts), `.github/workflows/joint.yml` (new), `docs/GLOSSARY.md` (new). Small flagged hunks: `api/app/agents.py` `content_hash` (W6 file), `api/app/runtime/evals.py` `cache_key` and `runtime/agent.py` Conduit call `_meta` (W7 files). Conduit: `gateway/cmd/mint-dev-token/**` (new), `gateway/internal/mcp/contract_test.go` (new), `contracts/mcp/**` (new), `docs/GLOSSARY.md` (new), `docs/TRACEBASE.md`.
**Migrations:** Tracebase 018. Conduit: none.
**Depends on:** Conduit W2 (connection string, risk meta, rotation) and W3 (`withdraw_call`, trace_url storage), and Tracebase W7 (cancel hook, loop decoupling). Builds against the K3/K4 contracts with stand-in fixtures, and merges last.
**Acceptance:** in a fresh joint stack: Conduit Agents, "Tracebase" preset, Copy connection string, paste in Tracebase, Save (tests automatically), "Load Conduit sample agent", then run. The run is held in Conduit; the approver sees "Open run in Tracebase"; after approving, the Tracebase run resumes within 5 s while the run page is open. Cancelling a different held run shows "Withdrawn by the agent" in Conduit, and Approve is no longer possible. Revoking the Conduit agent turns Settings to "credentials rejected" after the next call. The joint workflow passes.
**Tests:** connection-string parse, URL normalisation table, token protocol errors, withdraw success/failure/retry, refresh endpoint, poll concurrency under a blackholed stand-in, retry policy by risk, hash back-compat for existing Conduit versions, per-agent override lookup, golden-fixture drift check, joint live test.

---

## 5. Cross-workstream conflicts and how they are resolved

| Shared file or area | Workstreams | Resolution |
| --- | --- | --- |
| Conduit route registration lines (`routes_*.go`) | W1 gating vs everyone | W1 slice A merges first; others rebase. New routes go in new files. |
| `gateway/internal/server/server.go` | W1 (middleware, register calls) vs W2–W5 (new `register*`) | Only W1 edits it; others note their `register*` call in merge notes and the lead adds it. |
| `gateway/internal/config/config.go`, `api/app/config.py` | all | Append-only hunks per workstream; the lead resolves. |
| `gateway/cmd/gateway/main.go` | W3 (expirer, dispatcher start), W5 (checkContract), W1 (config summary) | Separate functions; one call line each; the lead merges. |
| `admin_events` writes | W1 (table/helper) vs W2/W3/W4 handlers | W1 slice A lands the helper; each workstream calls it in its own handlers. |
| `web/lib/governance-format.ts`, `governance.ts` | W2 owns; W3 needs audit types | W3 creates `audit.ts`/`audit-format.ts` and switches AuditPage imports; the lead deletes dead exports at the end. |
| Conduit `AppShell.tsx` | W1 owns; W3 badge, W5 none | Slot `trailing={<PendingBadge/>}` wired at merge. |
| Conduit `SettingsPage.tsx` | W1 owns; W2/W3/W4/W5 sections | Section components plus an import line at merge. |
| Conduit `RetrievalDebugger.tsx` | W4 owns; W5 badge | W5 ships `SpaceBadge`; wired at merge. |
| `ingest/ingest/worker.py` | W4 owns; W5 one call site | W4 merges first; W5 rebases. |
| Conduit `docker-compose.yml` | W5 owns; W2 env (`GATEWAY_PUBLIC_URL`), W3 (notification env) | Merge notes; the lead applies. |
| `CUX-07` demo lock | W1 helper; every page | Each workstream applies `DemoLock` to its own pages (acceptance item). |
| Conduit migration order | W1 to W5 | Merge in number order (goose strict). |
| Tracebase `agents.py`, `release.py` | W6 owns; W9 `content_hash` hunk; W7 quotas call | W9 edits one function; W6 calls `quotas.py` after W7 merges. |
| Tracebase `runtime/evals.py`, `runtime/agent.py` | W7 owns; W9 `cache_key` and the Conduit `_meta` hunk | Small hunks; W9 merges last. |
| Tracebase provider clients | W7 owns runtime; W8 safe transport | W8 edits client construction lines only. |
| Tracebase `runs/[id]/page.tsx`, `evals/[id]/page.tsx` | W6 owns; W7 controls, W9 HoldPanel | Slot components. |
| Tracebase `settings/page.tsx` and `settings-actions.ts` | W8 owns; W7 Webhooks, W9 Conduit | Sections plus a new `conduit-actions.ts`; the lead removes the moved code. |
| Tracebase `AppShell.tsx` | W8 owns; W6 "+ New agent" | W8 adds the link to W6's route (a contract, not a dependency). |
| Role gating in Tracebase | W8 slice A; W6/W7/W9 routes | W8 slice A merges first; others use `require_role`. |
| README, STATUS, handoff, AUDIT-PROGRESS, DEVELOPMENT, DEPLOYMENT, .env.example | all | Lead only, from merge notes. |

## 6. Definition of done for Phase 8

- Every P1 item in every workstream is merged, and every P2 item is merged or recorded in LEFTOVERS.md with a reason.
- All repo checks are green in both repos, the joint workflow passes once locally, and the Conduit eval suites (governance, security, retrieval) pass with numbers re-measured and labelled with their method.
- A clean-machine walkthrough (browser, no terminal after `docker compose up`): sign up; load sample docs; preset agent; connect Claude Code via a `cak_` key; invite a teammate; the teammate approves a held call after a notification; in Tracebase, create a custom agent from a template, import cases, eval, promote; connect Conduit by paste; run the joint demo; cancel a held run and see it withdrawn.
- STATUS.md in both repos is updated row by row (N/R ratings honest, gaps listed), and handoff.md is rewritten for the post-Phase-8 state.
