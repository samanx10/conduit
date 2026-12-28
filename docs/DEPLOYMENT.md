# Deploying Conduit

Conduit is four containers and two backing services. Nothing in it needs a
particular cloud: it runs on any host that runs containers (a VM with Docker
Compose, Kubernetes, Fly.io, Render, ECS, Cloud Run, ...), with:

- **Postgres 17 with the pgvector extension** (any managed Postgres that offers
  pgvector, or the `pgvector/pgvector:pg17` image),
- **Redis** (rate limits and the readiness check; any Redis 6+),
- optionally an **S3-compatible bucket** for uploads (AWS S3, Cloudflare R2,
  MinIO, Google Cloud Storage through its S3 interoperability API).

Model calls are bring-your-own-key: each workspace stores its own Anthropic,
OpenAI-compatible or Gemini key in Settings, and without one answers come from
an offline fake. The platform holds no model key and pays for no model call.
Embeddings come from the `embedder` container (a local model, MongoDB/mdbr-leaf-ir,
about 250 MB of memory, no network at run time), from `hashing-v1` in-process, or from a
workspace's own OpenAI-compatible or Gemini key (ADR-009). pgvector 0.8 or later is required.

> **Status.** Compose is the reference path. The whole `full` profile was brought up
> end to end on 2026-12-22, with local uploads and again with the `s3` profile: migrate,
> gateway `/healthz`, sign-up with the link from the log, onboarding, an upload through the
> UI ingested by the worker, a cited answer from the offline model, an agent with grants
> calling `/mcp` `search_documents`, and a held `reset_password` approved in the Approvals
> page. Phase 8 (2026-12-24) added the embedder, strict config and new environment; that
> compose file was checked with `docker compose config -q` and its services were run from
> source, but the images were not rebuilt and the stack was not brought up again. No
> production host has been chosen (docs/SHIP-PLAN.md, decision 2); the VPS path in
> [VPS.md](VPS.md) (Phase 9) was brought up end to end on a laptop behind Caddy, not yet on
> a real server. The Google Cloud scripts
> below are one optional target, adapted from Tracebase's and **never run** against Conduit,
> and need changes before they would start a Phase 8 gateway (see their known gaps).

## The pieces

| Image | Build | Runs | Needs |
| --- | --- | --- | --- |
| `conduit-gateway` | `docker build -f gateway/Dockerfile .` (repo root) | `/usr/local/bin/gateway` on `:8080`; `/usr/local/bin/migrate -dir /migrations up` once per release; `migrate prune-audit` daily | Postgres, Redis, the web app's JWKS URL, the agent signing key, the embedder for local spaces |
| `conduit-ingest` | `docker build ingest` | `python -m ingest.worker` (polls forever) or `--drain` (one pass, for job runners); ships the sample corpus | Postgres, the uploads (same disk or the bucket), the embedder for local spaces |
| `conduit-web` | `docker build web` | Next.js standalone on `:3001` | Postgres (Better Auth tables, `pnpm auth:migrate` once), the gateway's URL |
| `conduit-embedder` | `docker build embedder` | `POST /v1/embeddings` on `:8090`, models baked in and sha256-checked, non-root, read-only filesystem | Nothing (about 250 MB RSS; compose caps it at 512 MB) |

Probes: the gateway's `/livez` is liveness (the process answers), `/readyz` readiness
(database and Redis; the embedder and the web app's signing keys report `degraded` but
keep it ready); `/healthz` is the same as `/readyz`. `/metrics` is Prometheus text behind
`Authorization: Bearer $METRICS_TOKEN` (404 without a token outside `CONDUIT_DEV=1`).

The browser never talks to the gateway's admin API directly: the web server mints a
15-minute JWT from the session and calls the gateway, which checks it against the web
app's public keys (`/api/auth/jwks`). Agents call the gateway's `/mcp` directly.

