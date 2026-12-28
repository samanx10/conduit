# Phase 11 plan: bring your own tools, bring your own agent

Date: 2026-12-28. Status: **C1 is built (2026-12-28), the rest is proposed**.

Bases: Conduit `6bf9afb` (latest migration `00210`), Tracebase `06cd550` (latest migration `020`).
Written from reading both codebases. Neither app was run for this plan.

Paths starting with `gateway/`, `web/`, `db/` or `evals/` are in Conduit. Paths starting with `api/` or `cli/` are in Tracebase.

---

## 0. How to use this plan

You are an agent picking up one workstream. Do this:

1. Read sections 1 to 5. They hold the decisions and contracts every workstream shares.
2. Read your workstream in section 6 or 7, and nothing else in those sections.
3. Check its "Depends on" line. Don't start until those are merged.
4. Build the tasks in order, one commit per task.
5. Finish when every acceptance test passes and section 9 (definition of done) holds.

Rules:

- **A decision marked D-n is settled.** If the code proves one wrong, stop and write down what you found. Don't silently pick something else.
- **A contract marked K-n is shared.** Changing one means changing every workstream that names it.
- **Line numbers are avoided on purpose.** Find code by the function names given.
- **An item marked VERIFY is an outside fact to confirm** in current docs before you code against it.

## 1. Problem and goal

**Problem.** A developer can finish onboarding in both products and still have nothing of their own running.

- Conduit's catalog is four built-in tools. `reset_password` updates a `mock_accounts` table. There is no way to add a tool.
- Tracebase only runs agents rebuilt inside it as a prompt, a model and a tool list. An existing agent can't be tested or traced.
- The steps that remain need a browser: making keys, pasting config, approving calls, saving cases.

**Goal.** Setup takes one command per product. After that, the work reaches people where they already are: the editor, Slack and the pull request. The dashboard is for investigation and audit.

```text
SETUP, once
  conduit init    ─▶ browser approve ─▶ import MCP servers ─▶ rewrite client config
  tracebase init  ─▶ wrap the agent's command ─▶ add the PR workflow

EVERY DAY
  Claude Code / Cursor
        │ stdio
        ▼
  conduit mcp (local bridge) ──https──▶ Conduit gateway: the 8-stage pipeline
        │                                     │            │
        │ local stdio servers (C5)            │ low risk   │ high risk
        ▼                                     ▼            ▼
  npx some-server                     upstream MCP      held ─▶ Slack: Approve / Reject
                                      (GitHub, ...)              │
                                              ◀── runs once ─────┘
                                                   and the editor continues by itself

  Pull request ─▶ tracebase test ─▶ gate ─▶ PR comment ─▶ merge ─▶ optional promote
  Failed run   ─▶ draft case ─▶ person fills in the expected answer ─▶ next PR runs it
```

### Success measures

| Measure | Target | How it is measured |
| --- | --- | --- |
| Commands from a signed-up account to a real upstream tool call | 1 (`conduit init`) | Scripted test, plus one real run with Claude Code |
| Dashboard pages needed during setup | 1 (the approve page) | Same run |
| Decide a held call without opening Conduit | Yes, once the Slack user is linked | C4 acceptance test |
| Test an existing agent without changing its framework | Yes, through a command wrapper | T1 example agent |
| Pipeline overhead p95 with the tenant catalog on | Still under the 10 ms limit in `evals/governance/latency.py` | CI |
| Unapproved high-risk upstream executions in the security suite | 0 | `evals/security` |

### Out of scope

MCP resources, prompts, sampling and elicitation passthrough. MCP tasks. Per-person upstream credentials. LLM-judge scoring. A Tracebase SDK. Hosting. A shared UI kit.

## 2. Decisions

| # | Decision | Why |
| --- | --- | --- |
| D-1 | Upstream tools run through the **existing** eight stages. No second path. | Grants, limits, holds and audit already work and are tested. |
| D-2 | A newly imported tool is `high` risk and granted to nobody. | The MCP spec says annotations are untrusted. An upstream's `readOnlyHint` is a suggestion shown to a person, never a decision. |
| D-3 | Conduit serves the **reviewed** copy of a tool's description and schema. If the upstream changes either, the tool is treated as `high` until someone reviews it. | Stops a server from changing a tool's meaning after it was trusted. |
| D-4 | The gateway never forwards the agent's token upstream. Each upstream has its own sealed credential, shared by the workspace. | Token passthrough breaks the trust boundary. Per-person credentials are a later step. |
| D-5 | Conduit never retries an upstream `tools/call` once the request may have been sent. | A retry can run a side effect twice. This matches ADR-006, at most once. |
| D-6 | A high-risk call that times out after sending ends as `execution_unknown`, not as an error. | "Failed" would be a guess. The state and its UI already exist. |
| D-7 | Clients connect through a local stdio command, `conduit mcp`. | One config shape for every client, no key in the client's config, and it can wait for an approval. `/mcp/key` stays for everyone else. |
| D-8 | Nothing on the developer's machine can approve a call. The CLI has no `approve` command. The CLI login key is refused on decision and policy routes. | An agent with shell access could otherwise approve itself. |
| D-9 | Slack users are linked to Conduit users by signing in once. Emails are not matched. | A Slack admin can change an email. A link proves both identities. |
| D-10 | Slack shows Approve only when the message contains the exact, unredacted, complete arguments. Otherwise it links to Conduit. | Product principle 3: the person sees exactly what will run. |
| D-11 | External agents run on the **user's** machine or CI. Tracebase sends cases and scores results. | Running customer code on the server is a different product and a large security surface. |
| D-12 | External evals reuse `expectations.score()` and `gate()`. | One gate, one meaning of PASS. |
| D-13 | Automatic drafts never join the suite. A person must supply the expected answer. | Saving a wrong output as correct turns a bug into a test. The code already says this in `save_case`. |
| D-14 | Auto-promote is opt-in, and calls the existing promote route. | The server keeps the final check. |
| D-15 | Every new surface has an off switch in the environment. | Rollback without a deploy or a down migration. |

### What this protects against, and what it doesn't

State this in the docs and in `conduit init`'s output:

- **Remote upstreams:** a real boundary, provided the upstream credential lives only in Conduit. `init` must remove the direct entry, and the user should rotate the old token.
- **Local stdio servers (C5):** a guardrail with an audit log, **not** a boundary. The process and its secrets are on the same machine as the agent, so a determined agent can go around Conduit.
- **The agent's built-in shell and file tools** are not governed by Conduit at all.

## 3. Order and dependencies

| ID | Workstream | Repo | Size | Depends on |
| --- | --- | --- | --- | --- |
| C1 | Tenant-aware tool catalog | Conduit | M | none |
| C2 | Remote MCP upstreams | Conduit | L | C1 |
| C3 | `conduit init` and `conduit mcp` | Conduit | L | C2 |
| C4 | Decide from Slack | Conduit | M | none (merge after C2) |
| C5 | Local stdio servers | Conduit | L | C3 |
| C6 | OAuth upstreams | Conduit | M | C2 |
| T1 | Test external agents | Tracebase | L | none |
| T2 | Draft cases, PR comment, auto-promote | Tracebase | M | T1 for external agents; the rest is independent |
| T3 | OpenTelemetry trace import | Tracebase | L | T1 |

```text
Conduit    C1 ─▶ C2 ─┬─▶ C3 ─▶ C5
                     └─▶ C6
           C4 ─────────────────
Tracebase  T1 ─┬─▶ T3
               └─▶ T2
```

**Milestones. Each one is shippable.**

- **M1 = C1 + C2.** An admin adds an MCP server and an agent uses it, governed.
- **M2 = C3 + C4.** One-command setup, and approvals in Slack. This is the release that changes the experience.
- **M3 = T1 + T2.** Any agent gets a PR gate, and failures become drafts.
- **M4 = C5, C6, T3.** Wider coverage. Re-rank these using what M2 users actually ask for.

If only one thing gets built, build M1. If two agents work in parallel, start C1 and T1.

### Migrations

