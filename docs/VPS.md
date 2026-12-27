# Conduit on a VPS

The runbook for running Conduit on one Ubuntu server with Docker Compose, next to
Tracebase, behind one shared Caddy. From an empty server to a working workspace, then
backups, upgrades, rollback and what to do when something is wrong. The general
reference (every variable, the database roles) is [DEPLOYMENT.md](DEPLOYMENT.md).

```
                         Internet (80, 443, 443/udp)
                                    |
                 /srv/edge: Caddy (caddy:2.10-alpine), TLS for every host
                    |  docker network "edge"  |                 |
        conduit-web:3001          conduit-gateway:8001     tracebase-... (its own stack)
              |                          |
   ---------- Conduit stack (project "conduit", deploy/vps/compose.yml) ----------
   web (Next.js) --JWT--> gateway (Go) --> embedder (leaf-ir, no network)
        |                    |   \
        |                    |    redis (password, AOF)
        +------> postgres 17 + pgvector <------ ingest worker (Python)
                  owner: conduit; services log in as conduit_*_login
```

- `https://CONDUIT_WEB_HOST` is the web app (sign-in, the admin UI).
- `https://CONDUIT_API_HOST` is the gateway: `/mcp`, `/oauth/token`, `/.well-known/...`
  and `/v1`. Agents and Tracebase call it.
- Only Caddy publishes ports. Postgres, Redis and the embedder sit on a network with no
  route out; web, gateway and worker also get an outbound network (model providers,
  Resend, OAuth, webhooks).
- Every service connects to Postgres as its own login, which owns no table and can't
  touch the audit log's triggers. Only the one-shot jobs (`auth-migrate`, `migrate`,
  `seed`, `prune-audit`) and backups use the owner.

## Files

| File | What it is |
| --- | --- |
| `deploy/vps/edge/compose.yml`, `deploy/vps/edge/Caddyfile` | The shared Caddy stack. Tracebase ships the same two files; whichever product is installed first creates `/srv/edge` and the other reuses it |
| `deploy/vps/edge.sh` | `install` (copy the edge files to `/srv/edge` if missing, create the `edge` network, start Caddy), `site <name> <file>` (install a site file and reload), `reload`, `status` |
| `deploy/vps/compose.yml` | Conduit's stack: postgres, redis, embedder, web, gateway, ingest, and the jobs auth-migrate, migrate, uploads-init, seed (profile `seed`), prune-audit (profile `ops`) |
| `deploy/vps/conduit.caddy.tmpl` | Conduit's two Caddy sites; `deploy.sh` renders it into `/srv/edge/sites/conduit.caddy` |
| `deploy/vps/.env.example` | Every setting, explained. `.env` itself is written by `init-env.sh` |
| `deploy/vps/init-env.sh` | Writes `.env` (mode 600) with generated passwords and keys |
| `deploy/vps/deploy.sh` | Build or pull, migrate, start, wait for health, install the site, print the URLs. Safe to re-run |
| `deploy/vps/backup.sh`, `deploy/vps/restore.sh` | Database dump, roles and uploads; restore into a scratch database or over the live one |
| `deploy/vps/conduit-backup.service`, `.timer` | systemd units: the nightly backup and audit pruning |
| `.github/workflows/release.yml` | Builds the images and pushes them to GHCR on pushes to main and `v*` tags |

## 1. Size the server

One VPS for both products: Ubuntu 24.04 LTS, x86-64, **4 GB of RAM minimum, 8 GB
recommended**, 2 vCPUs or more, 40 GB of disk or more (images take about 4 GB, then the
database, uploads and 14 days of backups).

Conduit's memory caps (docker limits, set in `.env`; they are ceilings, not reservations):

| Service | Cap | Typical use |
| --- | --- | --- |
| postgres | 768m (`POSTGRES_MEMORY`), shared_buffers 128MB | 100 to 300 MB |
| redis | 128m, maxmemory 96mb | under 20 MB |
| embedder | 512m | about 250 MB |
| gateway | 384m | 30 to 80 MB |
| ingest | 768m | 100 MB idle, more while extracting a large PDF |
| web | 512m (heap 320 MB) | 150 to 250 MB |

