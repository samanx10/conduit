# Conduit: local development

A governed MCP gateway: cited retrieval, scoped tools, approvals and an audit log.
What exists today versus what is still design: [STATUS.md](../STATUS.md).

| Dir | What |
| --- | --- |
| `web/` | Next.js 16: landing page, human sign-in (Better Auth with organizations), onboarding, the `/app` admin app |
| `gateway/` | Go: everything an agent or the admin UI calls (`/v1/*`, `/mcp`, `/oauth/token`, probes, `/metrics`), plus `migrate`, `seed-agent`, `mint-dev-token` and the `conduit` CLI |
| `ingest/` | Python worker: claim job, extract, chunk, embed, quality report, sample load, re-embed. No HTTP surface |
| `embedder/` | Python sidecar: local leaf-ir embeddings behind an OpenAI-compatible `POST /v1/embeddings` ([ADR-009](adr/009-local-semantic-embeddings.md)) |
| `evals/` | Python, black-box over HTTP: retrieval quality per embedding space, tenant isolation, governance, security |
| `db/migrations/` | Plain SQL, the single owner of the schema |
| `contracts/` | Cross-language fixtures: embedding golden vectors, and the MCP exchanges Tracebase's tests load (`contracts/mcp/`) |
| `schemas/`, `examples/config/` | The JSON Schema for `conduit.yaml` and a complete example with a GitHub Actions workflow ([CONFIG-AS-CODE.md](CONFIG-AS-CODE.md)) |
| `docs/adr/` | Architecture decisions |

## Run locally

Needs Docker, Go 1.25+, Node 22+, pnpm 10, uv (Python 3.13; `onnxruntime` has no wheel for 3.15
yet, so set `UV_PYTHON=3.13` if uv picks a newer one).

```bash
docker compose up -d --wait                 # Postgres + pgvector on :15433, Redis on :16379

cd web
cp .env.example .env.local                  # then set BETTER_AUTH_SECRET
pnpm install
pnpm auth:migrate                           # Better Auth's tables, organizations and teams included (as the owner)

cd ../gateway
export GATEWAY_DB_PASSWORD=conduit-gateway-dev INGEST_DB_PASSWORD=conduit-ingest-dev WEB_DB_PASSWORD=conduit-web-dev
go run ./cmd/migrate -logins up             # db/migrations (goose) as the owner, then the runtime logins and their grants
CONDUIT_DEV=1 CONDUIT_DEV_EPHEMERAL_AGENT_KEY=1 \
  DATABASE_URL=postgres://conduit_gateway_login:conduit-gateway-dev@127.0.0.1:15433/conduit \
  go run ./cmd/gateway                      # http://localhost:8001/readyz

cd ../ingest
uv sync
uv run python -m ingest.seed                # queue the acme corpus + the globex canary tenant (as the owner)
DATABASE_URL=postgres://conduit_ingest_login:conduit-ingest-dev@127.0.0.1:15433/conduit \
  uv run python -m ingest.worker            # uploads, sample loads and re-embeds; --drain to stop when idle

cd ../web
DATABASE_URL=postgres://conduit_web_login:conduit-web-dev@127.0.0.1:15433/conduit \
  pnpm dev                                  # http://localhost:3001
```

**`CONDUIT_DEV=1`.** Without it the gateway refuses to start unless `DATABASE_URL`,
`REDIS_URL`, `AUTH_JWKS_URL`, `AUTH_ISSUER` and `CONDUIT_AGENT_SIGNING_KEY` are all set
(it lists every missing one at once); `CONDUIT_DEV_EPHEMERAL_AGENT_KEY=1` counts as a
signing key. With it, the laptop defaults apply to the rest, but not to the agent
signing key: that is always an explicit choice ([ADR-004](adr/004-human-vs-machine-auth.md)).
Without `CONDUIT_AGENT_SIGNING_KEY` or `CONDUIT_DEV_EPHEMERAL_AGENT_KEY=1` the gateway
logs "machine auth disabled", and `/oauth/token` and `/mcp` answer 503 (the admin API and
the dashboard still work). `CONDUIT_DEV_EPHEMERAL_AGENT_KEY=1`, as above, makes a
throwaway key at each start: client secrets and MCP keys keep working, agent tokens
stop at a restart. The worker needs `CONDUIT_DEV=1` too when it runs without
`DATABASE_URL` or as the owner.