| Repo | File | Workstream |
| --- | --- | --- |
| Conduit | `00220_tenant_tools.sql` | C1 |
| Conduit | `00230_mcp_upstreams.sql` | C2 |
| Conduit | `00240_cli_logins.sql` | C3 |
| Conduit | `00250_slack_decisions.sql` | C4 |
| Conduit | `00260_runners.sql` | C5 |
| Conduit | `00270_upstream_oauth.sql` | C6 |
| Tracebase | `021_external_agents.sql` | T1 |
| Tracebase | `022_case_drafts.sql` | T2 |
| Tracebase | `023_otlp_ingest.sql` | T3 |

- goose refuses a lower number that arrives after a higher one. **Conduit branches must merge in number order.** If C6 merges before C5, renumber it.
- CI runs `migrate reset` then `up`. Every Down section must work with data present.
- Every new Conduit table needs explicit runtime grants (rules at the top of `00100_runtime_roles.sql`) and a row in `expectedGrants` in `gateway/internal/store/roles_test.go`.
- Never edit an applied migration.

## 4. Shared contracts

### K-1. Tool names

An imported tool is called `<server>__<tool>`, for example `github__create_issue`.

- `server` is the upstream's slug: `^[a-z][a-z0-9]{0,15}$`.
- `tool` is the upstream name lowercased, with every character outside `[a-z0-9_]` replaced by `_`.
- The whole name is **at most 50 characters**, and must match the existing pattern `^[a-z][a-z0-9_]{1,62}$`.
- If it is too long, or two tools collide, cut it and append `_` plus the first 6 hex characters of `sha256(original name)`. Apply the suffix to every colliding tool, so names don't depend on list order.
- Once assigned, a name never changes. The upstream's original name is stored separately and is what gets called.
- Built-in names never contain `__`. A database CHECK enforces both sides.