That is about 1 GB in steady use and a 3 GB worst case for Conduit, so on a 4 GB box with
Tracebase add 2 GB of swap (step 2) and leave the caps as they are. On 8 GB raise
`POSTGRES_MEMORY` to `2g` and `POSTGRES_SHARED_BUFFERS` to `512MB`. Building the images
on the server needs about 2 GB free while the web image builds; on a 4 GB box either
build with the other stack's services running and swap on, or deploy with `--pull`
(images from GHCR, step 7).

## 2. Provision the server

As root on the new server (or with sudo). Replace `deploy` with your user name.

```bash
# A user with sudo and your SSH key
adduser --disabled-password --gecos "" deploy
usermod -aG sudo deploy
install -d -m 700 -o deploy -g deploy /home/deploy/.ssh
cp ~/.ssh/authorized_keys /home/deploy/.ssh/authorized_keys     # the key the provider installed
chown deploy:deploy /home/deploy/.ssh/authorized_keys && chmod 600 /home/deploy/.ssh/authorized_keys
echo 'deploy ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/deploy     # or give it a password instead

# SSH: keys only, no root login. Check you can log in as deploy in a second terminal first.
cat > /etc/ssh/sshd_config.d/10-hardening.conf <<'EOF'
PasswordAuthentication no
KbdInteractiveAuthentication no
PermitRootLogin no
EOF
systemctl reload ssh

# Firewall: SSH, HTTP, HTTPS and HTTP/3
apt-get update && apt-get install -y ufw
ufw default deny incoming && ufw default allow outgoing
ufw allow 22/tcp && ufw allow 80/tcp && ufw allow 443/tcp && ufw allow 443/udp
ufw --force enable

# Security updates on their own
apt-get install -y unattended-upgrades
dpkg-reconfigure -f noninteractive unattended-upgrades

# 2 GB of swap (on a 4 GB box)
fallocate -l 2G /swapfile && chmod 600 /swapfile && mkswap /swapfile && swapon /swapfile
echo '/swapfile none swap sw 0 0' >> /etc/fstab
```

Docker publishes ports past ufw's rules. That is why nothing but Caddy publishes a port:
every Conduit service is reachable only on docker networks.

Install Docker Engine and the compose plugin from Docker's repository
(docs.docker.com/engine/install/ubuntu):

```bash
apt-get install -y ca-certificates curl git openssl
install -m 0755 -d /etc/apt/keyrings
curl -fsSL https://download.docker.com/linux/ubuntu/gpg -o /etc/apt/keyrings/docker.asc
chmod a+r /etc/apt/keyrings/docker.asc
echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu $(. /etc/os-release && echo "$VERSION_CODENAME") stable" \
  > /etc/apt/sources.list.d/docker.list
apt-get update
apt-get install -y docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
usermod -aG docker deploy        # log out and in again for it to apply
docker compose version
```

The `docker` group is root-equivalent; only give it to people who may administer the box.

## 3. DNS

Point two names at the server, plus Tracebase's own:

| Record | Name | Value |
| --- | --- | --- |
| A | `conduit.example.com` | the server's IPv4 |
| A | `api.conduit.example.com` | the server's IPv4 |
| AAAA | both of the above | the server's IPv6, if it has one (omit otherwise: a wrong AAAA record breaks certificate issuance) |

Check before deploying: `dig +short conduit.example.com` and `dig +short
api.conduit.example.com` print the server's address. Caddy asks Let's Encrypt for both
certificates on the first request; if DNS isn't there yet it retries on its own.

## 4. Clone the repositories

Both products live under `/srv/apps`, the shared Caddy in `/srv/edge`, backups in
`/srv/backups`:

```bash
sudo install -d -o "$USER" -g "$USER" /srv/apps /srv/edge /srv/backups
cd /srv/apps
git clone https://github.com/samanx10/conduit.git
git clone https://github.com/samanx10/tracebase.git      # if it runs here too
```

