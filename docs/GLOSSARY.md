# Glossary

The words Conduit and Tracebase share, so the two products (and their docs) mean
the same thing by them. Tracebase keeps the same list in its `docs/GLOSSARY.md`.

**Workspace.** One customer's space: its people, agents, documents, grants,
policies and audit log. Conduit's API calls it a tenant (`tenant_id`); the UI
says workspace. A Tracebase workspace connects to one Conduit workspace (and a
Tracebase agent may use its own Conduit agent in it).

**Agent.** A machine identity that calls tools through the gateway with client
credentials or an MCP key. In Tracebase, an agent is the thing being built and
evaluated; it calls Conduit as a Conduit agent.

**Grant.** Permission for one agent to call one tool. Without it the call is
`DENIED`.

**Held.** A high-risk call that Conduit stopped before running, waiting for a
person: the gateway answered `PENDING_APPROVAL` with a `call_id`. Tracebase shows
it as "Held in Conduit". Its status is `pending` until one of the outcomes below.

**Approved.** A person allowed a held call; Conduit then runs it once and stores
the result (`executed: true`). The calling agent reads it with `get_call_status`.

**Rejected.** A person refused a held call. It never runs. (Tracebase's own
reviewers "deny" its local tools; a Conduit outcome is always "rejected".)

**Expired.** Nobody decided before the hold's `expires_at`. It never runs.

**Withdrawn.** The agent that made a held call took it back with `withdraw_call`
before anyone decided, for example because its Tracebase run was cancelled. It
never runs.

**Final.** A status that will not change again: approved and run, rejected,
expired or withdrawn.

**Trace.** The calls one agent run made. Tracebase sends its run id as
`_meta.trace_id` and the run's page as `_meta.trace_url`; Conduit's audit log can
be filtered by it.

**Connection string.** `conduit-connect:v1:` followed by base64url JSON with the
gateway URL, web URL, client ID and secret: what Conduit shows once for a new
agent and Tracebase accepts in its Conduit settings.