Why 50: clients add prefixes (`mcp__conduit__` in Claude Code is 14 characters, Tracebase's `conduit__` is 9) and some model APIs cap a function name at 64.

### K-2. Effective risk

```text
effective_risk(tool) =
    "high"     if tool.review_state != "ok"
    tool.risk  otherwise
```

`Entry.Risk` is always the effective risk, so stage 7 and `ToolSpec` need no new logic. Stage 6 needs one new rule. Today an explicit `allow` policy wins over risk, and it still does, **except** when `review_state = 'changed'`: an `allow` then becomes a hold. A `deny` policy always wins. Add `ReviewState` to `Entry` for this check.

### K-3. Upstream results

A tool function may return `*tools.MCPResult`:

```go
type MCPResult struct {
    Content           []json.RawMessage `json:"content"`
    StructuredContent json.RawMessage   `json:"structuredContent,omitempty"`
    IsError           bool              `json:"isError,omitempty"`
}
```

- `toResult` in `gateway/internal/mcp/mcp.go` passes it through as is, and adds only Conduit's own `_meta`.
- Strip `_meta` from the upstream result **and from every content block**. An upstream must not be able to write `conduit/*` keys.
- Allowed content types: `text`, `image`, `audio`, `resource`, `resource_link`. Replace anything else with a text block naming the dropped type.
- An upstream `isError: true` is a call that ran: decision `ALLOWED`, audit error `UPSTREAM_TOOL_ERROR`, and the content reaches the agent.

### K-4. New error codes

Tool-level codes in the result body. They are **not** new audit decisions, so the `audit_events` CHECK and `web/lib/decisions.ts` don't change. The audit decision is `ERROR`.

| Code | Meaning | Did it run? |
| --- | --- | --- |
| `UPSTREAM_UNAVAILABLE` | Couldn't connect, or the circuit is open | No |
| `UPSTREAM_AUTH` | Upstream refused Conduit's credential | No |
| `UPSTREAM_TIMEOUT` | Sent, but no answer in time | Unknown |
| `UPSTREAM_PROTOCOL` | Invalid, oversized or unsupported answer | Unknown |
| `RUNNER_OFFLINE` | The machine hosting a local server isn't connected (C5) | No |

In Go, errors implement `interface{ ToolCode() string; MayHaveRun() bool }`. The message sent to the agent is fixed text per code. The upstream's own error text goes to the log and audit row only, after redaction.

### K-5. Held-call payload

Additive fields on `PENDING_APPROVAL`, in both the body and `structuredContent`:

```json
{"code": "PENDING_APPROVAL", "call_id": "...", "status": "pending", "expires_at": "...",
 "approval_url": "https://conduit.example/app/approvals?call=<call_id>",
 "next": "Ask the user to approve this at approval_url, then call get_call_status."}
```

Confirm the link format against the one `notify` already builds, and use one helper for both. Regenerate `contracts/mcp/*.json` with `TestMCPContract`, then run Tracebase's `scripts/sync-conduit-contracts.sh`.

### K-6. External agent protocol, version 1

Tracebase's CLI starts the user's command once per trial. One JSON object goes to stdin, and stdin is then closed:

```json
{"protocol": 1, "run_id": "run_0123456789ab", "case": "Refund over limit", "trial": 1,
 "input": "Refund order 118", "recorded_tools": []}
```

The command writes one JSON object to the file named in `TRACEBASE_RESULT_FILE`. A file is used so that log lines on stdout can't corrupt the result:

```json
{"protocol": 1,
 "output": {"action": "escalate"},
 "tool_calls": [{"name": "lookup_order", "args": {"id": 118}, "ok": true, "result": {"total": 940}}],
 "usage": [{"model": "anthropic:claude-sonnet-5-6", "input_tokens": 812, "output_tokens": 96}],
 "cost_usd": null}
```

- `output` is required. Everything else is optional.
- Exit 0 with a valid file is `succeeded`. A non-zero exit, a timeout or an invalid file is `failed`, with codes `command_failed`, `command_timeout` and `result_invalid`.
- Exit 75 (`EX_TEMPFAIL`) means "infrastructure problem, not the agent". The trial is retried at most twice and is never scored as a regression.
- `cost_usd` wins when given. Otherwise cost comes from `usage` and `prices.toml`. Otherwise it is unknown, never 0.
- Limits: result file 1 MiB, 200 tool calls, and the existing input limits.

## 5. Security requirements for every workstream

1. Every query filters on tenant or project. A row in another tenant answers exactly like a missing one.
2. Secrets are sealed with `internal/secrets` (Conduit) or `app/keys.py` (Tracebase). Never return them, log them or put them in an admin event.
3. Bind sealed values to more than the tenant. For new secrets the additional data is `<tenant>|<purpose>|<row id>`, so a value can't be moved to another row.
4. Outbound HTTP uses a guarded client: address checked at dial time, no redirects, no proxy environment variables, bounded time and bytes.
5. Text from an upstream (names, descriptions, errors) is untrusted. Escape it in HTML, Slack mrkdwn, Markdown and terminals. Strip control and bidirectional characters.
6. Every new Conduit human route goes through `rt.handle` with a role and appears in the table in `roles_test.go`. Every new Tracebase write route needs a line in `TOKEN_ROUTES` and coverage in `test_authz_matrix.py`.
7. Every admin change writes an `adminlog` event in the same transaction.
8. The demo workspace stays read-only.

---

## 6. Conduit workstreams

### C1. Tenant-aware tool catalog

**Depends on:** nothing. **Outcome:** tools can belong to one workspace. No visible change yet.

**Built 2026-12-28.** Where it differs from the text below, and what C2 has to know:

- **The gateway got no write privileges on `tools`.** Nothing in C1 writes the table. `00230` must grant what the importer writes, add the trigger that protects built-in rows (step 7), and update `expectedGrants`. `TestGrantWorkspaceToolsAsTheGatewayLogin` asserts today's refusal, so change it then.
- **The hash compared at approval is the newest known definition**, `store.ToolLiveHashSQL`: `pending_spec ->> 'spec_hash'`, else `spec_hash`. Comparing only the reviewed hash would have missed a change nobody has reviewed yet. An importer must therefore put `spec_hash` inside `pending_spec` (a CHECK requires it).
- **The pending-call index includes `tool_spec_hash`.** Without it, an agent repeating a call after a change got the old call back, which can no longer be approved.
- **Granting locks the tool row** (`FOR KEY SHARE`). Whatever deletes a tool must delete its grants in the same transaction, or a later tool with the same name inherits them.
- **Wiring point:** `tools.NewCatalog` in `cmd/gateway/governance.go` takes a `Binder`. It is `nil` now, so a workspace tool is listed as unavailable. C2 passes the upstream client, and calls `Invalidate(tenant)` after each committed write.
- **Isolation is tested in Go over HTTP** (`server/tenant_tools_test.go`), not in `evals/`: the real binary can't run a workspace tool until C2. Add the black-box case there.
- **Deploying:** an older gateway can't hold calls on the new schema (its `ON CONFLICT` names the old index), so high-risk calls fail closed until the new one starts.

#### Why it comes first

`tools.name` is a global primary key, `grants.tool_name` references it, and `tools.Registry` is read once at startup. A workspace's own tools need all three to know about tenants.

#### Migration `00220_tenant_tools.sql`

```sql
ALTER TABLE tools
    ADD COLUMN id            uuid NOT NULL DEFAULT gen_random_uuid(),
    ADD COLUMN tenant_id     text REFERENCES tenants (id) ON DELETE CASCADE,  -- NULL = built-in
    ADD COLUMN kind          text NOT NULL DEFAULT 'builtin' CHECK (kind IN ('builtin', 'mcp')),
    ADD COLUMN title         text CHECK (char_length(title) <= 200),
    ADD COLUMN upstream_name text CHECK (char_length(upstream_name) <= 128),
    ADD COLUMN spec_hash     text CHECK (spec_hash ~ '^[0-9a-f]{64}$'),
    ADD COLUMN review_state  text NOT NULL DEFAULT 'ok'
                             CHECK (review_state IN ('new', 'ok', 'changed', 'removed')),
    ADD COLUMN pending_spec  jsonb,
    ADD COLUMN updated_at    timestamptz NOT NULL DEFAULT now();
```

Then, in order:

1. Drop the foreign key `grants.tool_name -> tools (name)`. Look up its generated name first.
2. Replace the primary key with `PRIMARY KEY (id)`, and add `UNIQUE NULLS NOT DISTINCT (tenant_id, name)`.
3. `CHECK ((kind = 'builtin') = (tenant_id IS NULL))`.
4. `CHECK ((position('__' in name) > 0) = (tenant_id IS NOT NULL))`. A tenant tool can then never shadow a built-in one.
5. `CHECK ((kind = 'mcp') = (upstream_name IS NOT NULL AND spec_hash IS NOT NULL))`.
6. Add `tool_calls.tool_spec_hash text`, nullable. Recreate `tool_calls_guard()` with it in the immutable list.
7. Runtime grants: `INSERT`, `DELETE`, and `UPDATE` on the columns C2 writes. Add row-level protection with a trigger that refuses any runtime write to a row where `tenant_id IS NULL`, except the `created_at` lock privilege that already exists.

Down: delete grants and tools with a tenant, restore the primary key and foreign key, and restore the guard function.

The old foreign key cascaded deletes to grants. Now the code that deletes a tool must delete its grants in the same transaction.

#### Code

1. **One join, in one place.** Add to `gateway/internal/store`:

   ```go
   // ToolJoin matches a grant to its tool: the workspace's own or a built-in.
   const ToolJoin = `JOIN tools t ON t.name = g.tool_name AND (t.tenant_id IS NULL OR t.tenant_id = g.tenant_id)`
   ```

   Use it in every query that touches `tools`: `GrantedTools`, `HasGrant`, `CreateGrant`, `checkTools` (which needs a tenant parameter), `Store.Tools` (likewise), and in `approvals.go` in `Decide`, `startRun` and the `EXISTS (SELECT 1 FROM tools ...)` check that explains a refusal.

2. **Catalog interface** in `gateway/internal/tools`:

   ```go
   type Catalog interface {
       Lookup(ctx context.Context, tenant, name string) (*Entry, bool, error)
       SystemNames() []string
   }
   ```

   The implementation answers built-in and system tools from the current `Registry`, then a per-tenant cache. Copy the cache shape of `approvals.Policies`: 10 s TTL, dropped on writes, bounded number of tenants. Collapse concurrent loads with `singleflight`.

3. **A bad schema disables one tool, not the gateway.** Built-ins still fail startup. A tenant schema that doesn't compile makes that tool unavailable and logs it. The compiler must have **no** loader for remote or file `$ref`.

4. **Move every caller of `Registry.Get`** to `Lookup`: `pipeline/grant.go`, the `known` function in `pipeline.New` (now takes a tenant), `mcp.serverFor`, `approvals` (`scanCall`, `Decide`, `execute`, and the re-request in `lifecycle.go`), and `server.registryHas`. In the pipeline, a lookup **error** is `ERROR`, never `DENIED` and never "allowed".

5. **Pin the held spec.** `Hold` stores the entry's `spec_hash`. `Decide` and `startRun` refuse if the tool's current hash differs: 409 `TOOL_CHANGED` before the decision, or the existing "did not run" path after it. The approver must never approve one definition and run another.

6. `GET /v1/tools` gains `kind`, `title`, `server`, `review_state` and `effective_risk`. Existing fields keep their meaning.

#### Acceptance tests

- Workspaces A and B both have `github__search`. Each sees, grants and calls only its own. Add a case to `evals/tests/test_isolation.py`.
- A grant naming another workspace's tool is `NOT_FOUND`.
- Every existing governance, approvals and contract test passes with no fixture change.
- A tool changed after a hold can't be approved.
- `evals/governance/latency.py` stays under its limit with a cold and a warm cache.
- `migrate reset && up` works with tenant tools present.

---

### C2. Remote MCP upstreams

**Depends on:** C1. **Outcome:** an admin adds a remote MCP server, reviews its tools, grants them, and an agent calls them through the pipeline.

**Built 2026-12-28.** Where it differs from the text below, and what C3 and C6 have to know:

- **The web page is two routes**, a server list at `/app/tools` and one server at `/app/tools/{id}`. Tools nobody has reviewed show their whole description, so an instruction can't hide past a cut. It was browser-checked by its author, not independently reviewed.
- **A header-auth server may have no credential yet**, so a file can declare it. The database allows it, `has_credential` says so, and syncing it ends `auth_failed` with no connection made.
- **`read_only` reviews only tools nobody has reviewed** (and sets the risk of reviewed ones). It never accepts a changed definition. Leaving it out leaves every tool's risk to the dashboard.
- **A file that changes a server's origin or auth drops the stored credential.**
- **Plan accepts tool names of a server with no tools read** (`pending_servers`); apply refuses them (409 `sync_first`). The CLI applies the servers alone first, then plans and asks again.
- **A sync writes no admin event.** It is not a change a person makes; what a person accepts from it is `tool.review`.
- **Metrics:** `conduit_upstream_circuit_opened_total` (a counter) replaces the `circuit_open` gauge, which would go stale.
- **Passed-through results carry `_meta["conduit/upstream"]: true`.** Any client that reads Conduit's codes out of a result (C3's `conduit mcp`) must not read them out of one with this mark.
- **Tracebase** needed the same change in `client.py` as in `holds.py`: without it, a server's error reached the model as an empty message and its JSON could pose as a hold.
- **K-5 (`approval_url`, `next`) was built with C3.**

Supports Streamable HTTP servers with no auth or a static header. OAuth is C6. Local stdio is C5. The old HTTP+SSE transport is not supported; say so in the error.

#### Migration `00230_mcp_upstreams.sql`

```sql
CREATE TABLE mcp_upstreams (
    id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id         text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    slug              text NOT NULL CHECK (slug ~ '^[a-z][a-z0-9]{0,15}$'),
    name              text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 80),
    transport         text NOT NULL DEFAULT 'http' CHECK (transport IN ('http')),
    url               text NOT NULL CHECK (char_length(url) <= 2048),
    auth_kind         text NOT NULL CHECK (auth_kind IN ('none', 'header')),
    auth_header       text CHECK (auth_header ~ '^[A-Za-z0-9-]{1,64}$'),
    credential_sealed bytea,
    enabled           boolean NOT NULL DEFAULT true,
    status            text NOT NULL DEFAULT 'pending'
                      CHECK (status IN ('pending', 'ok', 'unreachable', 'auth_failed', 'invalid')),
    last_error        text CHECK (char_length(last_error) <= 500),
    last_synced_at    timestamptz,
    next_sync_at      timestamptz NOT NULL DEFAULT now(),
    lease_until       timestamptz,
    managed_by        jsonb,
    created_by        text NOT NULL,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now(),
    CHECK ((auth_kind = 'header') = (auth_header IS NOT NULL AND credential_sealed IS NOT NULL)),
    UNIQUE (tenant_id, slug)
);
ALTER TABLE tools ADD COLUMN upstream_id uuid REFERENCES mcp_upstreams (id) ON DELETE CASCADE;
ALTER TABLE tools ADD CONSTRAINT tools_upstream_check CHECK ((kind = 'mcp') = (upstream_id IS NOT NULL));
```

