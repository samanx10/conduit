# Connecting Tracebase to Conduit

Tracebase (the agent harness) can use Conduit's governed tools. Its agents call
Conduit over MCP as a Conduit agent, and every call goes through Conduit's pipeline:
grant check, tenant scope, argument validation, rate limit, risk gate and audit.
Approval happens in Conduit only. Tracebase never approves a Conduit call itself.
Words used here (workspace, held, approved, rejected, expired, withdrawn) are
defined in [GLOSSARY.md](GLOSSARY.md).

## 1. Create the agent Tracebase will act as

In the admin UI: **Agents → New agent**, then grant it the tools Tracebase should
see (**Grants**). The client secret is shown once, together with a **connection
string** (`conduit-connect:v1:…`) that carries the gateway URL, the web URL, the
client ID and the secret, and an **Open in Tracebase** link that fills Tracebase's
form for you.

For local development, `seed-agent` does the same in one step. It creates
`tracebase-demo` in a workspace with the four demo tools and prints the
credentials as JSON:

```bash
cd gateway
go run ./cmd/seed-agent -tenant acme                       # DATABASE_URL defaults to the dev database
go run ./cmd/seed-agent -tenant acme -grants search_documents,get_passage   # a narrower agent
```

It checks the workspace id and the tool names before writing anything. Running it
again revokes the earlier `tracebase-demo` and issues new credentials, because a
secret is stored only as a hash. Never point it at a production database.

