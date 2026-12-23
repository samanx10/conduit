#!/usr/bin/env bash
# Writes deploy/vps/.env with strong generated secrets (docs/VPS.md, step 5).
#
#   ./init-env.sh                                   asks for the hosts and the ACME email
#   ./init-env.sh --web-host conduit.example.com --api-host api.conduit.example.com \
#                 --email ops@example.com [--resend-key re_...] [--email-from 'Conduit <auth@example.com>'] \
#                 [--tracebase-url https://tracebase.example.com] [--output FILE] [--force]
#
# Refuses to overwrite an existing file without --force: regenerating the secrets
# of a running deployment locks everyone out (sessions, agent tokens, sealed keys).
# The file is created mode 600. Never commit it.
set -euo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
OUT="$HERE/.env"
WEB_HOST="" API_HOST="" ACME_EMAIL="" RESEND_KEY="" EMAIL_FROM="" TRACEBASE_URL="" FORCE=0

die() { echo "init-env.sh: $*" >&2; exit 1; }

while [ $# -gt 0 ]; do
  case $1 in
    --web-host) WEB_HOST=${2:?}; shift 2 ;;
    --api-host) API_HOST=${2:?}; shift 2 ;;
    --email) ACME_EMAIL=${2:?}; shift 2 ;;
    --resend-key) RESEND_KEY=${2:?}; shift 2 ;;
    --email-from) EMAIL_FROM=${2:?}; shift 2 ;;
    --tracebase-url) TRACEBASE_URL=${2:?}; shift 2 ;;
    --output) OUT=${2:?}; shift 2 ;;
    --force) FORCE=1; shift ;;
    -h|--help) sed -n '2,12p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) die "unknown option $1" ;;
  esac
done

if [ -e "$OUT" ] && [ "$FORCE" != 1 ]; then
  die "$OUT exists. Keep it (its secrets are in use), or pass --force to replace it."
fi
command -v openssl >/dev/null || die "openssl is required"

ask() {
  local var=$1 prompt=$2 value
  if [ -z "${!var}" ]; then
    [ -t 0 ] || die "missing --${3} (no terminal to ask on)"
    read -r -p "$prompt: " value
    printf -v "$var" '%s' "$value"
  fi
}
ask WEB_HOST "Web app host (e.g. conduit.example.com)" web-host
ask API_HOST "Gateway host (e.g. api.conduit.example.com)" api-host
ask ACME_EMAIL "Email for Let's Encrypt" email

host_re='^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$'
[[ $WEB_HOST =~ $host_re ]] || die "web host '$WEB_HOST' is not a hostname (no scheme, no path)"
[[ $API_HOST =~ $host_re ]] || die "api host '$API_HOST' is not a hostname (no scheme, no path)"
[ "$WEB_HOST" != "$API_HOST" ] || die "the web app and the gateway need two different hosts"
[[ $ACME_EMAIL == *@* ]] || die "'$ACME_EMAIL' is not an email address"

# URL-safe (hex) for anything that goes into a connection URL; base64 32 bytes for keys.
hex() { openssl rand -hex "$1"; }
b64() { openssl rand -base64 32 | tr -d '\n'; }

LOCAL=""
case $WEB_HOST in localhost|*.localhost) LOCAL=1 ;; esac

tmp=$(mktemp "$OUT.XXXXXX")
trap 'rm -f "$tmp"' EXIT
chmod 600 "$tmp"
cat > "$tmp" <<EOF
# Conduit on a VPS: written by init-env.sh on $(date -u +%Y-%m-%dT%H:%M:%SZ).
# Every key is explained in .env.example next to this file. Mode 600; never commit it.
# Back it up somewhere safe: without CONDUIT_SECRETS_KEY and CONDUIT_SECRET_PEPPER a
# restored database can't open its sealed keys or check its agents' secrets.

# --- Hosts (DNS A/AAAA records pointing at this server) ---
CONDUIT_WEB_HOST=$WEB_HOST
CONDUIT_API_HOST=$API_HOST
ACME_EMAIL=$ACME_EMAIL

# --- Images ---
IMAGE_REGISTRY=ghcr.io/samanx10
IMAGE_TAG=latest

# --- Database: the owner and the three runtime logins ---
POSTGRES_PASSWORD=$(hex 24)
GATEWAY_DB_PASSWORD=$(hex 24)
INGEST_DB_PASSWORD=$(hex 24)
WEB_DB_PASSWORD=$(hex 24)

# --- Redis ---
REDIS_PASSWORD=$(hex 24)

# --- Keys (keep them: rotating one has consequences, see .env.example) ---
BETTER_AUTH_SECRET=$(b64)
CONDUIT_SECRETS_KEY=$(b64)
CONDUIT_AGENT_SIGNING_KEY=$(b64)
CONDUIT_SECRET_PEPPER=$(b64)
METRICS_TOKEN=$(hex 32)

# --- Email (required for sign-up on a public host) ---
RESEND_API_KEY=$RESEND_KEY
EMAIL_FROM=$EMAIL_FROM
EMAIL_LOG_ONLY=${LOCAL}

# --- Social sign-in (optional; callbacks: https://$WEB_HOST/api/auth/callback/{google,github}) ---
GOOGLE_CLIENT_ID=
GOOGLE_CLIENT_SECRET=
GITHUB_CLIENT_ID=
GITHUB_CLIENT_SECRET=

# --- Tracebase (optional): its web app, for "Open in Tracebase" links ---
TRACEBASE_WEB_URL=$TRACEBASE_URL

# --- Uploads: local volume (default) or an S3-compatible bucket ---
STORAGE=local
S3_ENDPOINT=
S3_REGION=us-east-1
S3_BUCKET=
S3_PREFIX=
S3_PATH_STYLE=false
AWS_ACCESS_KEY_ID=
AWS_SECRET_ACCESS_KEY=

# --- Demo workspace (acme, "Continue as demo"): 1 to seed it on deploy ---
SEED_DEMO=0

# --- Backups (backup.sh) ---
BACKUP_DIR=/srv/backups/conduit
BACKUP_KEEP=14
BACKUP_RCLONE_REMOTE=
BACKUP_S3_URI=
EOF
mv "$tmp" "$OUT"
trap - EXIT
chmod 600 "$OUT"

echo "wrote $OUT (mode 600)"
if [ -z "$RESEND_KEY" ] && [ -z "$LOCAL" ]; then
  echo "next: set RESEND_API_KEY and EMAIL_FROM in it; sign-up mail can't be sent without them."
fi
echo "then: ./deploy.sh"