The slug can't be changed after creation, because tool names, policies and config files refer to it.

#### New packages

**`gateway/internal/netguard`.** Move the guarded client out of `internal/embed/netguard.go` and make `embed` use it. Leave the copies in `answer` and `notify` alone; merging those is a separate change. Add an operator allow-list, because a self-hoster's internal MCP servers live on private addresses:

- `UPSTREAM_ALLOW_PRIVATE_CIDRS`, for example `10.20.0.0/16`. Default empty.
- Link-local and metadata addresses stay blocked even when a listed range covers them.
- Plain `http` is allowed only to an allow-listed address, or with `CONDUIT_DEV=1`.
- The transport sets `Proxy: nil`.

**`gateway/internal/upstream`.** The MCP client, sync, and store. Use the official SDK already in `go.mod` (v1.9.1):

```go
&sdk.StreamableClientTransport{
    Endpoint:             u.URL,
    HTTPClient:           guarded,   // adds the credential header, caps the body
    DisableStandaloneSSE: true,      // request and response only
    MaxRetries:           -1,        // 0 means the default of 5 (D-5)
    MaxEventSize:         4 << 20,
}
```

VERIFY by test, not by reading, that the SDK never re-sends a `tools/call`: use a server that accepts the request and drops the connection, and count what it receives. If it re-sends, wrap the round tripper and refuse a second POST of the same call.

Set no sampling, elicitation or roots handlers.

#### Calling a tool

| Concern | Rule |
| --- | --- |
| Sessions | One reusable session per upstream per gateway process. Close after 5 idle minutes, and on any credential or URL change. |
| Lost session | A 404 that says the session is unknown was not executed. Reconnect and send once more. Nothing else is re-sent. |
| Time | 5 s to connect, 25 s per call, inside the existing 30 s `executeTimeout`. |
| Size | 4 MiB read from the network, 1 MiB returned to the agent. Larger is `UPSTREAM_PROTOCOL`. |
| Concurrency | 16 calls at once per upstream per process. Waiting over 2 s is `UPSTREAM_UNAVAILABLE`. |
| Circuit | 5 connection failures in a row open it for 30 s, then one trial call. Tool errors don't count. |
| What is sent | Tool name, arguments, and `traceparent` if there is one. Never the agent's token, name or tenant. |

In `approvals.execute`, an error with `MayHaveRun() == true` calls `settleUnknown`. In the pipeline, the same error on a low-risk tool is `ERROR` with its K-4 code.

Approved results are stored up to 64 KiB today (`capResult`) and replaced with a "truncated" marker above that. For an `MCPResult`, keep the shape: drop image and audio blocks first, then cut text and append a note. `get_call_status` must return something the agent can still read.

When an approved call returns `isError: true`, store `error = 'TOOL_ERROR'` **and** the result. The database allows both. Add an entry to `errorDetails`. Tracebase's `holds.py` currently reads only the detail when `error` is set, so update it to pass the content on.

#### Sync

1. Triggers: on create, on "Sync now", and every 15 minutes with jitter. Several gateways share the work: claim due rows with `FOR UPDATE SKIP LOCKED` and `lease_until`, like the notification outbox.
2. Do the network call **outside** any transaction. Then open one, lock the upstream row, and apply the difference.
3. Follow `nextCursor`. Stop at 20 pages, 200 tools, or a repeated cursor.
4. `spec_hash` is SHA-256 over canonical JSON of the original name, title, description, input schema and annotations.
5. Apply the difference:

| Found | Action |
| --- | --- |
| New tool | Insert: `risk='high'`, `review_state='new'`, no grants |
| Same hash | Nothing. If it was `removed`, restore it as `changed`. |
| Different hash | Keep the reviewed spec, store the new one in `pending_spec`, set `changed` |
| Missing from a **complete** listing | `removed`. Hidden and refused. Grants are kept. |
| Listing failed or was cut short | Update the upstream's status only. Never mark tools removed. |

6. Refuse one tool, with a reason in the sync result, when its schema isn't an object, doesn't compile, exceeds 64 KiB, or its description exceeds 8 KiB. The rest still import.

#### API

All under `/v1`, in a new `routes_upstreams.go`:

| Route | Role | Notes |
| --- | --- | --- |
| `GET /upstreams`, `GET /upstreams/{id}` | demo | Never returns the credential, only `has_credential` |
| `POST /upstreams` | admin | `{slug, name, url, auth: {kind, header, value}}`. Saves, syncs once, and returns the tools found. A failed sync still saves, with a status. |
| `PATCH /upstreams/{id}` | admin | Name, URL, credential, enabled. **Changing the URL's origin requires sending the credential again**, or an admin could redirect a stored secret to their own server. |
| `POST /upstreams/{id}/sync` | admin | At most once per 10 s |
| `DELETE /upstreams/{id}` | admin | Deletes tools, their grants and policies in one transaction. Pending held calls end with a clear reason. |
| `POST /upstreams/{id}/review` | admin | See below |

```json
{"tools": [{"name": "github__search_code", "spec_hash": "<hash the reviewer saw>", "risk": "low"}]}
```

A review accepts `pending_spec`, sets the risk and sets `ok`. If the hash is no longer current, answer 409 `TOOL_CHANGED` with the new spec. All or nothing, 200 tools at most.

Admin events: `upstream.create|update|delete|sync`, `tool.review`. Limit: `TENANT_MAX_UPSTREAMS`, default 20.

#### Config as code

`conduit.yaml` gains a `servers` map. It is additive, so `version` stays 1:

```yaml
servers:
  github:
    name: GitHub
    url: https://api.githubcopilot.com/mcp/
    auth: {kind: header, header: Authorization}
    read_only: [search_code, get_issue]     # upstream names; everything else is held
agents:
  coder:
    name: Coding agent
    grants: [search_documents, github__search_code, github__create_issue]
```

- The file never holds a credential. `conduit server set-credential github` reads it from stdin or `--from-env NAME`. `plan` warns when one is missing.
- Export writes everything except the credential.
- The apply transaction must not make network calls. Applying a **new** server saves it, commits, then syncs. A grant on a tool that isn't imported yet is refused with a message saying to sync first. The CLI hides this: when the manifest adds servers, it applies them, waits for the sync, then plans and applies the rest.
- `read_only` marks a tool reviewed only at its current hash. When the upstream changes it, it is held, and `plan` reports drift.
- Update `schemas/conduit.schema.json`, `docs/CONFIG-AS-CODE.md` and `examples/config/`.

#### Web

New **Tools** page (`/app/tools`):

- Servers with status, last sync and tool count. An "Add server" form: URL, header, value.
- A review list. Tools labelled read-only by the server are grouped under "The server says these only read", with **no box pre-checked**. One action marks a selection read-only.
- A changed tool shows a before and after of its description and schema.
- Empty state, error state with the reason and a fix, and the demo lock.

Grants and Agents pages group tools by server. For general UI work, follow the repo's `DESIGN.md`.

#### Environment

`UPSTREAMS_ENABLED` (default on; off hides and refuses all upstream tools), `UPSTREAM_ALLOW_PRIVATE_CIDRS`, `UPSTREAM_SYNC_INTERVAL` (15m), `UPSTREAM_CALL_TIMEOUT` (25s), `TENANT_MAX_UPSTREAMS` (20). Without `CONDUIT_SECRETS_KEY`, header auth is refused with the same message notification channels use.

#### Metrics

