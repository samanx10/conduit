# Leftovers and documented blockers (non-deployment)

Written 2026-12-23 before Phase 8 (sources: `STATUS.md`, `docs/AUDIT-PROGRESS.md`, in-code
`STUB` / `Day N` markers, Tracebase's STATUS, AUDIT-PROGRESS and handoff, and the leftover-kind
findings of [AUDIT.md](AUDIT.md)). **Updated 2026-12-24 after the Conduit merge
(`phase-8/merge`: W1 to W5 and W9's Conduit side)** with what shipped.

Status values:
- **Shipped (W<N>)**: done in Phase 8 and merged on `phase-8/merge`
- **Partly shipped**: what is left is stated
- **Deferred**: not done, with the reason
- **Tracebase (W<N>)**: scheduled for the Tracebase workstreams (W6 to W8, W9's Tracebase
  side); their outcome is recorded in Tracebase's repo, not here

## Conduit

| # | Item | Source | Status | Notes |
| --- | --- | --- | --- | --- |
| C-L1 | hashing-v1 is lexical, and the evidence gate refuses 9/22 answerable questions | STATUS gap 1, C4 | **Partly shipped (W5)** | Local `embedder` (leaf-ir-768) and a calibrated per-space gate: unanswerable refused 18/18 and vector recall@5 1.000, but 15/32 answerable questions still refused (calibrated in-sample). Next: a reranker or an answer-model check |
| C-L2 | Embeddings are a platform setting; no per-tenant model | STATUS gap 4, C2, ADR-007 | **Shipped (W5)** | `embedding_spaces`, re-embed jobs and CLI, BYOK OpenAI-compatible and Gemini spaces. BYOK gates are placeholders (no key in CI) |
| C-L3 | Filtered HNSW starves small tenants (no iterative scan) | ADR-008, CBE-04 | **Shipped (W5)** | Iterative scan, `ef_search` 100, starvation test |
| C-L4 | Approvals have no roles; creator can approve own agent's calls | STATUS gap 2, C9, CBE-09 | **Shipped (W1 + W3)** | Owner/admin/member; approve is admin; self-approval guard and policy |
| C-L5 | At-most-once gap: approved then crashed means "approved, no result" forever | STATUS gap 2, C9, CPR-18 | **Shipped (W3)** | `executing` and `execution_unknown` plus sweeper; verified by Go tests, not by killing a live gateway |
| C-L6 | Any member can set the BYOK key | STATUS C4 | **Shipped (W1)** | admin+ only |
| C-L7 | `decided_by` is the user id, not a name | STATUS C9, CUX-10 | **Shipped (W3)** | Name and email stored at decide time |
| C-L8 | Web tokens carry no `groups` claim | STATUS gap 5, CPR-11 | **Shipped (W1)** | Better Auth teams as groups |
| C-L9 | No per-upload ACL field | STATUS C1 | **Shipped (W4)** | "Visible to" on upload (the caller's teams) and `PATCH /acl` (every workspace team, lock-out refused) |
| C-L10 | No UI or API reads the deletion trace | STATUS C1, CPR-19 | **Shipped (W4)** | |
| C-L11 | PDFs have no heading detection | STATUS C2, CPR-21 | **Shipped (W4)** | Outline or font heuristics |
| C-L12 | A summarised refusal's args and trace id aren't kept | STATUS C10, CD-014, CPR-20 | **Shipped (W3)** | Capped ring of 10 |
| C-L13 | Lazy expiry writes no audit row | STATUS C10, CBE-08 | **Shipped (W3)** | Background expirer |
| C-L14 | Ingest worker doesn't refuse to start as the owner | STATUS gap 8, CD-013 "Left", CBE-14 | **Shipped (W4)** | Plus reconnect and SIGTERM handling |
| C-L15 | No re-ingest route | CD-010 note, CBE-20 | **Shipped (W4)** | |
| C-L16 | Onboarding "Load demo corpus" stub (`STUB (Day 1)`) | `web/app/onboarding/page.tsx`, CUX-01 | **Shipped (W4)** | |
| C-L17 | Stale `Day 1` / `Day 5` comments; unused RefreshWhileActive and FilteredList | CUX-26 | **Shipped (W1/W3/W4)** | |
| C-L18 | Quality report near-duplicates are exact-after-normalisation, not fuzzy | STATUS C3 | **Deferred** | Low user impact. Content-hash dedupe (W4) covers the common case |
| C-L19 | Injection suite uses a scripted agent, not a model | STATUS gap 3 | **Deferred** | Needs live model calls (out of scope). The scripted worst case stays the gateway's proof |
| C-L20 | Revoke committing while a tool is already running can't stop that run | CD-005 "Left by design" | **Deferred (by design)** | Bounded by `executeTimeout` 30 s; documented |
| C-L21 | Per-IP auth limits need one proxy that sets X-Forwarded-For | STATUS Human auth, WEB-3 | **Deferred (deployment)** | Proxy topology is a hosting concern |
| C-L22 | Compose redis comment "Not used until the MCP pipeline lands" is stale | XDX-19 | **Shipped (W5)** | |
| C-L23 | README `uv run python -m ingest.seed acme` errors (needs `--tenant`); "either side links to the other" claim | XDX-19 | **Shipped (merge)** | README rewritten from the merge notes; the link claim is now true |
| C-L24 | Custom tools: upstream MCP server proxy | CPR-02, CBE-06 | **Deferred** | The `http` tool type (W2 P3, CPR-02) was not started either: the catalog is still the four built-in tools. Top of the next phase |
| C-L25 | Per-agent and per-grant rate limits | CPR-25 | **Deferred** | Global limits are adequate at current scale; schema change touches the hot path |
| C-L26 | Audit monthly partitioning | CBE-18 | **Deferred** | Indexes plus retention prune are enough for now; partitioning an append-only, trigger-guarded table needs its own design |
| C-L27 | Shared UI kit with Tracebase | XDX-25, STATUS ("`../kit` no longer synced") | **Deferred** | High churn across both apps. Phase 8 adds an auth-file drift check (W8) instead |
| C-L28 | Drop `chunks.embedding` column | EMBEDDINGS-RESEARCH 4.12 step 6 | **Deferred** | `00210` not written: other suites' fixtures and tools still write `chunks.embedding` (a compat trigger copies them into space 0). Move those writes to `chunk_embeddings`, then drop the trigger, its function and the column |
| C-L29 | A real provider call from this repo (answers) has never run | STATUS C4 | **Deferred** | Live paid calls are out of scope; httptest coverage only |
| C-L30 | OpenTelemetry export (traces per stage) | CBE-11, plan W1 item 9 | **Deferred** | Large dependency set for something nobody can see without a collector; request ids, `trace_id` on log lines and `/metrics` shipped |
| C-L31 | Email notifications have no rate limit | W3 | **Deferred** | One email per held call per channel; a burst of held calls sends a burst of mail |
| C-L32 | A panic inside an approved run's execution has no audit row of its own | W1 | **Deferred** | The HTTP recover answers 500; the error path audits normally |
| C-L33 | BYOK embedding spaces have no fingerprint check; a slow BYOK provider holds the tenant row lock up to 60 s during ingest | W5 | **Partly shipped (final fixes)** | The worker now embeds before its write transaction and holds the tenant row only for the write, for every space (local ones too). Still no fingerprint check for BYOK spaces: the provider's model id is the pin |
| C-L34 | Duplicates count against the hourly upload allowance | W4 | **Deferred** | The rate check runs before the body is read |
| C-L35 | No black-box eval drives invitations | W1 | **Deferred** | Organization changes are server actions; covered by DB-level tests (`web/lib/workspace-db.test.ts`) and a scripted browser run |
| C-L36 | The merged web app has had no browser pass | merge | **Deferred** | Each workstream checked its own pages; the merge was checked by lint, types, unit tests and `next build` |
| C-L37 | Directory rows can be added or removed as a sample, not listed or imported | CBE-21 | **Deferred** | |
| C-L38 | The demo workspace is empty on a fresh compose stack | QA pass | **Shipped (final fixes)** | Compose runs a one-shot `seed` (`ingest.seed --tenant acme --if-empty`) after the migrations; checked with `docker compose config`, not by bringing the stack up (image builds fail over SSH) |
| C-L39 | Sample document titles came from file names ("Runbook vpn") | QA pass | **Shipped (final fixes)** | Each file's first Markdown heading; eval goldens updated |
| C-L40 | "Approve and run" was enabled for the agent's creator and refused only after the click | QA pass | **Shipped (final fixes)** | The gateway marks such calls `self_approval_blocked`; the inbox disables the button and says why. The policy-level "second person" rule for a sole admin is still only checked on the click |
| C-L41 | Admin API keys could approve their creator's agents' calls, or a key-made agent's calls | Code review | **Shipped (final fixes)** | A key acts for its creator in both self-approval checks; an agent a key made counts as the key creator's |
| C-L42 | Ingest held the tenant row FOR SHARE through every embedding call, so uploads and embedding switches timed out | Code review | **Shipped (final fixes)** | See C-L33 |
| C-L43 | Restricted document titles reached every member and the demo sign-in through the admin change log | Code review | **Shipped (final fixes)** | `document.*` events carry no title; older rows lose it when read |
| C-L44 | The gateway lacked UPDATE on `reembed_jobs`, so retrying failed documents was refused | Code review | **Shipped (final fixes)** | Migration 00205; the retry test runs as the runtime login |
| C-L45 | Unauthenticated requests with a known key id could force unbounded argon2id checks | Code review | **Shipped (final fixes)** | New keys are stored as SHA-256 (256-bit random secrets); argon2id checks of older keys run at most 4 at once |
| C-L46 | Demoted or removed admins kept their admin API keys | Code review | **Shipped (final fixes)** | Every request caps the key at its creator's current role (`api_key_creator_role`, 00205); a removed member's keys stop working |
| C-L47 | The worker's BYOK address check was open to DNS rebinding | Code review | **Shipped (final fixes)** | It connects to the checked address (Host and SNI keep the name) and ignores proxy variables |
| C-L48 | `python -m ingest.reembed` needed INSERT on `tenants` as the worker login | Code review | **Shipped (final fixes)** | It moves existing workspaces only and reports unknown ones |
| C-L49 | No pass with a real Claude Code, Cursor or Claude Desktop client; no real email, Slack or webhook delivery | QA pass | **Deferred** | The MCP key was checked with a raw Streamable HTTP client; email was log-only. Do one real-client pass with the generated snippet before release |
| C-L50 | Dev-only console noise: a Radix checkbox hydration style diff and React's "negative time stamp" measure errors | QA pass | **Deferred (upstream)** | From the libraries, dev mode only; recheck after the next Radix or Next upgrade |

## Tracebase

| # | Item | Source | Status | Notes |
| --- | --- | --- | --- | --- |
| T-L1 | Provider retries; interrupted-trial recovery after provider failures | AUDIT-PROGRESS TB-005, TB-018, TB-009 (partial), TPR-09, TBE-09 | **Tracebase (W7)** | Re-enqueue with backoff and Retry-After; resume button |
| T-L2 | Replay policy is exact matching | TB-007, TPR-11 | **Tracebase (W7)** | Per-tool policy with live fallback for low-risk read-only tools |
| T-L3 | No whole-job deadline for tools or infrastructure stalls | TB-016 (partial), TPR-12 | **Tracebase (W7)** | Run, eval and tool deadlines |
| T-L4 | Low-risk tools are at-least-once on resume | STATUS gap 4, TPR-22 | **Tracebase (W7 + W9, P3)** | Idempotency keys passed to tools and Conduit. Exactly-once is not promised |
| T-L5 | Zero gate tolerance is uncalibrated for live models | TB-026, STATUS F9, TPR-14 | **Tracebase (W6) partly** | Per-agent tolerance with labelled defaults. Real calibration needs live model runs, so **Deferred** |
| T-L6 | Provider refusal classification remains open | TB-024 (partial) | **Deferred** | Needs real provider responses to classify; no live calls in scope |
| T-L7 | Lost returned usage can't be reconstructed after a failed write plus process loss | TB-027 (partial) | **Deferred (accepted)** | Conservative reservation already bounds cost; documented |
| T-L8 | Historical spans without reservation metadata can't be reconstructed | TB-019 | **Deferred (accepted)** | Historical data only; fixed for new calls. AUDIT-PROGRESS "next priorities" line updated by the lead |
| T-L9 | Cancelling a run leaves the Conduit hold pending | STATUS Conduit row, TPR-08, XDX-05 | **Tracebase (W3 + W9)** | `withdraw_call` |
| T-L10 | Conduit tool specs aren't part of the version hash | STATUS Conduit row, TPR-07 | **Tracebase (W9)** | With back-compat equivalent hashes |
| T-L11 | handoff.md Phase 5 TODOs unchecked though built; stale head commit and migration numbers | handoff.md, TPR-23 | **Done (code) / Phase 8 (lead docs)** | Lead rewrites handoff and STATUS ("through 011"), and ticks the TODOs that are built |
| T-L12 | Phase 5 TODO: both STATUS files and handoffs updated | handoff.md | **Tracebase (lead)** | At the end of Phase 8 |
| T-L13 | Phase 5 TODO: record the 3-minute demo video | handoff.md | **Deferred** | Needs the finished Phase 8 UI and a human-paced recording session; schedule after the walkthrough in the definition of done |
| T-L14 | Phase 5 TODO: browser pass on the new UI | handoff.md | **Tracebase (lead, final walkthrough)** | The clean-machine walkthrough in the PHASE-8 definition of done covers it |
| T-L15 | UI overhaul plan phases 1-3 (page bar, split-pane run page, command palette) | docs/UI-OVERHAUL-PLAN.md, TUX-21 | **Tracebase (W8 + W6)** | Palette is P3 |
| T-L16 | `TODO(user)` in `site.ts` (repo name, subdomain, mailbox) | site.ts:3,11,22, TPR-24 | **Tracebase (W8)** for the env overrides; **Deferred (user decision)** for the values | Only the owner can confirm the public repo name, subdomain and mailbox |
| T-L17 | Metrics file marked STUB; eval spend missing | metrics.py:3, TPR-15 | **Tracebase (W6, P3)** | |
| T-L18 | README claims Conduit integration is "planned", and documents a `tracebase gate --explain` CLI that doesn't exist | XDX-19 | **Tracebase (lead, from W9 notes)** | CLI **Deferred**: CI-GATE.md with API tokens (W8) covers the need. README line reworded |
| T-L19 | DEVELOPMENT.md rate limits (120/min) and container names stale | XDX-19 | **Tracebase (lead)** | |
| T-L20 | STATUS header "branch phase-5, uncommitted" | XDX-19 | **Tracebase (lead)** | |
| T-L21 | Scheduled evals and drift checks | TPR-20 | **Deferred** | Depends on W7 resilience and webhooks landing first; next phase |
| T-L22 | Hard-delete agents (cascade) | TBE-11 | **Deferred** | Archive ships (W6); hard delete needs a retention and legal stance |
| T-L23 | Email notifications for approvals | TPR-19 | **Deferred** | Webhooks ship (W7). Email needs approver lists from the web DB |
| T-L24 | LLM-judge scoring for free-form outputs | TPR-02 phase 3 | **Deferred** | Needs model calls in evals and a calibration story; JSON-path checks ship |
| T-L25 | Real provider first-answer validity and pricing checks | STATUS gap 5 | **Deferred** | Live paid calls out of scope |
| T-L26 | Local `reset_password` is a simulation | STATUS gap 1 | **Deferred (by design)** | It's the demo tool; real side-effect tools come through Conduit |

## Cross-product

| # | Item | Source | Status | Notes |
| --- | --- | --- | --- | --- |
| X-L1 | `deploy/joint/up.sh seed` can't reach the DB | XDX-02 | **Tracebase (W9)** | |
| X-L2 | Joint flow has no CI; the live test needs an undocumented admin token | XDX-18 | **Shipped (W9), Conduit side** | `mint-dev-token` and golden fixtures in `contracts/mcp/` here; the joint workflow lives in Tracebase and has not run on GitHub yet |
| X-L3 | One Conduit agent per Tracebase workspace | XDX-15 | **Tracebase (W9, P2)** | |
| X-L4 | Glossary and vocabulary drift | XDX-24 | **Shipped (W9)** | `docs/GLOSSARY.md` in both repos |
| X-L5 | Tracebase never got Conduit's Phase 6 auth hardening | XDX-17 | **Tracebase (W8 slice A)** | Highest-priority security item in Tracebase |

## Seen but out of scope (hosting and deployment)

These are recorded so nothing is lost. None are in Phase 8.
- Conduit, new in Phase 8: `deploy/gcp/deploy.sh` passes neither `REDIS_URL` nor `CONDUIT_AGENT_SIGNING_KEY`, which strict config now requires, so it would not start a Phase 8 gateway; it also lacks `GATEWAY_PUBLIC_URL`, `CONDUIT_SECRET_PEPPER`, `EMBEDDER_URL` and a `prune-audit` schedule. Compose defaults to a throwaway agent signing key. The Phase 8 images were not rebuilt and the compose stack was not brought up (image builds need the keychain over SSH).
- Conduit: production hosting (STATUS gap 6), GCP scripts never run and don't pass signing/secrets keys; S3 static keys only, no instance roles or workload identity, uploads buffered in memory to sign (gap 7); runtime logins use passwords, no Cloud SQL IAM (gap 8); compose `full` and GCP scripts not yet run with the role split; Cloud Run job trigger reserved, not built (C1).
- Tracebase: Conduit integration hosted (gap 1); Cloud Run streaming and shutdown validation (gap 2, TB-002/010); durability on the deployed service and scale-to-zero queue wake-up (gap 3); compose and GCP details (gap 6).