With the joint stack (Tracebase's `deploy/joint/up.sh`), use
`deploy/joint/up.sh seed <workspace id>`, which runs the seeder inside the gateway
container.

## 2. Connect from Tracebase

In Tracebase, open **Settings → Conduit** and paste the connection string (or
follow **Open in Tracebase**, which lands on `…/app/settings#conduit=<string>`;
the string stays in the browser and is cleared from the address bar). You can
also type the fields:

| Field | Local value | Notes |
| --- | --- | --- |
| Gateway URL | `http://localhost:8001` (`http://host.docker.internal:8001` from Tracebase's container) | What Tracebase's server calls. A pasted `/mcp` or `/oauth/token` is trimmed off. Inside Docker, `localhost` is the Tracebase server itself. Private addresses need `CONDUIT_URL_ALLOW_PRIVATE=true` on Tracebase. |
| Web URL | `http://localhost:3001` | Links only: approvals, grants, documents and audit. |
| Client ID / secret | from step 1 | Sealed at rest in Tracebase; never shown again. Leave the secret empty to keep the saved one. |

**Test and save** fetches a token and lists the granted tools before anything is
saved, and says which field is wrong if that fails (a URL that isn't a Conduit
gateway, credentials Conduit rejects). **Save anyway** keeps the values for later.
Tracebase then shows the connection's health, such as "Connected · credentials
rejected 3 min ago" after a revoked agent, in Settings and in the version form.

A Tracebase version lists the granted tools as `conduit.<tool>` (models see
`conduit__<tool>`). `get_call_status` and `withdraw_call` are never offered to a
model; Tracebase uses them itself. Tracebase reads each tool's risk from
`_meta["conduit/risk"]` (falling back to `readOnlyHint`), and freezes the tool
specs into the version: if Conduit's tools change later, the agent page says
"Conduit tools changed since vN" and offers a one-click refresh into a new version.

**Load the sample agent** checks first that the agent is granted the sample's tools
(otherwise it lists what to grant, with a link to Conduit's Grants page, or offers a
search-only variant) and that Conduit's sample documents are loaded (it searches
for `INV-5512`).

### One Conduit agent per Tracebase agent

By default every Tracebase agent in a workspace calls Conduit as the workspace's
Conduit agent. On a Tracebase agent's page, **Use a dedicated Conduit agent** gives
that agent its own connection (paste another connection string), so its grants and
audit trail are its own. Tracebase uses the agent's connection when it has one and
the workspace's otherwise.

## 3. What happens on a call

- **Auth:** `POST /oauth/token` (client credentials) returns a 10-minute EdDSA token
  with `aud=conduit`. Tracebase caches it, refreshes it a little before it expires
  (with jitter), and fetches a new one once on a 401.
- **Call:** stateless JSON-RPC on `/mcp`, with no initialize. Every tool call's
  `_meta` carries:
  - `trace_id`: the Tracebase run id, so `GET /v1/audit?trace_id=<run id>` (or the
    Audit page with `?trace_id=`) shows every call one run made;
  - `trace_url`: the run's page in Tracebase, shown to approvers next to the call;
  - `caller`: `{product: "tracebase", agent, version}`;
  - `idempotency_key`: `<run id>:<step>:<index>`, the same on a retry of that call.
  `get_call_status` and `withdraw_call` carry the `trace_id` only.
- **Retries:** a low-risk call is retried up to three times on connection errors and
  502/503/504. A high-risk call is retried only when it never left Tracebase (a
  connection error before sending). A 429 with `Retry-After` of 5 s or less is
  waited out once; longer is a `conduit_rate_limited` error.
- **Refusals** (`DENIED`, `INVALID_ARGS`, `RATE_LIMITED`, `NOT_FOUND`, `ERROR`) come back
  as tool errors with `{code, message, audit_id}`. The model reads them and the
  run goes on.
- **High-risk calls** (`reset_password`) return `PENDING_APPROVAL` with a `call_id`.
  Tracebase parks the run and polls `get_call_status` (5 s, doubling to 60 s; at
  most every 15 s while someone has the run page open, which also has **Check
  Conduit now**). It never resends the call: after a decision, an identical call
  opens a new hold. A person approves or rejects on the **Approvals** page
  (`/app/approvals#call-<call_id>`).
  - approved and executed: the stored result becomes the tool output, and the run resumes.
  - rejected, expired or withdrawn: the model gets a `REJECTED` tool error, and
    Tracebase records the hold as rejected (or expired, withdrawn).
  - approved but not executed for over a minute: Tracebase fails the call as `conduit_stuck`.
- **Cancelling in Tracebase:** a held call whose run is cancelled is withdrawn with
  `withdraw_call`, so it leaves Conduit's queue. Tracebase retries the withdrawal
  if Conduit can't be reached and shows the outcome on the run page. If the call
  was already approved, the run page says so.
- **Disconnecting** Conduit in Tracebase asks first, naming the runs waiting on
  Conduit; it then resolves those holds as disconnected and tries once to
  withdraw each with the old credentials.

## 4. Evals make no Conduit calls

Tracebase's eval trials replay the Conduit outputs recorded in the run a case came
from. A trial that would need a call that was never recorded fails with
`replay_mismatch` and blocks promotion. So evals add no audit rows and hold no calls.
The eval cache key includes the frozen tool specs, so a refreshed version is
evaluated again. Runs whose Conduit calls failed for passing reasons (a timeout, a
503) can't be saved as cases.

## 5. Testing the two together

- **Contract fixtures:** `contracts/mcp` holds what the gateway sends for each
  exchange Tracebase relies on, written by `gateway/internal/server/contract_test.go`
  (see `contracts/mcp/README.md`). Tracebase serves copies of them from its
  stand-in gateway, and its joint workflow fails if the copies drift.
- **An admin key for scripts:** `CONDUIT_DEV=1 go run ./cmd/mint-dev-token -tenant
  <workspace id>` prints a one-hour admin API key as JSON (`-ttl`, at most a week).
  It refuses to run without `CONDUIT_DEV=1`. The joint stack's
  `deploy/joint/up.sh token <workspace id>` runs it in the gateway container.
- **The joint workflow:** Tracebase's `.github/workflows/joint.yml` (nightly and by
  hand) builds both stacks, seeds an agent, the sample documents and an admin key,
  and runs Tracebase's live test against the real gateway.

## Contract

ADR-004 (machine auth and the pipeline), ADR-006 (`get_call_status`) and the
Phase 8 contracts K3 (call `_meta`, `withdraw_call`, risk `_meta`) and K4 (the
connection string). Tracebase's side is in its `api/app/conduit/`.