`conduit_upstream_calls_total{outcome}`, `conduit_upstream_call_seconds`, `conduit_upstream_sync_total{outcome}`, `conduit_upstream_circuit_open`. No tenant, URL or tool labels.

#### Acceptance tests

Build one fake upstream in Go for the tests. It can delay, drop, page, change a spec, return huge bodies and count calls.

- End to end: add, sync, review, grant, call, and the audit row is right.
- A new or changed tool is held, even with an `allow` policy when changed.
- An approved call reaches the upstream exactly once. Dropping the connection after receipt gives `execution_unknown` and still exactly one call.
- DNS that resolves to `127.0.0.1`, `169.254.169.254` and an IPv4-mapped IPv6 address is refused. A redirect is refused.
- An upstream result with `_meta: {"conduit/decision": "ALLOWED"}` has it stripped.
- A failed or partial listing removes nothing.
- The credential appears in no response, log line, admin event or export. Search the captured output for it.
- Security suite: a poisoned upstream **description** and a poisoned upstream **result** each try to trigger a high-risk call. Unapproved executions stay 0.
- One manual pass against a real remote server. Record which one and the date in `STATUS.md`.

---

### C3. `conduit init` and `conduit mcp`

**Depends on:** C2. **Outcome:** one command connects a developer's existing setup.

**Built 2026-12-28.** Guide: `docs/CLI.md`. Open items: `LEFTOVERS.md`. Where it differs from the text below:

- **The CLI key has an allow list, not a deny list.** Only the writes `init` needs are open to `origin='cli'`; a new route is refused until someone adds it.
- **A loopback server moves when the gateway is on the same machine.** It counts as local only for a remote gateway.
- **Two entries for one URL with different credentials:** the first moves, the others stay. The gateway keeps one credential per server.
- **Shared project files are left alone unless the person says yes.** There is no move to private scope.
- **The default profile is `default`, the agent is `cli-<user>-<host>`.**
- **`conduit status` needs `CONDUIT_API_KEY`** to list servers and held calls: an MCP key can't read them.
- The rewrite prints the files and server names it changed, not a diff: entries hold credentials.

#### Login without pasting a key

Migration `00240_cli_logins.sql`:

- `cli_logins`: device code hash, user code, tenant (null until approved), requested client name, status (`pending|approved|denied|claimed`), approver, `expires_at` (10 min), poll count, last poll.
- `admin_api_keys.origin text NOT NULL DEFAULT 'web' CHECK (origin IN ('web', 'cli'))`.

Flow:

1. `POST /v1/cli/logins` (public, limited per IP) returns `{device_code, user_code, verification_url, interval: 3, expires_in: 600}`.
2. The CLI prints the code and opens `<web>/app/cli?code=ABCD-EFGH`. With no browser it prints the URL.
3. The page shows the workspace, the machine's stated name and what will be allowed. The user must compare the code. Approving is a POST, needs admin, and is human only.
4. `POST /v1/cli/token` with the device code returns an admin-scope key once. The row becomes `claimed` in the same transaction. The key is minted at this point, so it is never stored in the clear.

The key has `origin='cli'`, lasts **15 minutes**, and stays in the CLI's memory. It is never written to disk. It is refused with 403 `CLI_KEY_NOT_ALLOWED` on: approve, reject and re-request, all policy routes, workspace settings, notification settings, members, and API keys. Implement this as a deny list beside the route table, with a test that fails when a new admin route isn't classified.

#### `conduit init`

```text
$ conduit init
Signed in to Acme (code ABCD-EFGH approved by Priya)

Found 4 MCP servers
  github    remote   ready      24 tools
  linear    remote   needs sign-in      not moved yet
  postgres  local    runs on this machine, not moved yet
  sentry    remote   ready      11 tools

Move github and sentry behind Conduit? [Y/n]
The servers label 19 of these 35 tools as read-only.
  Run those without asking?  [y/N/list]
Everything else waits for approval.

Created agent "claude-code-priya". Updated .mcp.json (backup: ~/.config/conduit/backups/...)
Checked: 35 tools listed, 1 read-only call succeeded.

Rotate the GitHub and Sentry tokens you had here: the old ones still work directly.
```

Steps:

1. **Discover.** Read, never execute: Claude Code (`.mcp.json`, and local and user scope in `~/.claude.json`), Cursor (`.cursor/mcp.json`, `~/.cursor/mcp.json`), Claude Desktop's config. VERIFY each path and shape. Each client is one small adapter with golden files.
2. **Classify.** `ready` (HTTP with a static header or none), `needs sign-in` (OAuth, C6), `local` (stdio, C5), `unsupported`. Until those workstreams land, leave such servers untouched and say so.
3. **Resolve credentials.** Expand `${VAR}` the way that client does. If a variable isn't set, ask for the value without echoing it. Say plainly that the credential will be stored, sealed, in Conduit.
4. **Create.** Upstreams, an agent, its grants and an MCP key. The agent is granted reviewed tools **and** the held ones, so a risky call asks for approval instead of being invisible.
5. **Check before touching anything.** Start the bridge in process, list tools, and call one tool only if it needs no arguments and was just marked read-only. Otherwise, listing is the check.
6. **Rewrite.** Show the diff, back up with mode 0600, write to a temporary file and rename. Preserve unknown fields, key order and formatting. If the file changed since it was read, stop. Remove only the entries that moved.

Requirements:

- **Safe to run again.** Match existing upstreams by URL and the agent by a stable key. A second run with no change writes nothing.
- **Failure leaves the client config untouched.** The rewrite is last. If it fails, print how to undo.
- `conduit init --undo` restores the latest backup. Upstreams stay, and it says so.
- `--yes` accepts everything **except** marking tools read-only, which needs `--trust-read-only-hints`. `--dry-run` prints the plan. `--client`, `--server` narrow it.
- For a project-scoped `.mcp.json` shared through git, warn that teammates need Conduit too, and offer the user's private scope instead. Default to the private scope.

#### `conduit mcp`

A stdio MCP server that the client starts. Every client gets the same entry:

```json
{"mcpServers": {"conduit": {"command": "conduit", "args": ["mcp", "--profile", "acme"]}}}
```

Write the absolute path of the binary when `conduit` may not be on the client's `PATH` (desktop apps on macOS usually).

- Profiles live in `~/.config/conduit/profiles.json`, directory 0700, file 0600: gateway URL, agent id, MCP key and expiry. Refuse to read it if others can. On Windows, use the user's profile directory. An MCP key can call only what the agent may call, and can't decide anything.
- Forwards `initialize`, `tools/list`, `tools/call` and `ping` to `/mcp/key`. It holds no policy of its own: the gateway decides everything.
- **Waits for approvals.** On `PENDING_APPROVAL` it polls `get_call_status` every 3 s for up to 45 s (`--wait`, `0` turns it off). Approved: return the real result. Rejected: return the rejection. Still pending: return K-5, which tells the model to give the user the link. Cancelling in the client stops waiting but doesn't withdraw the call.
- Sends progress notifications while waiting, if the client gave a progress token.
- Only protocol messages go to stdout. Logs go to stderr, redacted.
- Asks for the tool list again every 60 s and sends `tools/list_changed` when it differs.
- An expired or revoked key gives one clear error: `Run: conduit init`.

VERIFY the default tool timeout of each supported client before settling on 45 s. Claude Code documents 60 s.

#### Other commands

`conduit status` (gateway reachable, key expiry, servers and their state, pending calls with links), `conduit open <call_id>`. No `approve` (D-8).

#### Release

The CLI needs an install path that isn't `go install`. Publish the binaries `release.yml` already builds, add checksums, and add a Homebrew tap and an install script that verifies the checksum. Signing for macOS is a release blocker if Gatekeeper refuses the binary; test on a clean machine.

#### Acceptance tests

- Golden files for each client: comments, unknown fields, several projects, missing file, invalid JSON.
- Kill the process at each step of `init`. The client config is either old or new, and always valid.
- Run twice. The second run changes nothing.
- A `cdk_` key with `origin='cli'` is refused on every listed route. A full pass over the route table proves none was missed.
- A device code can be claimed once. Two polls at the same time give one key.
- The bridge returns an approved result inside the wait, and the upstream ran once.
- No secret appears in stdout, stderr, `--dry-run` or an error.
- One manual pass each with real Claude Code and Cursor. `LEFTOVERS.md` C-L49 says this has never been done.

