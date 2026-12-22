# Connecting Tracebase to Conduit

Tracebase (the agent harness) can use Conduit's governed tools. Its agents call
Conduit over MCP as a Conduit agent, and every call goes through Conduit's pipeline:
grant check, tenant scope, argument validation, rate limit, risk gate and audit.
Approval happens in Conduit only. Tracebase never approves a Conduit call itself.

## 1. Create the agent Tracebase will act as

In the admin UI: **Agents → New agent**, then grant it the tools Tracebase should
see (**Grants**). The client secret is shown once.

For local development, `seed-agent` does the same in one step. It creates
`tracebase-demo` in the `acme` tenant with the four demo tools and prints the
credentials as JSON:

```bash
cd gateway
go run ./cmd/seed-agent                      # DATABASE_URL defaults to the dev database
go run ./cmd/seed-agent -grants search_documents,get_passage   # a narrower agent
```

Running it again revokes the earlier `tracebase-demo` and issues new credentials,
because a secret is stored only as a hash. Never point it at a production database.

## 2. Connect from Tracebase

In Tracebase, open **Settings → Conduit** and enter:

| Field | Local value | Notes |
| --- | --- | --- |
| Gateway URL | `http://localhost:8001` (`http://host.docker.internal:8001` from Tracebase's container) | What Tracebase's server calls. Private addresses need `CONDUIT_URL_ALLOW_PRIVATE=true` on Tracebase. |
| Web URL | `http://localhost:3001` | Links only: approvals and audit. |
| Client ID / secret | from step 1 | Sealed at rest in Tracebase; never shown again. |

**Test** fetches a token and lists the granted tools. A Tracebase version then lists
them as `conduit.<tool>` (models see `conduit__<tool>`). `get_call_status` is never
offered to a model; Tracebase uses it itself.

## 3. What happens on a call

- **Auth:** `POST /oauth/token` (client credentials) returns a 10-minute EdDSA token
  with `aud=conduit`. Tracebase caches it and fetches a new one once on a 401.
- **Call:** stateless JSON-RPC on `/mcp`, with no initialize. `_meta.trace_id` is the
  Tracebase run id, so `GET /v1/audit?trace_id=<run id>` (or the Audit page with
  `?trace_id=`) shows every call one run made.
- **Refusals** (`DENIED`, `INVALID_ARGS`, `RATE_LIMITED`, `NOT_FOUND`, `ERROR`) come back
  as tool errors with `{code, message, audit_id}`. The model reads them and the
  run goes on.
- **High-risk calls** (`reset_password`) return `PENDING_APPROVAL` with a `call_id`.
  Tracebase parks the run and polls `get_call_status` (5 s, doubling to 60 s). It
  never resends the call: after a decision, an identical call opens a new hold.
  A person approves or rejects on the **Approvals** page (`/app/approvals#call-<call_id>`).
  - approved and executed: the stored result becomes the tool output, and the run resumes.
  - rejected or expired: the model gets a `REJECTED` tool error.
  - approved but not executed for over a minute: Tracebase fails the call as `conduit_stuck`.

## 4. Evals make no Conduit calls

Tracebase's eval trials replay the Conduit outputs recorded in the run a case came
from. A trial that would need a call that was never recorded fails with
`replay_mismatch` and blocks promotion. So evals add no audit rows and hold no calls.

## Contract

ADR-004 (machine auth and the pipeline) and ADR-006 (`get_call_status`). Tracebase's
side is described in its `docs/PHASE-5-PLAN.md` and `api/app/conduit/`.