The gateway doesn't wait for the web app: it loads the web app's signing keys in the
background, so it can start first. Until `pnpm dev` answers, signing in to the
dashboard gets a 503 and `/readyz` shows `"signing_keys": "degraded"`; agents work.

The services run as logins that own no tables, so they can't switch off the audit log's
triggers ([DEPLOYMENT.md, Database roles](DEPLOYMENT.md#database-roles)). Order on a fresh
database: `migrate up`, then `pnpm auth:migrate`, then `migrate -logins up` again, so the web
login is granted the organization tables. `web/.env.local` keeps the owner's URL for
`pnpm auth:migrate`; the `DATABASE_URL` in the shell wins over it for `pnpm dev`. Users from
before organizations are moved into one on their next request, or all at once with
`pnpm workspaces:migrate`.

Sign up with email (the confirmation link is printed in the `pnpm dev` log), name the
workspace, and **Load sample documents**: the worker expands the acme corpus into your
workspace. Or choose **Continue as demo** for the read-only, seeded `acme` workspace.
Uploads and the sample load need the worker running.

### Roles

Every `/v1` route has a least role (`gateway/internal/server/roles.go`): demo reads, member
uploads, admin manages agents, grants, keys, channels, policies, members and approvals,
owner deletes the workspace. A new route must be added to `wantRoles` in
`gateway/internal/server/roles_test.go`, or `TestRouteRoleTable` fails. Hand-minted test
tokens need `role: admin` (or owner) for admin routes; a token with no role is a member.
Invitations are emailed (printed to the `pnpm dev` log locally) and open `/invite/<id>`.

### Semantic search (the embedder)

Without `EMBEDDER_URL` every workspace on a local space searches keyword-only, and
`hashing-v1` (the default for new workspaces unless you set one) works with nothing else.
To run the local model:

```bash
cd embedder && uv sync && uv run python -m embedder.fetch   # about 90 MB, pinned revision, sha256-checked
uv run python -m embedder.server                            # 127.0.0.1:8090
# or: docker compose --profile embed up -d --build embedder  (published on 127.0.0.1:18090)
export EMBEDDER_URL=http://127.0.0.1:8090                   # for the gateway and the worker
```

New workspaces get the instance default space: `go run ./cmd/migrate set-default-space
leaf-ir-768` (or `-default-space` / `EMBEDDING_DEFAULT_SPACE` with `up`). Existing ones stay
where their vectors are until moved, either from Settings → Search embeddings (a background
re-embed; search stays on the old space until the switch) or by hand:

```bash
cd ingest && uv run python -m ingest.reembed --tenant acme --space leaf-ir-768 --drain
```

### Notifications

Channels are added in Settings → Notifications. Locally, set `EMAIL_LOG_ONLY=1` on the
gateway and email channels print to its log; with `CONDUIT_DEV=1` a webhook receiver on
localhost works (`NOTIFY_ALLOW_PRIVATE`). Webhook and Slack URLs are sealed, so they need
`CONDUIT_SECRETS_KEY` (BYOK uses the same key; `CONDUIT_DEV=1` allows a built-in
development key). Webhooks are signed `X-Conduit-Signature: t=<unix>,v1=<hex
HMAC-SHA256(secret, "<t>.<body>")>`; receivers should reject timestamps older than 5 minutes.

### Agents from the command line

```bash
cd gateway
go run ./cmd/seed-agent -tenant acme -grants search_documents,get_passage   # prints client credentials once
CONDUIT_DEV=1 go run ./cmd/mint-dev-token -tenant acme                      # a 1-hour admin API key, as JSON
```

Re-running `seed-agent` with the same `-name` rotates that agent's secret (same id and audit
history); `-sample-people` adds the sample directory if the workspace has none. New
workspaces have no sample people: `POST /v1/sample-directory`, the preset checkbox or
Settings → Sample data adds them. `mint-dev-token` refuses without `CONDUIT_DEV=1`.

### Config as code (the conduit CLI)

`gateway/cmd/conduit` is the `conduit` command: it reads `conduit.yaml`, sends a JSON
manifest to `/v1/config/plan` and `/apply`, and writes `/v1/config/export` as YAML. Guide:
[CONFIG-AS-CODE.md](CONFIG-AS-CODE.md). Against a local gateway with a dev key:

```bash
cd gateway && go build -o /tmp/conduit ./cmd/conduit
export CONDUIT_API_URL=http://localhost:8001
export CONDUIT_API_KEY=$(CONDUIT_DEV=1 go run ./cmd/mint-dev-token -tenant acme | jq -r .token)
/tmp/conduit validate -f ../examples/config/conduit.yaml
/tmp/conduit plan -f ../examples/config/conduit.yaml
```

Its tests run in process against a fake gateway (`cli_test.go`), and `schema_test.go`
checks every file under `examples/` against `schemas/conduit.schema.json` and the CLI,
and that the schema lists exactly the fields the CLI reads: a new field goes in
`file.go`, `check.go` and the schema together. The server side is `internal/manifest`
and `internal/server/config_test.go`; `evals/tests/test_config_as_code.py` builds the CLI and drives it
against the real gateway binary on its runtime login. Release binaries come from `release.yml` on `v*`
tags (`-ldflags "-X main.version=..."`).

### Uploads in an S3-compatible bucket (optional)

Uploads go to `UPLOAD_DIR` by default. To try the bucket path locally:

```bash
docker compose --profile s3 up -d --wait s3 s3-init   # SeaweedFS S3 API on :19000
export STORAGE=s3 S3_ENDPOINT=http://127.0.0.1:19000 S3_BUCKET=conduit-uploads S3_PATH_STYLE=true \
       AWS_ACCESS_KEY_ID=conduit-minio AWS_SECRET_ACCESS_KEY=conduit-minio-dev-only
# then start the gateway and the worker in this shell; the worker reads the same S3_* / AWS_* names
```

The S3 tests against a real server are opt-in (they skip otherwise):

```bash
export S3_TEST_ENDPOINT=http://127.0.0.1:19000 S3_TEST_ACCESS_KEY=conduit-minio S3_TEST_SECRET_KEY=conduit-minio-dev-only
cd gateway && go test -run S3 ./internal/upload/
cd ingest  && uv run pytest tests/test_storage.py
```

### Environment added in Phase 8

Gateway (defaults in brackets): `GATEWAY_PUBLIC_URL` [`http://localhost:8001`],
`CONDUIT_WEB_URL` [`AUTH_ISSUER`], `CONDUIT_SECRET_PEPPER` [unset], `ROTATE_OVERLAP` [10m],
`TENANT_MAX_AGENTS` [100], `MCP_KEY_TTL` [2160h], `OAUTH_IP_RATE_PER_MINUTE` /
`OAUTH_IP_RATE_BURST` [300 / 60], `WEB_PUBLIC_URL` [`http://localhost:3001`],
`RESEND_API_KEY` + `EMAIL_FROM`, `EMAIL_LOG_ONLY`, `NOTIFY_ALLOW_PRIVATE` [on with
`CONDUIT_DEV=1`], `OVERSIGHT_INTERVAL` [30s], `APPROVAL_UNKNOWN_AFTER` [5m],
`NOTIFY_INTERVAL` [5s], `EMBEDDER_URL`, `EMBED_QUERY_TIMEOUT` [250ms], `EMBED_BYOK_TIMEOUT`
[2s], `EMBED_CACHE_SIZE` [10000], `RETRIEVAL_EF_SEARCH` [100], `ALLOW_BYOK_EMBEDDINGS`
[true], `DB_MAX_CONNS` [20], `DB_MIN_IDLE_CONNS` [2], `DB_MAX_CONN_IDLE` [5m],
`DB_MAX_CONN_LIFETIME` [1h], `DB_HEALTH_CHECK` [30s], `DB_STATEMENT_TIMEOUT` [5s],
`DB_LOCK_TIMEOUT` [2s], `METRICS_TOKEN` [unset: `/metrics` open with `CONDUIT_DEV=1`, else
404], `LOG_LEVEL` [info]. Worker: `INGEST_JOB_TIMEOUT_SECONDS` [300],
`INGEST_JOB_BUDGET_SECONDS` [max(2 × timeout, 600)], `INGEST_SHUTDOWN_GRACE_SECONDS` [8],
`LOG_FORMAT` [json; text with `CONDUIT_DEV=1`], `INGEST_CORPUS_DIR` [`ingest/corpus`],
`EMBEDDER_URL`, `CONDUIT_SECRETS_KEY`, `ALLOW_BYOK_EMBEDDINGS`, `EMBED_DOC_TIMEOUT` [120s],
`EMBED_LOCAL_BATCH` [64], `EMBED_BYOK_TIMEOUT` [60s], `EMBED_BYOK_BATCH` [128],
`REEMBED_LEASE_SECONDS` [120]. Migrate: `EMBEDDING_DEFAULT_SPACE`. Web: `TRACEBASE_WEB_URL`
[`http://localhost:3002`], `GATEWAY_PUBLIC_URL` (fallback only when the gateway's
`/.well-known/conduit` can't be read). `EMBEDDING_MODEL` and `EMBEDDING_DIM` are
deprecated: only `hashing-v1` and `768` are accepted. Full table: [DEPLOYMENT.md](DEPLOYMENT.md).

## The contracts that must not drift

Two languages read the same database, so these are pinned rather than assumed. Breaking
any of them fails a test or a startup, never a demo:

1. **Schema:** only `db/migrations` creates or alters tables. Neither service migrates.
   (Better Auth's own tables stay owned by `web/`.)
2. **Embedding spaces:** each workspace searches one row of `embedding_spaces` (model,
   provider, width 768, gate thresholds). The worker writes chunk vectors in the workspace's
   space (and its next one during a switch); the gateway embeds queries in the same space.
   For a local space the worker stores a fingerprint of a canary vector, and the gateway
   refuses to start if the embedder behind `EMBEDDER_URL` answers differently. The
   text-search config stays in `settings`.
3. **The embedders:** `hashing-v1` exists in Go and in Python
   ([ADR-003](adr/003-hashing-embedder-default.md)), pinned by
   `contracts/embedding-hashing-v1.json` (regenerate: `cd ingest && PYTHONPATH=. uv run
   python tests/test_embed.py`). leaf-ir is pinned by `contracts/embedding-leaf-ir.json`
   against sentence-transformers (cosine ≥ 0.999).
4. **MCP wire format for Tracebase:** `contracts/mcp/*.json`, written by `TestMCPContract`.
   After a deliberate change: `CONDUIT_CONTRACTS_UPDATE=1 go test ./internal/server -run
   TestMCPContract`, commit, and run Tracebase's `scripts/sync-conduit-contracts.sh`.

Chunk ids in citations are `c_<id>`; error codes are `DENIED`, `INVALID_ARGS`,
`RATE_LIMITED`, `PENDING_APPROVAL`, `APPROVED`, `REJECTED`; audit decisions add `EXPIRED`,
`WITHDRAWN` and `ERROR`.

## Evals

They start the real gateway binary and talk to it over HTTP, so they score the
service an agent would call. The harness starts it as `conduit_gateway_login` (password
`GATEWAY_DB_PASSWORD`, default `conduit-gateway-dev`; `GATEWAY_DATABASE_URL` overrides the
whole URL), so the suites also prove the gateway's grants are enough. `DATABASE_URL` stays
the owner, for fixtures. The harness plays the part of the web app: it signs its own tokens
and serves a JWKS on localhost, so no Next.js process is needed. Two eval runs on one machine
at once share the dev Redis and the worker queue; run one at a time.

```bash
cd evals && uv sync
uv run pytest                                            # isolation, governance, onboarding, ACL'd uploads
uv run python retrieval/run.py                           # recall@5, MRR, gate, on the corpus tenant's space
EMBEDDER_URL=http://127.0.0.1:8090 uv run python retrieval/run.py --space leaf-ir-768   # moves acme first
uv run python retrieval/calibrate.py --space leaf-ir-768 [--write]                     # refit the gate
uv run python governance/latency.py                      # fails if pipeline overhead p95 > 10 ms
uv run python security/run.py                            # injection and canary tables
```

## Sign-in setup

Email + password and "Continue as demo" work with no extra setup. Confirmation, reset and
invitation links are printed to the `pnpm dev` log until an email provider is set.

| Method | What to set in `web/.env.local` |
| --- | --- |
| Google | `GOOGLE_CLIENT_ID`, `GOOGLE_CLIENT_SECRET`. Redirect URI `http://localhost:3001/api/auth/callback/google`, scopes `openid email profile` |
| GitHub | `GITHUB_CLIENT_ID`, `GITHUB_CLIENT_SECRET`. Callback `http://localhost:3001/api/auth/callback/github`, one OAuth app per environment |
| Email delivery | `RESEND_API_KEY`, `EMAIL_FROM` (a domain verified in Resend). Required in production |

Buttons for a provider appear once both of its values are set. Restart `pnpm dev`
after editing the file.

## Troubleshooting

| Symptom | Cause | Fix |
| --- | --- | --- |
| Gateway exits with "missing required settings: …" | Strict config: not a laptop run | Set the listed variables, or `CONDUIT_DEV=1` on a laptop |
| Gateway exits with "the default embedding space leaf-ir-768 runs on the local embedder" | The instance default is a local space and `EMBEDDER_URL` is unset | Start the embedder and set `EMBEDDER_URL`, or `go run ./cmd/migrate set-default-space hashing-v1` |
| Gateway exits with "embedding fingerprint mismatch: the embedder at EMBEDDER_URL returns different vectors…" | A different model or revision answers at `EMBEDDER_URL` than the one the vectors were made with | Point `EMBEDDER_URL` at the right embedder, or re-embed the workspaces on that space |
| Gateway exits with "EMBEDDING_MODEL=… is no longer read" | An old env file | Unset `EMBEDDING_MODEL` and `EMBEDDING_DIM`; a workspace's model is its embedding space |
| Search results say "Keyword only" (`degraded: true`) | The query couldn't be embedded (embedder down or slow) | Start the embedder; `/readyz` shows `embedder: degraded` meanwhile |
| A page says "You need the admin role to do this" (403 `FORBIDDEN_ROLE`) | Your role in the workspace is member | An admin changes the role in Settings → Members |
| `/app` says the gateway can't be reached | The gateway isn't running, or `API_URL` points elsewhere | `go run ./cmd/gateway` in `gateway/`; `API_URL` should be `http://localhost:8001` |
| A document stays `pending` | No worker is running | `uv run python -m ingest.worker` (add `CONDUIT_DEV=1` without `DATABASE_URL`) |
| Worker exits with "database role: … the append-only triggers do not bind it" | It connects as the owner | Use `conduit_ingest_login`, or `CONDUIT_DEV=1` on a laptop |
| A document is `failed` | Extraction failed (or timed out); the reason is on the document | Fix or replace the file, then Retry on its row |
| The sample load fails with "the sample corpus is not installed with this worker" | `INGEST_CORPUS_DIR` doesn't point at `ingest/corpus` | Run the worker from `ingest/`, or set the variable |
| Sign-in returns `INVALID_ORIGIN` | `BETTER_AUTH_URL` doesn't match the origin in the browser bar (port included) | Set it exactly, restart `pnpm dev` |
| Google shows `redirect_uri_mismatch` | The OAuth client's redirect URI differs from `<BETTER_AUTH_URL>/api/auth/callback/google` | Add the exact URI in the Google Cloud console |
| Sign-up fails in production with "Email is not configured" | `RESEND_API_KEY` or `EMAIL_FROM` missing. Deliberate: dropping confirmation links silently would lock every new user out | Set both; `EMAIL_FROM` must use a domain verified in Resend |
| Gateway exits with "database role: conduit is a superuser" | It connects as the owner, which can switch off the audit log's triggers | Use `conduit_gateway_login` (above), or `CONDUIT_DEV=1` on a laptop |
| `permission denied for table …` from a service | Its login is missing the group, or a new table has no grant | `go run ./cmd/migrate logins` with the `*_DB_PASSWORD` variables (again after `pnpm auth:migrate`); a new table needs grants in its migration and a row in `TestRuntimeGrantsCoverEveryRelation` |
| A page shows "Something went wrong", console says `ECONNREFUSED 127.0.0.1:15433` | The Postgres container stopped | `docker compose up -d --wait`. Data lives in a volume, nothing is lost |

## Checks

The full check on a fresh database is in `SETUP.md` (section 6) and in CI. Per directory:

```bash
cd gateway  && gofmt -l . && go vet ./... && go test -race -count=1 ./...
cd ingest   && uv run ruff check . && uv run pyright && uv run pytest -q
cd embedder && uv run ruff check . && uv run ruff format --check . && uv run pyright && EMBEDDER_REQUIRE_MODELS=1 uv run pytest -q
cd evals    && uv run ruff check . && uv run pytest -q
cd web      && pnpm lint && pnpm next typegen && pnpm exec tsc --noEmit && pnpm test && pnpm build
scripts/docs-lint.sh
```

`web/lib/workspace-db.test.ts` runs against a real database with Better Auth's tables when
`WORKSPACE_TEST_DATABASE_URL` is set (the owner URL); it skips otherwise.