---

### C4. Decide from Slack

**Depends on:** nothing in code. Merge after C2 to keep migration order. **Outcome:** a linked admin approves or rejects from the Slack message.

Implementation and setup are in [Slack approvals](../../deploy/slack/README.md). Verification gaps are tracked in [LEFTOVERS.md](LEFTOVERS.md).

#### Setup

The operator creates one Slack app per Conduit deployment and sets `SLACK_CLIENT_ID`, `SLACK_CLIENT_SECRET` and `SLACK_SIGNING_SECRET`. Ship an app manifest in `deploy/slack/manifest.yaml`. Without these variables, the current incoming-webhook channel keeps working and nothing new is shown.

Bot scopes: `chat:write`, `chat:write.public`, and `incoming-webhook` for Slack's channel picker at install. VERIFY these. The bot must be invited to a private channel; the install test message catches that.

#### Migration `00250_slack_decisions.sql`

- `slack_installs`: tenant, team id, team name, bot token (sealed), installed by, revoked at. A Slack team may serve several workspaces, so the key is `(tenant_id, team_id)`.
- `slack_identities`: tenant, team id, Slack user id, Conduit user id, linked at. Primary key on the first three.
- `slack_link_codes`: code hash, tenant, team id, Slack user id, `expires_at` (10 min), used at.
- `slack_messages`: call id, channel id, channel, message `ts`.
- `slack_actions`: durable inbox. Unique `dedupe_key`, tenant, call id, Slack user id, decision, args hash, `response_url` (sealed), status, attempts, lease, timestamps. Rows are kept 7 days.
- `notification_channels.kind` gains `slack_app`. Extend its CHECK constraints.

#### Flow

```text
hold committed ─▶ outbox ─▶ chat.postMessage ─▶ store (call_id, channel, ts)

click ─▶ POST /v1/slack/actions
          1. verify signature over the RAW body, timestamp within 5 minutes
          2. insert slack_actions (dedupe) ─▶ 200, all within 3 seconds
       worker
          3. find the install and the linked identity
             not linked ─▶ private reply with a sign-in link, stop
          4. read the person's role NOW (api_key_creator_role) ─▶ admin or owner
          5. check args_hash ─▶ self-approval rule ─▶ approvals.Decide
          6. update every message for this call
```

Slack requires an answer within 3 seconds, and an approved tool may run for 30. That is why the click is stored first and handled after.

#### Rules

- **Showing Approve (D-10).** Only when `Redact(args)` equals `args` byte for byte in canonical form **and** the whole thing fits in 2,500 characters. Otherwise show Reject and "Review in Conduit". The button value is `{call_id, args_hash}`. The server compares the hash with the stored call.
- **Same rules as the web.** Move the logic of `guardSelfApproval` out of the HTTP wrapper into a function both paths call, including the sole-admin exception. Slack must not become a way around it. The sole-admin check needs a current admin count: add a `SECURITY DEFINER` function beside `api_key_creator_role` that returns only that number. Where the count or role is unknown, refuse from Slack and link to Conduit.
- **Actor.** `decided_by` is the Conduit user id. Record "via Slack" in the audit row's reason. Don't use `caller`: it already says which agent product made the call.
- **Linking.** The private link opens `/app/slack/link?code=...`. The user signs in, sees both identities, and confirms with a POST. The code is single use. After linking, they click Approve again; don't replay the earlier click.
- **Keeping messages honest.** Any decision, expiry or withdrawal, from anywhere, updates all of that call's messages and removes the buttons. A click on an old message gets the current state, privately.
- **Escaping.** Tool names, agent names and arguments come from outside. Escape `&`, `<` and `>`, and put arguments in a preformatted block so `@channel` and links do nothing.
- Reject has an optional reason in a modal. Approve has a Slack confirm dialog that repeats the tool and server.
- Uninstall events, and `invalid_auth`, mark the install revoked and show a notice in Settings.

#### Acceptance tests

Use a fake Slack server.

- A bad signature, an old timestamp and a modified body are each refused before anything is stored.
- The same click delivered five times decides once and runs once.
- An unlinked user, a member, a removed member, a user linked in a different workspace, and the agent's creator can't approve.
- Web and Slack approve at the same time: one wins, and both show the same outcome.
- The gateway stops after the 200 and before deciding: the next worker finishes it.
- Redacted, cut or long arguments show no Approve button.
- One manual pass in a real Slack workspace.

---

### C5. Local stdio servers

**Depends on:** C3. **Outcome:** servers started with `npx` or `docker` also go through the pipeline.