The gateway doesn't wait for the web app to start. It loads those keys in the
background, retrying with backoff (1 s up to 30 s) until the web app answers, and
serves everything that doesn't need them meanwhile: `/mcp` and `/oauth/token` for
agents, API keys (`cdk_`, so CI's `conduit plan` and `apply` work), `/readyz`. A
person's request answers 503 ("The gateway can't check sign-ins yet ...") with
`Retry-After: 30` until the keys load; no token is ever accepted unchecked. `/readyz`
stays 200 and shows `"signing_keys": "degraded"` meanwhile, so a web app that is down
(on another host, say) never takes agents down with it. After the first load the keys
are refreshed in the background, and at once when a token names a key id the gateway
hasn't seen (at most every 30 s).

The same means a wrong `AUTH_JWKS_URL` doesn't fail a deploy's health check: the gateway
is ready and agents work, but no one can sign in. Each failed fetch is logged with the URL
and the reason, as a warning for the first 5 minutes and as an error ("web app signing
keys still unavailable") after that. After a deploy, check that `/readyz` shows
`"signing_keys": "ok"` once the web app is up, or alert on that error.

## Configuration that decides where things live

| Variable (gateway unless noted) | Default | What it does |
| --- | --- | --- |
| `DATABASE_URL` (all three) | local dev DB (the owner) | Postgres 17 + pgvector. Each service's own runtime login in a deployment ([Database roles](#database-roles)) |
| `MIGRATE_DATABASE_URL` (migrate) | `DATABASE_URL` | The schema owner. Only `migrate` uses it |
| `GATEWAY_DB_PASSWORD`, `INGEST_DB_PASSWORD`, `WEB_DB_PASSWORD` (migrate) | none; compose: `conduit-*-dev` | `migrate logins` / `-logins` creates or updates `conduit_gateway_login`, `conduit_ingest_login`, `conduit_web_login` with these |
| `CONDUIT_DEV` | off | `1`: laptop mode. Without it the gateway refuses to start unless `DATABASE_URL`, `REDIS_URL`, `AUTH_JWKS_URL`, `AUTH_ISSUER` and `CONDUIT_AGENT_SIGNING_KEY` (or `CONDUIT_DEV_EPHEMERAL_AGENT_KEY=1`) are set, listing every missing one; it also refuses to run as a superuser or table owner. The worker refuses the owner too |
| `GATEWAY_PUBLIC_URL` | `http://localhost:8001` | The gateway's public address, used in every connect snippet and in `/.well-known/conduit`. Never derived from the request. Set it in every deployment |
| `CONDUIT_WEB_URL` | `AUTH_ISSUER` | The web app's public URL, published for Tracebase's connection string |
| `WEB_PUBLIC_URL` | `http://localhost:3001` | Base of the links in notifications |
| `CONDUIT_SECRET_PEPPER` | unset | New agent secrets are hashed with HMAC-SHA256 under this pepper (argon2id without it); existing ones are rehashed at their next login. Set it in production and keep it: losing it invalidates every peppered secret |
| `ROTATE_OVERLAP` | `10m` | How long the old secret keeps working after a rotation (0 to 24h) |
| `TENANT_MAX_AGENTS` | `100` | Active agents per workspace; `0` turns the cap off |
| `MCP_KEY_TTL` | `2160h` (90 days) | Default MCP key lifetime (1h to 8760h) |
| `UPSTREAMS_ENABLED` | `1` | Workspaces' own [MCP servers](MCP-SERVERS.md). `0`: none is called, synced or offered; what is stored stays |
| `UPSTREAM_ALLOW_PRIVATE_CIDRS` | none | Internal ranges an MCP server may be on, comma-separated. Every workspace of the gateway can then reach them, so open only what all may see. Plain `http` works only to these. Link-local and metadata addresses stay blocked |
| `UPSTREAM_SYNC_INTERVAL`, `UPSTREAM_CALL_TIMEOUT` | `15m`, `25s` | How often each server's tools are read again (1m to 24h); the longest one call may take (1s to 28s) |
| `TENANT_MAX_UPSTREAMS` | `20` | MCP servers per workspace |
| `OAUTH_IP_RATE_PER_MINUTE`, `OAUTH_IP_RATE_BURST` | `300`, `60` | Per-IP limit on failed `/oauth/token` attempts (successful ones aren't charged) |
| `RESEND_API_KEY`, `EMAIL_FROM` | none | Email notification channels (the gateway's own; the web app has its own copy for sign-in mail) |
| `EMAIL_LOG_ONLY` | off; `1` in compose | Email channels print to the log instead of sending |
| `NOTIFY_ALLOW_PRIVATE` | on with `CONDUIT_DEV=1` | Allow webhook and Slack URLs on private addresses |
| `OVERSIGHT_INTERVAL`, `APPROVAL_UNKNOWN_AFTER`, `NOTIFY_INTERVAL` | `30s`, `5m`, `5s` | How often held calls are expired and stuck runs settled as `execution_unknown`, how long a run may be `executing` first, and how often the notification outbox is sent |
| `EMBEDDER_URL` (gateway + worker) | unset; compose `http://embedder:8090` | The embedder. Unset with a local default space: the gateway refuses to start. Down: search runs keyword-only (`degraded: true`), the worker backs off |
| `EMBED_QUERY_TIMEOUT`, `EMBED_BYOK_TIMEOUT`, `EMBED_CACHE_SIZE` | `250ms`, `2s`, `10000` | Query embedding timeouts (local, BYOK) and the query cache. The worker's own: `EMBED_DOC_TIMEOUT` 120 s, `EMBED_BYOK_TIMEOUT` 60 s, `EMBED_LOCAL_BATCH` 64, `EMBED_BYOK_BATCH` 128 |
| `RETRIEVAL_EF_SEARCH` | `100` | HNSW `ef_search`, with iterative scans so a small workspace still fills its top-k |
| `ALLOW_BYOK_EMBEDDINGS` (gateway + worker) | `true` | `false` hides the OpenAI-compatible and Gemini embedding spaces |
| `EMBEDDING_DEFAULT_SPACE` (migrate) | unset; compose `leaf-ir-768` | After `up`, the embedding space new workspaces get (same as `migrate set-default-space`). Existing workspaces stay pinned to where their vectors are |
| `DB_MAX_CONNS`, `DB_MIN_IDLE_CONNS`, `DB_MAX_CONN_IDLE`, `DB_MAX_CONN_LIFETIME`, `DB_HEALTH_CHECK` | `20`, `2`, `5m`, `1h`, `30s` | The gateway's pgx pool |
| `DB_STATEMENT_TIMEOUT`, `DB_LOCK_TIMEOUT` | `5s`, `2s` | Per-connection timeouts (lifted per transaction where a job needs longer) |
| `METRICS_TOKEN` | unset | Bearer token for `/metrics` |
| `LOG_LEVEL` | `info` | `debug` also logs probe requests |
| `INGEST_JOB_TIMEOUT_SECONDS`, `INGEST_JOB_BUDGET_SECONDS` (worker) | `300`, max(2 × timeout, 600) | Extraction runs in a child process killed after the timeout ("extraction timed out"); the budget bounds the whole job |
| `INGEST_SHUTDOWN_GRACE_SECONDS` (worker) | `8` | On SIGTERM the job in hand may finish for this long, then goes back to the queue without using an attempt. Give the container a stop grace above it (compose: 15 s) |
| `LOG_FORMAT` (worker) | `json` (`text` with `CONDUIT_DEV=1`) | Worker log format |
| `INGEST_CORPUS_DIR` (worker) | `ingest/corpus` | Where the sample corpus is (the image ships it) |
| `REEMBED_LEASE_SECONDS` (worker) | `120` | Lease on a re-embed job |
| `TRACEBASE_WEB_URL` (web) | `http://localhost:3002` | Target of "Open run in Tracebase" and "Open in Tracebase" |
| `REDIS_URL` | `redis://127.0.0.1:16379/0` | Rate limits. Down: calls fail closed |
| `STORAGE` | `local` | `local`: uploads go to `UPLOAD_DIR`, which the worker must also see (same host, or a shared volume). `s3`: uploads go to a bucket and the worker reads `s3://bucket/key` |
| `UPLOAD_DIR` | `../.data/uploads` | Local storage directory |
| `TENANT_MAX_DOCUMENTS`, `TENANT_MAX_BYTES` | `500`, `1073741824` (1 GiB) | Per-workspace caps on documents and stored bytes, checked in the upload's own transaction under a lock on the workspace's row. Over: 409 with the reason. Deleting a document frees its share at once. `0` turns a cap off |
| `UPLOAD_RATE_PER_HOUR` | `30` | Uploads per person per hour (Redis GCRA, burst equal to the rate). Over: 429 with `Retry-After`. Redis down: uploads answer 503 |
| `S3_ENDPOINT` (gateway + worker) | AWS S3 in `S3_REGION` | e.g. `https://<account>.r2.cloudflarestorage.com`, `https://storage.googleapis.com`, `http://s3:8333` (the compose `s3` service) |
| `S3_REGION` (gateway + worker) | `us-east-1` | `auto` for R2 |
| `S3_BUCKET`, `S3_PREFIX` | none | Bucket (required for `s3`) and an optional key prefix |
| `S3_PATH_STYLE` (gateway + worker) | `false` | `true` for MinIO and most self-hosted stores |
| `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_SESSION_TOKEN` (gateway + worker) | none | The bucket's access key pair (GCS: HMAC keys). Static keys only; instance roles and workload identity are not read |
| `INGEST_TRIGGER` | `poll` | `poll`: the worker polls the queue, which works on every host. `cloudrun-job` is reserved and not built (startup refuses it) |
| `CONDUIT_SECRETS_KEY` | none | base64 32 bytes; seals the workspaces' model keys. Unset: BYOK off, answers use the fake |
| `CONDUIT_AGENT_SIGNING_KEY` | none | Ed25519 key for agent tokens. Unset: `/oauth/token` and `/mcp` answer 503 |
| `ANTHROPIC_BASE_URL`, `GEMINI_BASE_URL`, `*_MODEL` | provider defaults | Where the BYOK providers are called and their default models |
| `OAUTH_RATE_PER_MINUTE`, `OAUTH_RATE_BURST` | `10`, `5` | Limits on `/oauth/token`, per client IP and then per `client_id` (Redis GCRA). Over: 429 with `Retry-After`. At most 2 × GOMAXPROCS secret hashes run at once (503 with `Retry-After: 1` beyond that) |
| `AGENT_RATE_PER_MINUTE`, `AGENT_RATE_BURST` | `300`, `60` | Per-agent limit on `/mcp` tool calls, over every tool and whatever the outcome, checked before the grant stage (Redis GCRA). Over: `RATE_LIMITED` at stage `agent_rate_limit`. The per-tool limit (`RATE_LIMIT_PER_MINUTE`, `RATE_LIMIT_BURST`, `120`, `20`) still applies after validation. Repeated refusals of one kind (agent, tool, decision) within a minute share one audit row with a `suppressed_count` |
| `TRUST_PROXY` | off | `1`: take the client IP for those limits from the last `X-Forwarded-For` entry. Set it only behind a proxy that sets that header; without one, clients choose their own IP |
| `AGENT_TOKEN_TTL` | `10m` | Agent token lifetime. Startup refuses anything outside 1m..24h |
| `INGEST_MAX_CHARS`, `INGEST_MAX_PAGES`, `INGEST_MAX_CHUNKS` (worker) | `5000000`, `2000`, `20000` | Per-document caps; over any of them the document fails with "document too large". A plain-text file over about 5 MB is refused by the character cap although uploads allow 20 MB (`UPLOAD_MAX_MB`) |
| `RESEND_API_KEY`, `EMAIL_FROM` (web) | none | Email delivery. Compose passes both through |
| `AUTH_IP_HEADERS` (web) | `x-forwarded-for` (local and Vercel only) | Comma-separated headers Better Auth reads the client IP from, for its per-IP limits. Only list headers your one proxy sets, replacing any client value. Required on a public https origin off Vercel |
| `AUTH_TRUSTED_PROXIES` (web) | none | Comma-separated proxy IPs or CIDRs. With them, a forwarded chain is walked right to left past these hops |
| `EMAIL_LOG_ONLY` (web) | `1` in compose | Print verification and reset links to the log instead of sending them. Refused when `BETTER_AUTH_URL` is a public https origin, as is the placeholder `BETTER_AUTH_SECRET` |

## Database roles

The tables have one owner, and nothing that serves traffic logs in as it. A superuser
or the owner of a table can `ALTER TABLE … DISABLE TRIGGER`, `SET
session_replication_role = replica`, `TRUNCATE` or `DROP` it, so the append-only
triggers on `audit_events` and the status machine on `tool_calls` bind only roles that
don't own them (audit finding CD-013). Migration `00100_runtime_roles.sql` creates three
group roles that own nothing, and grants each only what its service's SQL does:

| Group role | Login (`migrate logins`) | Used by | Can |
| --- | --- | --- | --- |
| `conduit_gateway` | `conduit_gateway_login` | gateway | `audit_events`: SELECT, INSERT. `tool_calls`: SELECT, INSERT, UPDATE of the decision and result columns (no DELETE, no TRUNCATE). Agents, grants, keys, uploads as its code needs. The directory only through `SET LOCAL ROLE conduit_directory_reader` |
| `conduit_ingest` | `conduit_ingest_login` | worker | Read `settings`, `documents`, `ingest_jobs`; update the job's lease and status columns and the document's status; write `chunks` |
| `conduit_web` | `conduit_web_login` | web app | Better Auth's tables, organizations and teams included (SELECT, INSERT, UPDATE, DELETE), and INSERT on `admin_events` for member, group and workspace changes |

Who runs as what:

- **Migrations** run as the owner: `migrate` connects with `MIGRATE_DATABASE_URL`,
  falling back to `DATABASE_URL`. So does `pnpm auth:migrate` (Better Auth's CLI is DDL).
- **Services** connect as their login through `DATABASE_URL`. The gateway refuses to
  start if it is a superuser or can act as the owner of a table, unless `CONDUIT_DEV=1`
  (then it logs an `INSECURE` warning), so a deploy that forgot to switch logins fails
  instead of silently losing the guarantee.
- **Logins** are made by the migrate binary, connected as the owner (it needs
  CREATEROLE): `migrate logins`, or `migrate -logins up` after the migrations, creates
  `conduit_gateway_login`, `conduit_ingest_login` and `conduit_web_login` from
  `GATEWAY_DB_PASSWORD`, `INGEST_DB_PASSWORD` and `WEB_DB_PASSWORD` (a login whose
  variable is unset is left alone), sets the password again if the login exists, grants
  the group, refuses a login that is a superuser or owns tables, and re-grants Better
  Auth's tables (`grant_auth_tables()`), which its CLI may have created after 00100 ran.
  Passwords go into connection URLs, so keep them URL-safe (or percent-encode them).

By hand, for a platform where the migrate job can't create roles, the same thing is:

```sql
-- as the owner, after `migrate up` (and after `pnpm auth:migrate`)
CREATE ROLE conduit_gateway_login LOGIN PASSWORD '...';  -- not a superuser, owns nothing
GRANT conduit_gateway TO conduit_gateway_login;
CREATE ROLE conduit_ingest_login LOGIN PASSWORD '...';
GRANT conduit_ingest TO conduit_ingest_login;
CREATE ROLE conduit_web_login LOGIN PASSWORD '...';
GRANT conduit_web TO conduit_web_login;
SELECT grant_auth_tables();
```

On Cloud SQL, create these logins in SQL (as above, or with the migrate job), not with
`gcloud sql users create`: that makes the user a member of `cloudsqlsuperuser`.

Roles are cluster-wide and grants are per database, so several databases on one server
share the roles and logins. `migrate down` past 00100 revokes this database's grants and
drops a group role only when no other database still grants it anything; its logins then
lose the membership until the next `migrate logins`.

## A VPS with Docker Compose and Caddy (`deploy/vps/`)

The supported production path: one Ubuntu server with Docker, Conduit and Tracebase each in
their own compose project behind one shared Caddy, with generated secrets, migrations and
runtime logins on every deploy, health-gated startup, nightly backups and a restore script.
The runbook, from an empty server to rollback, is [VPS.md](VPS.md).

## Run it with Docker Compose (any machine)

```bash
docker compose up -d --wait                    # db + redis only, for development
docker compose --profile full up --build       # + migrate, gateway, ingest, web
```

The whole stack, in order:

```bash
# 1. Secrets in a file outside the repo (never commit it):
#    BETTER_AUTH_SECRET=<openssl rand -base64 32>
#    CONDUIT_SECRETS_KEY=<openssl rand -base64 32>        # BYOK model keys; unset = fake model only
#    CONDUIT_AGENT_SIGNING_KEY=<openssl rand -base64 32>  # agent tokens; or CONDUIT_DEV_EPHEMERAL_AGENT_KEY=1
# 2. Better Auth's tables. The web app checks for them once at startup, so this comes first:
docker compose up -d --wait db
(cd web && DATABASE_URL=postgres://conduit:conduit@127.0.0.1:15433/conduit pnpm auth:migrate)
# 3. Everything else:
docker compose --env-file ~/conduit.env --profile full up -d --build --wait
```

Only `auth-migrate`, `migrate` and `seed` use the owner (`conduit`). `seed` is a one-shot
after `migrate` that queues the demo workspace's (`acme`) documents when it has none, so
"Continue as demo" has something to show on a fresh stack; restarts leave it alone. `migrate` runs after
`auth-migrate` with `-logins`, so the gateway, the worker and the web app connect as
`conduit_gateway_login`, `conduit_ingest_login` and `conduit_web_login` (dev passwords
`conduit-gateway-dev` and so on; set `GATEWAY_DB_PASSWORD`, `INGEST_DB_PASSWORD`,
`WEB_DB_PASSWORD` in the env file to change them). This works on a volume made before
migration 00100 too: the roles and logins are created on the next `up`.

Compose also runs the embedder (`--profile embed` runs it alone, on 127.0.0.1:18090), makes
`leaf-ir-768` the default space for new workspaces, and starts the gateway with
`CONDUIT_DEV_EPHEMERAL_AGENT_KEY=1` unless you set `CONDUIT_AGENT_SIGNING_KEY`: agent tokens
then stop working at every gateway restart, so set a real key for anything but a laptop.

The web container is healthy once its JWKS answers. The gateway only waits for it to
start: it loads the keys in the background, so until the web app answers, signing in
fails with a 503 while agents keep working. Without the auth tables the web app stays
unhealthy and nobody can sign in: run step 2 and restart `web`. There is no mail provider in compose (`EMAIL_LOG_ONLY=1`): verification and
reset links are printed by `docker compose logs web`. That is for a local stack only;
anyone who can read the log can confirm any address. On a public https origin the web app
refuses `EMAIL_LOG_ONLY` or the placeholder `BETTER_AUTH_SECRET`: set
`RESEND_API_KEY` and `EMAIL_FROM` (compose passes them through) and a real secret.

**Another port or host.** The browser's origin must match `BETTER_AUTH_URL`: Better Auth
trusts only that origin, so a sign-in posted from anywhere else is refused with
`403 INVALID_ORIGIN` and no session is set (this is why the demo sign-in "didn't keep a
session" on port 3014 with `BETTER_AUTH_URL=http://localhost:3001`). The same URL is the
issuer of the API tokens, which the gateway checks (`AUTH_ISSUER`) and allows for CORS. In
compose, set both with `WEB_URL=http://localhost:3014 WEB_PORT=3014`; elsewhere set
`BETTER_AUTH_URL` on the web app and `AUTH_ISSUER` + `CORS_ORIGINS` on the gateway to the
same origin.

Uploads default to local disk on the shared `uploads` volume: the gateway (uid 65532)
writes, the worker reads through group 65532 (`uploads-init` sets the volume's owner
once). To keep uploads in an S3-compatible bucket instead, run the bundled S3 server and
switch the gateway to it:

```bash
STORAGE=s3 docker compose --profile full --profile s3 up --build
```

`s3-init` creates the `conduit-uploads` bucket, and the gateway waits for it. For a real
bucket, set `S3_ENDPOINT`, `S3_REGION`, `S3_BUCKET`, `S3_PATH_STYLE` and the two `AWS_*`
keys in the environment and leave out `--profile s3`.

**Which S3 server compose bundles, and why.** The `s3` profile runs **SeaweedFS**
(`chrislusf/seaweedfs:4.59`, pinned by digest
`sha256:99e4fa17c0e5e449e75faa67957a6216b4c342f9c5ab868474c25d5f028c3aef`). Checked on
2026-12-22: the image is published by SeaweedFS's author, its OCI labels name
`github.com/seaweedfs/seaweedfs` as the source (Apache-2.0), it is a long-running,
widely used project, and both of Conduit's SigV4 clients pass against it (the Go and
Python real-server tests, and the compose stack with the gateway writing and the worker
reading). What was ruled out: `minio/minio` (Docker Hub, no longer published),
`quay.io/minio/minio` (401 without a login), `bitnami/minio` (not found); `pgsty/silo`
pulls, and the earlier tests passed against it (a MinIO fork by the Pigsty project, AGPL-3.0, labels point at
`github.com/pgsty/silo`) but is a young community fork; `rustfs/rustfs` pulls but its image
carries no source label and the project is newer. `MINIO_IMAGE` still overrides the image
(the name is kept for existing setups); it has to accept the same `weed server` arguments.
To test against any other S3 server, start it yourself and point `S3_TEST_ENDPOINT` (tests)
or `S3_ENDPOINT` (stack) at it.

## Anywhere else

1. Provision Postgres 17 with pgvector and a Redis.
2. Run the gateway image's `migrate` once per release, before the new gateway starts,
   as the owner: `MIGRATE_DATABASE_URL=<owner> GATEWAY_DB_PASSWORD=… INGEST_DB_PASSWORD=…
   WEB_DB_PASSWORD=… /usr/local/bin/migrate -dir /migrations -logins up`. Give each
   service its own login's `DATABASE_URL` ([Database roles](#database-roles)).
   Write migrations the previous release can live with (add columns; don't rename).
3. Run the gateway and web containers behind HTTPS, and one or more worker containers
   (`python -m ingest.worker`). Workers can scale freely: jobs are claimed with
   `FOR UPDATE SKIP LOCKED` under a lease.
4. If gateway and workers don't share a disk (most platforms), set `STORAGE=s3`.
5. Run `pnpm auth:migrate` from `web/` against the database once, as the owner, before
   `migrate -logins` (or run `migrate logins` again afterwards) so the web login is
   granted Better Auth's tables.
6. Pass secrets through the platform's secret store as environment variables.
7. Put the web app behind exactly one reverse proxy that sets the client IP, and name its
   header in `AUTH_IP_HEADERS` (for example `cf-connecting-ip`, `x-real-ip`). Better Auth
   keys its sign-in, reset-email and demo rate limits on it; a header holding a list of
   addresses is skipped unless `AUTH_TRUSTED_PROXIES` names the hops that appended them.
   The web app refuses to start on a public https origin without `AUTH_IP_HEADERS`, except
   on Vercel, which replaces `X-Forwarded-For` with the client address. On the gateway, set
   `TRUST_PROXY=1` only behind such a proxy.
8. On SIGTERM the gateway drains for up to 40 s (an approved call can execute for 30 s).
   Set the platform's stop grace period to at least 45 s (`stop_grace_period` in compose,
   `terminationGracePeriodSeconds` on Kubernetes). Give workers a grace above
   `INGEST_SHUTDOWN_GRACE_SECONDS` (8 s).
9. Run the embedder next to the gateway and set `EMBEDDER_URL` on the gateway and the
   workers. To make local embeddings the default: `migrate -default-space leaf-ir-768 up`,
   then move existing workspaces with `python -m ingest.reembed --all-tenants --space
   leaf-ir-768` (or from each workspace's Settings). Gateway and workers need the same
   `CONDUIT_SECRETS_KEY` for BYOK embeddings and sealed notification URLs.
10. Schedule `migrate prune-audit` daily, **as the owner** (the runtime logins are refused on
    `audit_prunes`, by design). It deletes audit rows older than each workspace's retention.
11. Set `GATEWAY_PUBLIC_URL`, `WEB_PUBLIC_URL`, `CONDUIT_SECRET_PEPPER` and a real
    `CONDUIT_AGENT_SIGNING_KEY`. Agent tokens minted before a deploy with `role: user` keep
    working as members until they expire.

## Optional target: Google Cloud (`deploy/gcp/`)

What you would run, why, and what happens when you do. After the first time, a release
is one command (`bash deploy/gcp/deploy.sh`).

### The shape of it on Google Cloud

```
 browser ──► conduit-web (Cloud Run, Next.js :3001) ──JWT──► conduit-gateway (Cloud Run, Go)
                    │                                              │        ▲
                    │                                              │        │ MCP (agents)
                    └──────────── Cloud SQL (Postgres 17 + pgvector) ◄─────┤
                     users, sessions          documents, chunks, jobs       │
                                                     ▲                     │
                         conduit-ingest (Cloud Run job, Python) ───────────┘
                         drains the queue, every 5 min via Cloud Scheduler
```

- **Two Cloud Run services and two jobs.** `conduit-gateway` (Go: the admin API, and
  later `/mcp` and the eight-stage pipeline) and `conduit-web` scale to zero.
  `conduit-migrate` runs the gateway image's `migrate` binary once per deploy.
  `conduit-ingest` runs `python -m ingest.worker --drain`: claim, process, exit.
- **One Cloud SQL instance**, one database. Better Auth's tables belong to `web`;
  everything else belongs to `db/migrations`. The instance is the one piece that is
  **always on** (see Costs). It needs the `vector` extension: Cloud SQL for Postgres 17
  ships pgvector, and migration 00001 runs `CREATE EXTENSION IF NOT EXISTS vector`, which
  works for users created with `gcloud sql users create` (they're `cloudsqlsuperuser`).
- **Secret Manager** holds every secret, including the database password. Nothing secret
  is in git, in an image, or in a plain Cloud Run env var.
- **The browser never talks to the gateway's admin API directly.** The web server mints
  a 15-minute JWT from the session and calls the gateway itself; the gateway checks it
  against the web app's public keys (`/api/auth/jwks`).

### Accounts you need (one-time)

| Account | What for | Cost |
| --- | --- | --- |
| Google Cloud project with billing | Everything above | ~$10–15/month idle (Cloud SQL) |
| gcloud CLI | Running the scripts | Free |
| Cloud SQL Auth Proxy | The one-off auth-table migration from your laptop | Free |
| Google / GitHub OAuth app (optional) | Social sign-in | Free |
| Resend (needed for email sign-up) | Confirmation and reset email | Free tier |
| A domain | `conduit.samanp.xyz` (placeholder) | ~$10/year |

OAuth callback URLs, once the web URL is known: `<WEB_URL>/api/auth/callback/google` and
`<WEB_URL>/api/auth/callback/github`.

### Step 1. Sign in

```bash
gcloud auth login
gcloud auth application-default login     # used by the Cloud SQL proxy
```

### Step 2. Edit `deploy/gcp/config.sh`

Set `PROJECT_ID` and `REGION`. `DOMAIN` is the placeholder `conduit.samanp.xyz`; set
`WEB_URL_OVERRIDE=https://$DOMAIN` only after the domain is mapped to `conduit-web`.

### Step 3. One-time setup: `bash deploy/gcp/setup.sh`

Safe to re-run. In order:

1. Checks billing is linked.
2. Enables Cloud Run, Cloud SQL Admin, Artifact Registry, Cloud Build, Secret Manager,
   Cloud Scheduler, Billing Budgets and IAM.
3. Creates the image repository.
4. Creates the Cloud SQL instance (`db-f1-micro`, Postgres 17, daily backups,
   **point-in-time recovery and deletion protection**, which Tracebase lacked: TB-042)
   and the `conduit` database. About 10 minutes.
5. Creates the owner database user with a random password and stores
   `conduit-db-url-owner` (the migrate job only) and `conduit-db-password` (for
   `auth-migrate.sh`). For each service it generates a runtime password
   (`conduit-db-password-gateway`, `-ingest`, `-web`, read only by the migrate job) and
   that login's URL: `conduit-db-url-gateway`, `conduit-db-url-ingest` (pgx and psycopg
   both read `?host=/cloudsql/...`) and `conduit-db-url-web` (node-postgres). The logins
   themselves are created by the first deploy's migrate job. **No password file is
   written to disk** (Tracebase TB-011/TB-014); `.db-password` is gitignored anyway.
6. Creates the Better Auth signing secret.
7. Asks for the optional OAuth and Resend secrets (hidden input, Enter skips).
8. Creates four service accounts (`conduit-gateway`, `conduit-web`, `conduit-ingest`,
   `conduit-migrate`), each with Cloud SQL access and only its own secrets. Only
   `conduit-migrate` can read the owner's URL.
9. Creates a budget alert. A budget alerts; it doesn't stop spending.

### Step 4. Auth tables: `bash deploy/gcp/auth-migrate.sh`

Reads the password from Secret Manager, starts the Cloud SQL proxy, waits until it
listens, runs `pnpm auth:migrate` through it and stops the proxy.

### Step 5. Deploy: `bash deploy/gcp/deploy.sh`

Run from a clean commit; the image tag is the commit hash.

1. Works out both URLs from the project number (Cloud Run URLs are deterministic).
2. Builds three images on Cloud Build. The gateway image builds from the repo root,
   because it bundles `db/migrations` next to the `gateway` and `migrate` binaries.
3. Runs `conduit-migrate` (`/usr/local/bin/migrate -dir /migrations -logins up`, as the
   owner, under the `conduit-migrate` service account) and waits. It also creates or
   re-passwords the three runtime logins. If it fails, the script stops and the old
   revision keeps serving. Write migrations the
   previous revision can live with (add columns; don't rename in place).
4. Deploys the gateway with the web URL for JWKS, issuer and CORS.
5. Deploys the ingest job and a Cloud Scheduler trigger that executes it every 5
   minutes. A job that dies mid-document leaves its row leased; the lease expires
   (60 s, renewed by a heartbeat while alive) and the next execution resumes it.
6. Deploys the web app on port 3001 with its secrets and `API_URL` pointing at the gateway.
7. Smoke test: `GET /healthz` on the gateway and `/login` on the web app.

### Known gaps before this is real

- **Untested end to end.** See the banner.
- **Uploads need a bucket here.** Cloud Run instances don't share a disk, so set
  `STORAGE=s3` in `config.sh` with `S3_BUCKET` (defaults: endpoint
  `https://storage.googleapis.com`, region `auto`, virtual-hosted style), and give
  `setup.sh` an HMAC key pair for the bucket (stored as `conduit-s3-access-key-id` and
  `conduit-s3-secret-access-key`, readable by the gateway and ingest service accounts).
  `deploy.sh` then passes the settings as env vars and the keys as secrets to the gateway
  and the ingest job, and refuses to deploy if the bucket or a key secret is missing. Like
  the rest of these scripts, never run. Creating the bucket and the HMAC key is manual.
- **The gateway would refuse to start.** `deploy.sh` passes neither `REDIS_URL` nor
  `CONDUIT_AGENT_SIGNING_KEY`, which strict config (Phase 8) requires, nor
  `CONDUIT_SECRETS_KEY`, `GATEWAY_PUBLIC_URL`, `CONDUIT_SECRET_PEPPER` or `EMBEDDER_URL`. Add
  them (keys as secrets), provision a Redis, and either deploy the embedder as a service or
  keep `hashing-v1` as the default space. Its smoke test `curl /healthz` now also needs
  Redis (the web app's JWKS only shows as `degraded` until it answers).
- **The ingest job runs on a schedule.** `INGEST_TRIGGER=cloudrun-job` (execute the
  job on each upload) is reserved but not built; use a polling worker (min instances 1)
  or the 5-minute schedule.
- **Runtime logins are password logins.** Each service has its own login that owns
  nothing ([Database roles](#database-roles)), but with passwords from Secret Manager,
  not Cloud SQL IAM database authentication.
- **The gateway is public.** `/mcp` must be reachable by agents, but the admin API could
  move behind IAM later (TB-066's pattern).
- **Connection budget** (TB-037): keep `gateway max instances × pool size + web max
  instances × pool + jobs` under `db-f1-micro`'s `max_connections`.
- **Rate limiting and readiness need Redis** (Memorystore or a hosted Redis); not provisioned here.
- **Audit retention isn't scheduled.** Add a Cloud Scheduler job running the migrate image's
  `prune-audit` daily as `conduit-migrate`.
- **Auth migrations run from a laptop** (TB-041). Move them into a job built from the
  same tag.

### Rolling back

```bash
gcloud run revisions list --service conduit-web --region <REGION>
gcloud run services update-traffic conduit-web --region <REGION> --to-revisions <previous>=100
```

Same for `conduit-gateway`. Migrations don't roll back automatically.

### Costs (rough, us-central1)

| Piece | Idle | Notes |
| --- | --- | --- |
| Cloud SQL `db-f1-micro` | ~$9–10/month | Always on. Stop it when not demoing: `gcloud sql instances patch conduit-db --activation-policy NEVER` |
| Cloud Run services and jobs | ~$0 | Scale to zero; the ingest job runs for seconds when the queue is empty |
| Cloud Scheduler | ~$0 | 3 free jobs per account |
| Artifact Registry, Cloud Build | cents | Delete old images now and then |

## CI

`.github/workflows/ci.yml` runs the embedder, docs, gateway, ingest, evals (both embedding
spaces, the second with the embedder from source) and web jobs, and an `images` job that
builds all four images, checks the embedder image offline, applies migrations with the
gateway image's `migrate` binary and drains the queue from the ingest image. CI does not
deploy. The Phase 8 jobs have not run on GitHub yet. `.github/workflows/release.yml` builds the
five images `deploy/vps/compose.yml` runs and pushes them to GHCR (`sha-<commit>` on every push
to main, `latest` on main, `<version>` on `v*` tags); it has not run yet either.
