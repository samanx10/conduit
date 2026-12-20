#!/usr/bin/env bash
# Creates or updates Better Auth's tables (users, sessions, accounts, jwks) in Cloud SQL.
# Run once after setup.sh, and again whenever the auth config adds fields.
# Needs the Cloud SQL Auth Proxy: https://cloud.google.com/sql/docs/postgres/sql-proxy
# UNTESTED: adapted from Tracebase, never run for Conduit.
set -euo pipefail
cd "$(dirname "$0")"
source ./config.sh

# The password comes from Secret Manager, never from a file in the repo (TB-011/TB-014).
DB_PASSWORD=$(gcloud secrets versions access latest --secret conduit-db-password --project "$PROJECT_ID")
CONN=$(gcloud sql instances describe "$SQL_INSTANCE" --project "$PROJECT_ID" --format 'value(connectionName)')
PORT=15499
# The proxy uses your gcloud login (application-default credentials) to open an
# encrypted tunnel to the instance; nothing is exposed to the internet.
cloud-sql-proxy "$CONN" --port "$PORT" &
PROXY=$!
trap 'kill $PROXY 2>/dev/null' EXIT
# Wait for the proxy to listen instead of a fixed sleep (TB-041).
for _ in $(seq 30); do nc -z 127.0.0.1 "$PORT" 2>/dev/null && break; sleep 1; done
nc -z 127.0.0.1 "$PORT" || { echo "Cloud SQL proxy did not start"; exit 1; }

cd ../../web
DATABASE_URL="postgres://$DB_USER:$DB_PASSWORD@127.0.0.1:$PORT/$DB_NAME" \
BETTER_AUTH_URL="http://migrate.invalid" BETTER_AUTH_SECRET="migrate-only-placeholder-000000000000" \
  pnpm auth:migrate
unset DB_PASSWORD
echo "Better Auth tables are up to date."