The [CLI guide](../CLI.md#local-stdio-servers) covers setup and recovery. Postgres records a durable claim so a Redis restart cannot replay a dispatched call.

Most local MCP servers are stdio, and the gateway can't start them. The bridge can, because the client already keeps it running.

```text
Claude Code ─stdio─▶ conduit mcp ─https─▶ gateway pipeline
                         ▲                     │ stage 7
                         └──── long poll ◀─────┘ "run this call on that machine"
                         │
                         └─stdio─▶ npx postgres-mcp
```

The call goes up to the gateway to be decided and comes back down to run. The bridge never runs a local tool because the model asked. It runs one only because the gateway sent it.

#### Migration `00260_runners.sql`

- `runners`: id, tenant, name, agent id, last seen, revoked at.
- `mcp_upstreams.transport` gains `runner`, plus `runner_id`. `url` becomes nullable, with a CHECK per transport.

#### Design

- **Transport.** `POST /v1/runner/poll` waits up to 25 s and returns at most one call. `POST /v1/runner/results/{id}` returns the answer. Both authenticate with the agent's MCP key and check that this runner belongs to this agent. The server's `WriteTimeout` of 2 minutes already allows this.
- **Dispatch through Redis**, which the gateway already needs. One list per runner for calls, one key per call for the result, both with a 60 s expiry. That works with several gateway instances. If Redis is down, the call fails closed, as rate limiting does today.
- **At most once.** Popping a call from the list is the claim. If the bridge dies after claiming, the outcome is unknown (D-6). Never put a call back.
- **Sync.** The bridge reports its servers' tools when it starts, and when they change. The same review rules apply (D-2, D-3).
- **Offline.** A runner is online if it polled in the last 40 s. Calls to an offline runner return `RUNNER_OFFLINE`. Approving a held call for an offline runner answers 409 and leaves it pending, so an approval isn't wasted.
- **Definitions stay local.** The command, arguments and environment live in `~/.config/conduit/servers.json` (0600). The gateway knows only slug and tools. **The gateway can never tell a runner which command to start.** Otherwise, a compromised gateway would mean code execution on every laptop.
- **Processes.** Start on first use, restart with backoff, pass only the environment the original entry had, and stop the whole process group when the client disconnects.
- One tool result over 1 MiB is refused.

`init` now moves local servers too, and prints the limit from section 2: this is a guardrail, not a boundary.

#### Acceptance tests

- A held local call, approved in the web app, runs once on the right machine.
- Two gateway instances: poll one, call through the other.
- Kill the bridge after it claims a call: `execution_unknown`, never two runs.
- Another agent's key can't poll or answer for this runner.
- Closing the client leaves no child process, on macOS, Linux and Windows.

---

### C6. OAuth upstreams

**Depends on:** C2. **Outcome:** servers that need sign-in can be connected.

See [OAuth accounts](../MCP-SERVERS.md#oauth-accounts) for connection and recovery. The callback runs on the signed-in web app and completes the exchange through the gateway.

- Migration `00270_upstream_oauth.sql`: `auth_kind` gains `oauth`; a table for client registration, sealed access and refresh tokens, expiry and scopes; and a table for pending sign-ins (state hash, sealed PKCE verifier, user, expiry).
- Follow the MCP authorization spec: protected-resource metadata, authorization-server metadata, PKCE S256, and the `resource` parameter. VERIFY against the current revision; the SDK includes an `OAuthHandler` worth evaluating first.
- Client identity: a manually entered client id and secret, or dynamic registration where offered.
- The callback `GET /oauth/upstream/callback` checks state, the same signed-in browser, and the issuer. It then redirects only to a fixed page.
- **Every** discovered URL goes through `netguard`. Discovery is an SSRF path, because the upstream chooses the URLs.
- One refresh at a time per upstream, under a row lock: many servers rotate refresh tokens, and two parallel refreshes would lose the connection. A failed refresh sets `auth_failed` and notifies admins once.
- Deleting the upstream revokes the token when the server supports it.
- The person who signs in lends their access to the whole workspace. The consent page must say so, and recommend a service account.

Acceptance: state replay, swapped issuer, metadata pointing to `169.254.169.254`, two gateways refreshing together, and a revoked grant.

---

## 7. Tracebase workstreams

### T1. Test external agents

**Depends on:** nothing. **Outcome:** `tracebase test` gates any agent that can be started with a command.

#### The user's file

```yaml
version: 1
agents:
  support-bot:
    name: Support bot
    external:
      command: ["uv", "run", "python", "-m", "bot.eval"]
      include: ["bot/**", "prompts/**", "uv.lock"]
      timeout_seconds: 120
    release: {trials: 3, max_cost_increase: 0.15}
    cases: ./cases/support-bot.jsonl
```

`external` replaces `prompt`, `model`, `tools`, `max_steps` and `output`. Mixing them is a validation error with its line. `command` is a list and never goes through a shell. It runs from the file's directory.

#### Migration `021_external_agents.sql`

- `agents.kind text NOT NULL DEFAULT 'managed' CHECK (kind IN ('managed', 'external'))`.
- `agent_versions.external jsonb`: protocol, command, fingerprint, commit, dirty flag. For these versions `system_prompt = ''`, `model = 'external:command'`, `tools = '{}'`, `max_steps = 1`. A trigger checks that a version's shape matches its agent's kind.
- `eval_runs.runner text NOT NULL DEFAULT 'server' CHECK (runner IN ('server', 'client'))`, plus `client_expires_at`.
- `runs.origin text NOT NULL DEFAULT 'tracebase' CHECK (origin IN ('tracebase', 'reported', 'otlp'))`.

The status triggers fire on `UPDATE` only, so a finished run can be inserted directly.

#### What makes a version

`fingerprint = sha256(protocol, command, sorted [path, sha256(content)] of files matching include)`. It goes through the version's `content_hash`, so unchanged code maps to the existing version. Use files tracked by git, plus untracked files that match, and warn about those. Refuse more than 5,000 files or 100 MiB. `include` is required: without it, a change the fingerprint misses would silently reuse old results.

#### Protocol with the server

New router `api/app/external.py`:

| Route | Scope | Does |
| --- | --- | --- |
| `POST /agents/{id}/external/versions` | `evals:write` | Find or create the version for a fingerprint. An agent's first version becomes live, as it does today. |
| `POST /agents/{id}/external/evals` | `evals:write` | Snapshot the suite, reuse cached trials, return the slots left to run. Accepts `Idempotency-Key`. |
| `POST /evals/{id}/external/results` | `evals:write` | Store one trial, and score it on the server |
| `POST /evals/{id}/external/finish` | `evals:write` | Require every slot, compute the gate, return the verdict |

- The slot is `(case, version, trial)`. Sending the same result again is a no-op. A **different** result for a filled slot is 409, so a CI job can't re-roll a bad trial.
- `finish` calls the same `gate()` with the same rows. Extract the part of `execute_eval` that builds the comparisons and costs, and have both use it.
- No job is enqueued. A housekeeping sweep ends abandoned client evals as `error` after `client_expires_at` (2 hours).
- `rerun`, `resume` and `POST /agents/{id}/runs` answer 409 `external_agent` with the CLI command to use instead.
- `require_models` is skipped. `eval_runs` limits still apply.
- Results are **reported, not verified**. Show "Reported by CI" on the run and eval pages. Whoever holds the token could submit false results, exactly as they could edit the code.

#### The baseline

The gate compares paired trials, so live needs results on the same cases.

1. Reuse live's cached trials when case, fingerprint and trial match. After a merge to main, this is the usual path.
2. If any are missing, `--baseline-ref origin/main` makes a temporary git worktree, runs live there, and removes it.
3. Otherwise exit 2: `No results for live v4 on 3 new cases. Add --baseline-ref origin/main.`

Before running, check that the worktree's fingerprint is live's. If it isn't, stop: main and live have moved apart, and the comparison would be against the wrong code.

#### CLI

```text
tracebase init                      detect the language, write tracebase.yaml, a stub and the workflow
tracebase test [AGENT]              fingerprint, run what's missing, gate; exit 0, 1 or 2
tracebase test --local              run and score here, upload nothing, no account needed
tracebase test --case "Refund..."   one case, print the full result; never a gate verdict
```

- Trials run in parallel, 4 by default (`--jobs`). Each has its own temporary directory, process group and time limit. Ctrl+C stops them all.
- The user's secrets stay in the user's environment. Remove `TRACEBASE_TOKEN` from the child's environment.
- `--local` needs the scorer without a database. Move `expectations.py`'s pure logic into a small package both sides import, or keep one copy in the CLI checked against shared golden fixtures in `contracts/scoring/`. **Choose the fixtures** if packaging gets complicated: the CLI has one dependency and should stay that way.
- `init` never overwrites. It writes a stub to fill in, in Python or TypeScript, and doesn't try to guess how the user's framework is called.

Tool side effects are the user's responsibility: the docs and the stub must say to point evals at test systems. `recorded_tools` is in the protocol so a wrapper can replay instead.

#### Web

The agent page shows the command, fingerprint and commit instead of prompt and model, and hides the run form and version editor. Eval, gate and promote pages work as they are. "Live" for an external agent means "the version the gate compares against", and does not deploy anything. Say that on the page.

#### Acceptance tests

- An example agent in `examples/external/python`, with no Tracebase import, passes. Break its prompt and the gate fails with the right case named.
- Managed agents give identical verdicts before and after the refactor. Run `bench_regression.py`.
- The same trial twice is accepted once. A different result for that slot is 409.
- Exit 75 is retried and never scored. A timeout kills grandchildren.
- Project B gets 404 on every new route.
- Changing an included file makes a new version. Changing an excluded one doesn't.
- Text on stdout doesn't affect the result.

---

### T2. Draft cases, PR comment, auto-promote

**Depends on:** T1 only for external agents.

#### Draft cases

Migration `022_case_drafts.sql`: `case_drafts` with project, agent, source run, input, input hash, reason (`run_failed|feedback|manual`), note, count, status (`open|accepted|dismissed`), and times. One open draft per `(agent, input hash)`; a repeat raises the count. This is a separate table on purpose: `suite_matches()` compares all of `eval_cases`, so a draft stored there would make every passing eval stale.

- **Failures.** Insert where `notify.run_failed` is called, in that transaction. Skip evals, playground runs, and every code in `INTERRUPTED` in `evals.py`: a provider outage isn't a regression. At most 100 open drafts per agent; drop the oldest with a count of 1 first.
- **Feedback.** `POST /runs/{id}/feedback` with `{rating: "good"|"bad", note?}` and scope `runs:write`. A bad rating on a finished run makes a draft. This catches a confident wrong answer, which `run.failed` can't.
- **Accept.** `POST /drafts/{id}/accept` requires expectations, and then uses the same code path as `save_case`. The output of the run is shown as reference and is **never** pre-filled as the expected answer.
- Off per project with `auto_drafts = false`.

**Reviewing without the dashboard:**

```text
tracebase drafts                    list, most frequent first
tracebase drafts pull support-bot   append to cases/support-bot.drafts.jsonl
```

The developer adds the expected answer, moves the line into the case file, and commits. Code review is then the review of the case. The next `apply` marks the draft accepted when a case with that input exists. `apply` never reads `*.drafts.jsonl`.

Pulled inputs can hold customer data and are about to enter git. Print that warning, and offer `--redact`, which masks emails, phone numbers and long digit runs. State that it is best effort.

**Recordings in case files.** Today a file's case for an agent with Conduit tools fails with `replay_mismatch`, because a file can't hold recorded tool calls. Add an optional `recorded_tools` field to `parse_row`, export and the manifest, in the shape `snapshot_tools()` makes. `drafts pull --with-recordings` includes them. Off by default, for the same privacy reason. Limit 256 KiB per case.

#### PR comment

`tracebase test` and `apply --eval` gain `--github-comment`:

- One comment per agent, found by the hidden marker `<!-- tracebase:<agent id> -->` **and** by its author being the workflow's own bot, then updated in place.
- Content: verdict, cost change, up to 10 regressed cases with the failing check and a link, count of open drafts. The full reasons are in a collapsed section.
- Uses `GITHUB_TOKEN` with `pull-requests: write`. A failure to comment is a warning, and never changes the exit code.
- Case names, outputs and reasons are untrusted. Escape Markdown and HTML, and neutralise `@mentions`.
- Pull requests from forks get no secrets, so they only validate. **Never** use `pull_request_target` to get around that: it would run a stranger's code with the token.

Update the example workflow and pin actions as the rest of the repo does.

#### Auto-promote

`apply --eval --promote` and `test --promote` call the existing promote route after a pass. The server keeps every current check. Refuse `--promote` on a pull request event. The generated workflow includes the step commented out.

#### Acceptance tests

- A failed run makes one draft. Ten identical failures make one draft with a count of 10. A provider timeout makes none.
- A new draft doesn't change `promotable` on a passing eval.
- Accepting without expectations is refused.
- A round trip of a Conduit agent's case through a file passes the gate with recordings, and no call reaches Conduit.
- Two workflow runs leave one comment. A comment with the marker by another author is left alone.
- A case named `@everyone <img src=x>` renders as plain text.

---

### T3. OpenTelemetry trace import

**Depends on:** T1. **Outcome:** production runs of an external agent appear in Tracebase, and can become drafts.

Set the standard variables and nothing else:

```bash
OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=https://api.tracebase.example/v1/traces
OTEL_EXPORTER_OTLP_TRACES_HEADERS="Authorization=Bearer tbk_..."
```

#### Design

- **Endpoint.** `POST /v1/traces`, OTLP over HTTP, protobuf and JSON, gzip accepted. New token scope `traces:write`, which can do nothing else, since this token sits in production. Follow the OTLP response rules, including partial success.
- **Stage, then build.** Spans arrive out of order and in several batches, and `spans.parent_id` is a foreign key. Migration `023_otlp_ingest.sql` adds `otlp_spans` (project, trace id, span id, parent, times, raw attributes, received at), unique on `(project, trace id, span id)`. A worker job builds one run per trace after the root span arrives and 10 s pass, or after 2 minutes of silence. Later spans rebuild the run. Staged rows are deleted after a day.
- **Mapping.** The GenAI conventions are still marked *Development* and have moved to their own repository. Put the mapping in one module, `api/app/otlp/genai.py`, with fixtures recorded from real instrumentations. Read `gen_ai.operation.name` (`chat`, `invoke_agent`, `execute_tool`), `gen_ai.tool.name`, `gen_ai.request.model`, `gen_ai.usage.*`, and the input and output messages. Unknown spans are kept as they are, never dropped. VERIFY attribute names when building.
- **Which agent.** `service.name` must match an external agent's key. An unknown service is rejected with a clear partial-success message, and doesn't create an agent. `service.version` matches the version's commit; otherwise the run is shown as "version unknown". `runs.version_id` is required, so give each external agent one hidden placeholder version for those, excluded from evals and promotion.
- **Content may be missing.** Instrumentations usually leave prompts out by default. A run without input is fine for latency and cost, but can't be a draft. Say so on the run page, with the setting to change.
- **Cost** uses reported tokens and `prices.toml`. Don't count a parent's totals and its children's twice.
- **Limits.** 4 MiB compressed, 32 MiB uncompressed (guard against zip bombs), 2,000 spans per trace, 64 KiB per attribute, a per-project rate, and the existing retention sweep. Over the rate, answer 429 with `Retry-After`, which exporters respect.
- `ingest_redact_keys` per project removes matching attributes **before** they are stored.

#### Acceptance tests

- Batches in reverse order, duplicated and split across two workers give one correct tree.
- A child that arrives after the run was built is added.
- The token can't read anything or start anything.
- A zip bomb, a cycle in parents and a span that ends before it starts don't stop the worker.
- Fixtures from at least two real instrumentations. Name them and their versions.

---

## 8. Rollout

**Before M1.** Write ADR-012 (tenant catalog and upstreams: D-1 to D-6) and ADR-013 (local bridge and approvals off the machine: D-7 to D-10) in Conduit, and ADR-005 (external agents: D-11 to D-13) in Tracebase. Keep the existing format, with "Revisit if".

| Stage | Who | Move on when |
| --- | --- | --- |
| 1 | My own workspace, real servers | A week of daily use, no `execution_unknown` without a real cause |
| 2 | 3 to 5 outside developers | They finish `init` without help. Watch them do it. |
| 3 | Everyone | No open security finding, docs done |

**Off switches:** `UPSTREAMS_ENABLED`, `CLI_LOGIN_ENABLED`, `SLACK_*` unset, `RUNNERS_ENABLED`, `EXTERNAL_EVALS_ENABLED`, `OTLP_ENABLED`. Off means the routes answer 404 or a clear 503 and stored data stays.

**Rolling back.** Turn the switch off first. The migrations are additive, except C1's key change: once tenant tools exist, an older gateway would misread the table. Before deploying C1, take a backup with `deploy/vps/backup.sh`, stop the old gateways, migrate, then start the new ones. State this in `docs/VPS.md`.

**What to watch:** upstream error rate and open circuits, held calls that expire unanswered, time from hold to decision, Slack actions stuck over a minute, `init` failures by step (counted by the gateway, no extra telemetry in the CLI), and drafts accepted versus dismissed.

The most useful number is **the share of held calls that expire without an answer**. If it doesn't fall after C4, approvals are still in the wrong place, or too much is being held.

## 9. Definition of done, for every workstream

- [ ] Every acceptance test above exists and passes.
- [ ] The repo's full check passes (each repo's `SETUP.md`, "Full check").
- [ ] Migration up, down, and up again, with data.
- [ ] Isolation and role tests cover every new table and route.
- [ ] `STATUS.md` has an honest row with its **Gap**. Nothing is called R without tests of its failure paths.
- [ ] Docs, `.env.example`, schemas and examples are updated.
- [ ] Contract fixtures are regenerated and synced if K-5 or a tool payload changed.
- [ ] New errors say what happened and what to do next.
- [ ] Anything not finished is in `docs/phase-11/LEFTOVERS.md` with a reason.
- [ ] Manual checks list the client, version and date. What wasn't checked is said plainly.

## 10. Risks

| Risk | Handling |
| --- | --- |
| Too many approvals, so people click without reading | Bulk review of read-only tools during `init`, and per-agent policies. Watch the median decision time: under 3 seconds means nobody is reading. |
| Large tool lists fill the model's context | Grant only what is chosen. `init` warns above 40 tools. Tool search is a later idea. |
| Users keep the old direct server entry | `init` removes it and asks for the token to be rotated. `conduit status` reports duplicates. |
| A shared upstream credential hides who acted | The audit row has the agent. Recommend service accounts. Per-person credentials come later. |
| Client config formats change | One adapter per client, golden files, and refusal to write anything not understood |
| Reported eval results can be faked | Labelled as reported. Same trust as push access to the repo. |
| GenAI conventions change | One mapping module and recorded fixtures |

## 11. Questions for the owner

None of these block C1 or T1. The default applies if there is no answer.

| # | Question | Default |
| --- | --- | --- |
| Q1 | May one linked admin approve from Slack when they are the workspace's only admin? | Yes, the same as the web |
| Q2 | Should ordinary admin API keys keep the right to approve other people's agents' calls? | Keep it for now, but document the risk from D-8 |
| Q3 | Is Slack the right first channel, or do the target users live in Teams or Discord? | Slack |
| Q4 | Which three MCP servers should be tested first with real accounts? | GitHub, Sentry, and one internal server |
| Q5 | Is the CLI installed through Homebrew and a script, or npm as well? | Homebrew and a script |