For a private repository, use a deploy key (`ssh-keygen -t ed25519`, add the public key
to the repository's Deploy keys, read-only) and the `git@github.com:` URL.

## 5. The edge (Caddy), once per server

```bash
cd /srv/apps/conduit/deploy/vps
./edge.sh install --email ops@example.com
```

It copies `edge/compose.yml` and `edge/Caddyfile` to `/srv/edge` if they aren't there,
writes `/srv/edge/.env` with `ACME_EMAIL`, creates the docker network `edge` if it is
missing, and starts `edge-caddy-1`. If Tracebase was installed first, this finds its
files and network and leaves them alone. Each product adds its sites as files in
`/srv/edge/sites/` (`conduit.caddy`, `tracebase.caddy`); the Caddyfile imports them all.

## 6. Configuration

```bash
cd /srv/apps/conduit/deploy/vps
./init-env.sh --web-host conduit.example.com --api-host api.conduit.example.com --email ops@example.com
```

Without flags it asks. It writes `deploy/vps/.env`, mode 600, with generated values:
the owner's and the three runtime logins' database passwords, the Redis password,
`BETTER_AUTH_SECRET`, `CONDUIT_SECRETS_KEY`, `CONDUIT_AGENT_SIGNING_KEY` (an Ed25519
seed, base64), `CONDUIT_SECRET_PEPPER` and `METRICS_TOKEN`. It refuses to overwrite an
existing `.env` without `--force`, because new secrets lock everyone out of a running
deployment. `.env.example` explains every key.

**Keep a copy of `.env` outside the server** (a password manager). The backups don't
contain it, and a restored database is unreadable in places without
`CONDUIT_SECRETS_KEY` (sealed provider keys) and `CONDUIT_SECRET_PEPPER` (agent secrets).

### Email: required

Sign-up sends a confirmation link and the web app won't create unconfirmed accounts. On
a public https origin it refuses to print links to the log (`EMAIL_LOG_ONLY`), because
anyone who can read the log could then confirm any address or reset any password. So
before the first sign-up:

1. Create a [Resend](https://resend.com) account, add your domain and its DNS records
   (SPF, DKIM), wait until it shows Verified.
2. Create an API key with sending access.
3. In `.env`: `RESEND_API_KEY=re_...` and `EMAIL_FROM=Conduit <auth@example.com>` (an
   address on the verified domain). The gateway uses the same pair for email
   notification channels.

### Social sign-in: optional

A provider's button appears once both of its values are set.

- **Google:** Google Cloud console, APIs & Services, Credentials, OAuth client ID, type
  Web application. Authorized redirect URI:
  `https://conduit.example.com/api/auth/callback/google`. Scopes: openid, email, profile.
  Set `GOOGLE_CLIENT_ID` and `GOOGLE_CLIENT_SECRET`.
- **GitHub:** Settings, Developer settings, OAuth Apps, New. Homepage URL
  `https://conduit.example.com`, authorization callback URL
  `https://conduit.example.com/api/auth/callback/github`. Set `GITHUB_CLIENT_ID` and
  `GITHUB_CLIENT_SECRET`. One OAuth app per environment (GitHub allows one callback).

## 7. Deploy

```bash
cd /srv/apps/conduit/deploy/vps
./deploy.sh              # builds the images from this checkout
# or, with images from GHCR (release.yml):
IMAGE_TAG=sha-<commit sha> ./deploy.sh --pull
```

In order, it:

1. checks `.env`, docker, the compose plugin and the `edge` network;
2. builds the five images (`--build`, the default) or pulls them (`--pull`);
3. starts Postgres and Redis and waits until they are healthy;
4. runs `auth-migrate` (Better Auth's tables, as the owner);
5. runs `migrate -logins up` (db/migrations, then creates the runtime logins or resets
   their passwords to the ones in `.env`, and re-grants Better Auth's tables). If it
   fails the script stops and the running services are not touched;
6. runs the demo seed if `SEED_DEMO=1`;
7. starts the embedder and web, then gateway and worker, and waits until each is healthy
   (the gateway's healthcheck is its own `/readyz`);
8. renders `conduit.caddy.tmpl` and installs it with `edge.sh site conduit` (a site Caddy
   rejects is taken back out, so the other sites keep working);
9. records the deploy in `deploy/vps/.deploy-history` (time, tag, mode, commit);
10. waits up to two minutes for `https://api.../readyz` through Caddy, and prints the URLs.

Packages pushed to GHCR from a private repository are private: on the server, `echo
<token> | docker login ghcr.io -u <user> --password-stdin` with a personal access token
that has `read:packages`, or make the packages public in the repository's Packages
settings. The images are built for linux/amd64; on an arm64 server use `--build`.

### The first workspace owner

Open `https://conduit.example.com`, sign up with email (or Google or GitHub), click the
link in the confirmation mail, and name your workspace on the onboarding page. Whoever
creates a workspace is its owner; invite others from Settings, Members. "Load sample
documents" on the empty Documents page adds the sample corpus to your workspace, and
Agents, New agent creates an agent from a preset and shows its secret and an MCP key
once, with connect snippets that already use `https://api.conduit.example.com`.

The read-only demo ("Continue as demo") needs `SEED_DEMO=1` and a re-run of `./deploy.sh`.

## 8. Connect Tracebase

By default Tracebase calls Conduit like any agent would, at the public URL: in Conduit,
create an agent from the **Tracebase** preset, copy the `conduit-connect:v1:` string it
prints, and paste it in Tracebase's Conduit settings (or set its Conduit URL to
`https://api.conduit.example.com`). Set `TRACEBASE_WEB_URL=https://<tracebase host>` in
Conduit's `.env` for the "Open in Tracebase" links, then `./deploy.sh`.

**Internal alternative.** Both stacks are on the `edge` network, so Tracebase's server
can reach `http://conduit-gateway:8001` without leaving the box. The address is
private, so Tracebase refuses it unless its `CONDUIT_URL_ALLOW_PRIVATE=true`, and the
Tracebase service that makes the calls has to join the `edge` network. The public URL
costs one TLS hop and needs nothing special; the internal one saves that hop and keeps
working if DNS breaks. Connection strings and connect snippets always carry the public
URL (`GATEWAY_PUBLIC_URL`).

## 9. Backups

```bash
cd /srv/apps/conduit/deploy/vps
./backup.sh
sudo cp conduit-backup.service conduit-backup.timer /etc/systemd/system/
sudo systemctl daemon-reload && sudo systemctl enable --now conduit-backup.timer
systemctl list-timers conduit-backup.timer
```

Each run writes to `BACKUP_DIR` (`/srv/backups/conduit`, mode 700):

- `conduit-db-<time>.dump.gz`: `pg_dump` custom format, gzipped, checked with
  `pg_restore --list` before it is kept;
- `conduit-roles-<time>.sql.gz`: the cluster's roles (`pg_dumpall --roles-only`), so a
  new server gets the group roles the dump's grants name;
- `conduit-uploads-<time>.tar.gz`: the uploads volume (`STORAGE=local` only; with S3, use
  the bucket's versioning).

It keeps the newest `BACKUP_KEEP` (14) of each. With `BACKUP_RCLONE_REMOTE` set (and
`rclone config` done) or `BACKUP_S3_URI` (and the aws CLI configured) it also copies the
new files off the box. Do one of the two: a backup on the same disk doesn't survive
losing the server. The timer's service also runs `prune-audit` (audit rows past each
workspace's retention, as the owner). Logs: `journalctl -u conduit-backup`.

## 10. Restore

Check a backup without touching anything, into a scratch database next to the live one:

```bash
./restore.sh --db /srv/backups/conduit/conduit-db-<time>.dump.gz --target conduit_restore_check
./restore.sh --drop-target conduit_restore_check
```

Replace the live data (stops web, gateway and worker, keeps the replaced database as
`conduit_previous` until you drop it, re-runs `migrate -logins`, starts everything):

```bash
./restore.sh --db .../conduit-db-<time>.dump.gz --uploads .../conduit-uploads-<time>.tar.gz --live
```

On a new server: steps 2 to 6 with the **old `.env`**, then `./deploy.sh` once (it
creates the empty stack), then `./restore.sh --db ... --roles .../conduit-roles-<time>.sql.gz
--uploads ... --live --yes`.

## 11. Upgrades and rollback

**Upgrade:**

```bash
cd /srv/apps/conduit && git pull
cd deploy/vps && ./backup.sh && ./deploy.sh            # or IMAGE_TAG=sha-<new sha> ./deploy.sh --pull
```

Migrations run before the new services start. The old containers keep serving until
compose replaces them, service by service, so expect a few seconds of errors on the web
app while it restarts.

**Rollback.** Images roll back; the schema doesn't. Migrations are forward-only and are
written so the previous release still works on the new schema (columns are added, not
renamed), so going back one release is:

```bash
tail deploy/vps/.deploy-history              # the tag (or commit) that ran before
IMAGE_TAG=sha-<previous sha> ./deploy.sh --pull
# built from source instead: git checkout <previous commit> && ./deploy.sh
```

Re-running `migrate` with the older image is harmless (it applies nothing it doesn't
know). If a release's migration did break the previous one's assumptions, or data went
wrong, restore the backup taken before the upgrade (`./restore.sh ... --live`) and then
deploy the previous tag.

## 12. Logs, health and metrics

```bash
cd /srv/apps/conduit/deploy/vps
docker compose ps                                   # state and health of every service
docker compose logs -f --tail 100 gateway web ingest
curl -fsS https://api.conduit.example.com/readyz    # {"status":"ok",...}; 503 names what is down
curl -fsS https://api.conduit.example.com/livez
docker logs -f edge-caddy-1                          # certificates, proxy errors
docker stats --no-stream                            # memory against the caps
```

Logs are JSON (gateway, worker) and rotated by docker (10 MB, 5 files per container).
`/readyz` checks the database, Redis, the embedder and the web app's signing keys. The
last two report `degraded` without taking the gateway out of service: without the
embedder search runs keyword-only; without the keys (web down or still starting) agents
and API keys keep working and people's requests answer 503 until the keys load.
`/metrics` (Prometheus) answers 404 on the public host; scrape it from a container on the
`edge` network: `http://conduit-gateway:8001/metrics` with `Authorization: Bearer
$METRICS_TOKEN`.

## 13. Vercel

The VPS web app replaces a Vercel deployment of `web/`. `web/vercel.json` only says which
branches Vercel builds (main). If the Vercel project exists and the VPS is now
production, disconnect it so pushes to main stop deploying there: in Vercel, the project's
Settings, Git, Disconnect (or delete the project), or set `"main": false` under
`git.deploymentEnabled` in `web/vercel.json`. The file is harmless when no Vercel project
is linked, so it is kept for anyone who prefers Vercel for the web app (then run the
gateway on the VPS and point the Vercel app's `API_URL` at its public URL).

## 14. Troubleshooting

| Symptom | Cause and fix |
| --- | --- |
| `deploy.sh: no docker network 'edge'` | Run `./edge.sh install` first |
| `required variable ... is missing a value: run init-env.sh` | `.env` is missing a key: compare with `.env.example` |
| Certificate errors, Caddy log says `NXDOMAIN` or `timeout during connect` | DNS doesn't point here yet, a stale AAAA record, or ports 80/443 closed (ufw, the provider's firewall). Caddy retries; check with `dig` and `curl -v http://<host>` |
| Sign-up fails with "Email is not configured" or "EMAIL_LOG_ONLY is for local use" | Set `RESEND_API_KEY` and `EMAIL_FROM`, run `./deploy.sh` |
| Mail doesn't arrive | Resend dashboard, Logs. The `EMAIL_FROM` domain must be verified there |
| `403 INVALID_ORIGIN` on sign-in | The browser's origin isn't `https://CONDUIT_WEB_HOST`: open the site by that exact name |
| web unhealthy, "AUTH_IP_HEADERS is not set" | compose sets it to `x-real-ip`; a custom setup must name the header its proxy sets |
| gateway exits with `missing required settings: ...` | Strict config: the named variables are empty in `.env` |
| gateway unhealthy, `/readyz` 503 with `redis` | Redis is down or `REDIS_PASSWORD` changed without recreating both: `docker compose up -d redis gateway` |
| Signing in fails with 503 "can't check sign-ins yet", `/readyz` shows `signing_keys: degraded` | The gateway hasn't loaded the web app's keys: web is down or unhealthy (`docker compose ps web`, `docker compose logs web`). The gateway retries every 30 s at most and needs no restart |
| `signing_keys` stays `degraded` while web is healthy; the gateway logs "web app signing keys still unavailable" (an error, after 5 minutes) | `AUTH_JWKS_URL` is wrong: the log line names the URL it fetches and why it failed. `compose.yml` sets it to `http://web:3001/api/auth/jwks`; put that back if it was changed, and `./deploy.sh` |
| `migrate` fails | Read its output (`docker compose run --rm migrate`); nothing else was changed. Fix and re-run `./deploy.sh` |
| `password authentication failed for user "conduit_*_login"` | A login's password in `.env` changed: `docker compose run --rm migrate` resets them, then restart the service |
| Search says "keyword only" / degraded | The embedder is down or loading: `docker compose logs embedder` |
| Uploads stay queued | `docker compose logs ingest`; the worker waits for the embedder |
| A container is killed (`OOMKilled` in `docker inspect`) | Raise its cap in `.env` (`INGEST_MEMORY`, `WEB_MEMORY`, ...) and `./deploy.sh`, or add RAM |
| `docker compose` builds run out of memory on a 4 GB box | Add swap (step 2), or deploy with `--pull` |
| `edge.sh site`: "Caddy refused" | The rendered site file is invalid; the previous one was put back. `docker logs edge-caddy-1` |

## 15. Testing the whole setup on a laptop

The same files run on a Mac or Linux laptop with Docker, using `*.localhost` names that
Caddy serves with its own internal CA (no DNS, no Let's Encrypt). `EMAIL_LOG_ONLY=1` is
accepted only on `*.localhost`, so the sign-up link appears in `docker compose logs web`.

**Use another project name on a machine that runs the development stack.** The root
`docker-compose.yml` is also the compose project `conduit`, and two compose files under
one project name share container and volume names: this stack's Postgres would open the
development database's data directory while that one is running. `deploy.sh` and
`restore.sh` refuse to touch a project whose containers came from another compose file;
set `COMPOSE_PROJECT_NAME`. The scripts read their settings from `ENV_FILE` (default
`deploy/vps/.env`).

```bash
export COMPOSE_PROJECT_NAME=conduit-vpstest EDGE_DIR=/tmp/edge-test ENV_FILE=/tmp/conduit-vpstest.env
mkdir -p "$EDGE_DIR" && deploy/vps/edge.sh install --email test@example.com
deploy/vps/init-env.sh --web-host conduit.localhost --api-host api.conduit.localhost --email test@example.com --output "$ENV_FILE"
CURL_INSECURE=1 CURL_RESOLVE=api.conduit.localhost:443:127.0.0.1 deploy/vps/deploy.sh
curl -k --resolve api.conduit.localhost:443:127.0.0.1 https://api.conduit.localhost/readyz
BACKUP_DIR=/tmp/conduit-vpstest-backups deploy/vps/backup.sh
```

If ports 80 and 443 are taken, put `EDGE_HTTP_PORT=8080` and `EDGE_HTTPS_PORT=8443` in
the edge directory's `.env` (Caddy's redirects then name the wrong port; it is for
testing only). Tear down with `docker compose -p "$COMPOSE_PROJECT_NAME" -f
deploy/vps/compose.yml --env-file "$ENV_FILE" down -v`, remove `$EDGE_DIR/sites/conduit.caddy`, and, if no other
stack uses the edge, `docker compose -p edge --project-directory "$EDGE_DIR" down -v`.

The scripts' syntax is checked with the docs:

```bash
# ci-check
for f in deploy/vps/*.sh; do bash -n "$f"; done
```
