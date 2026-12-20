# Deploying Conduit

> **Status: deferred and untested.** Production hosting is a separate decision
> (docs/SHIP-PLAN.md, decision 2). Development runs on Docker Postgres + Redis. The
> scripts in `deploy/gcp/` are adapted from Tracebase's working ones, but nobody has
> run them against a Conduit project. Expect to fix things on the first run. Nothing in
> this repo calls `gcloud` automatically.

What you would run, why, and what happens when you do. After the first time, a release
is one command (`bash deploy/gcp/deploy.sh`).

## The shape of it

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

## Accounts you need (one-time)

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

## Step 1. Sign in

```bash
gcloud auth login
gcloud auth application-default login     # used by the Cloud SQL proxy
```

## Step 2. Edit `deploy/gcp/config.sh`

Set `PROJECT_ID` and `REGION`. `DOMAIN` is the placeholder `conduit.samanp.xyz`; set
`WEB_URL_OVERRIDE=https://$DOMAIN` only after the domain is mapped to `conduit-web`.

## Step 3. One-time setup: `bash deploy/gcp/setup.sh`

Safe to re-run. In order:

1. Checks billing is linked.
2. Enables Cloud Run, Cloud SQL Admin, Artifact Registry, Cloud Build, Secret Manager,
   Cloud Scheduler, Billing Budgets and IAM.
3. Creates the image repository.
4. Creates the Cloud SQL instance (`db-f1-micro`, Postgres 17, daily backups,
   **point-in-time recovery and deletion protection**, which Tracebase lacked: TB-042)
   and the `conduit` database. About 10 minutes.
5. Creates the database user with a random password and stores `conduit-db-url`
   (gateway and ingest: pgx and psycopg both read `?host=/cloudsql/...`),
   `conduit-db-url-web` (node-postgres) and `conduit-db-password`. **No password file is
   written to disk** (Tracebase TB-011/TB-014); `.db-password` is gitignored anyway.
6. Creates the Better Auth signing secret.
7. Asks for the optional OAuth and Resend secrets (hidden input, Enter skips).
8. Creates three service accounts (`conduit-gateway`, `conduit-web`, `conduit-ingest`),
   each with Cloud SQL access and only its own secrets.
9. Creates a budget alert. A budget alerts; it doesn't stop spending.

## Step 4. Auth tables: `bash deploy/gcp/auth-migrate.sh`

Reads the password from Secret Manager, starts the Cloud SQL proxy, waits until it
listens, runs `pnpm auth:migrate` through it and stops the proxy.

## Step 5. Deploy: `bash deploy/gcp/deploy.sh`

Run from a clean commit; the image tag is the commit hash.

1. Works out both URLs from the project number (Cloud Run URLs are deterministic).
2. Builds three images on Cloud Build. The gateway image builds from the repo root,
   because it bundles `db/migrations` next to the `gateway` and `migrate` binaries.
3. Runs `conduit-migrate` (`/usr/local/bin/migrate -dir /migrations up`) and waits. If it
   fails, the script stops and the old revision keeps serving. Write migrations the
   previous revision can live with (add columns; don't rename in place).
4. Deploys the gateway with the web URL for JWKS, issuer and CORS.
5. Deploys the ingest job and a Cloud Scheduler trigger that executes it every 5
   minutes. A job that dies mid-document leaves its row leased; the lease expires
   (60 s, renewed by a heartbeat while alive) and the next execution resumes it.
6. Deploys the web app on port 3001 with its secrets and `API_URL` pointing at the gateway.
7. Smoke test: `GET /healthz` on the gateway and `/login` on the web app.

## Known gaps before this is real

- **Untested end to end.** See the banner.
- **Uploads have nowhere to live.** `documents.source_uri` is a local path today. The
  upload endpoint (Phase 2) needs a bucket (or Postgres large objects) that the ingest
  job can read, and should execute the job on enqueue instead of waiting for the schedule.
- **One database login for all three services** (Tracebase TB-030/TB-043). Split into
  per-service roles before real tenants.
- **The gateway is public.** `/mcp` must be reachable by agents, but the admin API could
  move behind IAM later (TB-066's pattern).
- **Connection budget** (TB-037): keep `gateway max instances × pool size + web max
  instances × pool + jobs` under `db-f1-micro`'s `max_connections`.
- **Rate limiting needs Redis** (Memorystore or a hosted Redis); not provisioned here.
- **Auth migrations run from a laptop** (TB-041). Move them into a job built from the
  same tag.

## Rolling back

```bash
gcloud run revisions list --service conduit-web --region <REGION>
gcloud run services update-traffic conduit-web --region <REGION> --to-revisions <previous>=100
```

Same for `conduit-gateway`. Migrations don't roll back automatically.

## Costs (rough, us-central1)

| Piece | Idle | Notes |
| --- | --- | --- |
| Cloud SQL `db-f1-micro` | ~$9–10/month | Always on. Stop it when not demoing: `gcloud sql instances patch conduit-db --activation-policy NEVER` |
| Cloud Run services and jobs | ~$0 | Scale to zero; the ingest job runs for seconds when the queue is empty |
| Cloud Scheduler | ~$0 | 3 free jobs per account |
| Artifact Registry, Cloud Build | cents | Delete old images now and then |

## Local alternative (what actually runs today)

```bash
docker compose up -d --wait                    # db + redis only
docker compose --profile full up --build       # + migrate, gateway, ingest, web
```

The `full` profile needs Better Auth's tables first: `cd web && pnpm auth:migrate` against
`postgres://conduit:conduit@127.0.0.1:15433/conduit`.

## CI

`.github/workflows/ci.yml` runs the gateway, ingest, evals and web jobs, and an `images`
job that builds all three images, applies migrations with the gateway image's `migrate`
binary and drains the queue from the ingest image. CI does not deploy.
