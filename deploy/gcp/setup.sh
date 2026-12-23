#!/usr/bin/env bash
# One-time setup of a Google Cloud project for Conduit. Safe to re-run: every step
# checks before it creates. See docs/DEPLOYMENT.md for what each step does and why.
# UNTESTED: adapted from Tracebase, never run for Conduit.
#
#   gcloud auth login && gcloud auth application-default login
#   bash deploy/gcp/setup.sh
set -euo pipefail
cd "$(dirname "$0")"
source ./config.sh

say() { printf '\n\033[1m==> %s\033[0m\n' "$*"; }
exists() { "$@" >/dev/null 2>&1; }

say "Project $PROJECT_ID, region $REGION"
gcloud config set project "$PROJECT_ID" >/dev/null
BILLING=$(gcloud billing projects describe "$PROJECT_ID" --format='value(billingAccountName)')
if [[ -z "$BILLING" ]]; then
  echo "This project has no billing account linked. Link one in the console first:"
  echo "  https://console.cloud.google.com/billing/linkedaccount?project=$PROJECT_ID"
  exit 1
fi

say "Enabling APIs (takes a minute the first time)"
gcloud services enable \
  run.googleapis.com sqladmin.googleapis.com artifactregistry.googleapis.com \
  cloudbuild.googleapis.com secretmanager.googleapis.com cloudscheduler.googleapis.com \
  billingbudgets.googleapis.com iam.googleapis.com

say "Artifact Registry repository: $AR_REPO"
exists gcloud artifacts repositories describe "$AR_REPO" --location "$REGION" ||
  gcloud artifacts repositories create "$AR_REPO" --repository-format docker \
    --location "$REGION" --description "Conduit images"

say "Cloud SQL instance: $SQL_INSTANCE ($SQL_TIER). Creating one takes ~10 minutes."
# Point-in-time recovery and deletion protection from the start (Tracebase TB-042):
# deleting an instance also deletes its automated backups.
exists gcloud sql instances describe "$SQL_INSTANCE" ||
  gcloud sql instances create "$SQL_INSTANCE" --database-version POSTGRES_17 \
    --edition ENTERPRISE --tier "$SQL_TIER" --region "$REGION" \
    --storage-size 10 --storage-auto-increase --backup-start-time 03:00 \
    --enable-point-in-time-recovery --retained-transaction-log-days 7 --deletion-protection
gcloud sql instances patch "$SQL_INSTANCE" --enable-point-in-time-recovery \
  --deletion-protection --quiet >/dev/null
exists gcloud sql databases describe "$DB_NAME" --instance "$SQL_INSTANCE" ||
  gcloud sql databases create "$DB_NAME" --instance "$SQL_INSTANCE"
# pgvector: Cloud SQL for Postgres 17 ships the `vector` extension. Migration 00001 runs
# CREATE EXTENSION IF NOT EXISTS vector, which needs a cloudsqlsuperuser member: users
# created with `gcloud sql users create` are.

CONN=$(gcloud sql instances describe "$SQL_INSTANCE" --format 'value(connectionName)')

put_secret() { # name value: creates the secret or adds a new version; never prints the value
  local name=$1 value=$2
  if exists gcloud secrets describe "$name"; then
    printf '%s' "$value" | gcloud secrets versions add "$name" --data-file=- >/dev/null
  else
    printf '%s' "$value" | gcloud secrets create "$name" --data-file=- --replication-policy automatic >/dev/null
  fi
  echo "  secret $name set"
}

say "Database users and connection-string secrets"
# Two kinds of login (migration 00100, docs/DEPLOYMENT.md "Database roles"):
# $DB_USER owns the schema and is used only by the migrate job and auth-migrate.sh.
# Each service gets its own runtime login, which owns nothing, so it cannot switch off
# the audit log's triggers. Those are created in SQL by the migrate job (-logins), not
# with `gcloud sql users create`: Cloud SQL makes every user it creates a member of
# cloudsqlsuperuser, which is what the split exists to avoid.
if exists gcloud secrets describe conduit-db-url-owner; then
  echo "  already set (delete the conduit-db-* secrets to rotate the passwords)"
else
  DB_PASSWORD=$(openssl rand -base64 30 | tr -d '/+=' | head -c 32)
  if exists gcloud sql users describe "$DB_USER" --instance "$SQL_INSTANCE"; then
    gcloud sql users set-password "$DB_USER" --instance "$SQL_INSTANCE" --password "$DB_PASSWORD"
  else
    gcloud sql users create "$DB_USER" --instance "$SQL_INSTANCE" --password "$DB_PASSWORD"
  fi
  # Cloud Run reaches Cloud SQL over a unix socket at /cloudsql/<connection name>.
  # pgx (gateway, migrate) and psycopg (ingest) read ?host=; node-postgres (web) needs a
  # hostname too.
  put_secret conduit-db-url-owner "postgresql://$DB_USER:$DB_PASSWORD@/$DB_NAME?host=/cloudsql/$CONN"
  for svc in gateway ingest web; do
    pw=$(openssl rand -base64 30 | tr -d '/+=' | head -c 32)
    # The migrate job sets this login's password from here on every run.
    put_secret "conduit-db-password-$svc" "$pw"
    if [[ $svc == web ]]; then
      put_secret conduit-db-url-web "postgres://conduit_web_login:$pw@localhost/$DB_NAME?host=/cloudsql/$CONN"
    else
      put_secret "conduit-db-url-$svc" "postgresql://conduit_${svc}_login:$pw@/$DB_NAME?host=/cloudsql/$CONN"
    fi
  done
  unset pw
  # auth-migrate.sh reads the password from here (through gcloud), so nothing is written
  # to disk (Tracebase TB-011/TB-014). .db-password is gitignored anyway, in case.
  put_secret conduit-db-password "$DB_PASSWORD"
  unset DB_PASSWORD
fi

say "Better Auth secret"
exists gcloud secrets describe conduit-better-auth-secret ||
  put_secret conduit-better-auth-secret "$(openssl rand -base64 32)"

say "Optional secrets (OAuth, email). Press Enter to skip any; re-run setup.sh to add later."
for pair in GOOGLE_CLIENT_ID:conduit-google-client-id GOOGLE_CLIENT_SECRET:conduit-google-client-secret \
            GITHUB_CLIENT_ID:conduit-github-client-id GITHUB_CLIENT_SECRET:conduit-github-client-secret \
            RESEND_API_KEY:conduit-resend-api-key \
            AWS_ACCESS_KEY_ID:conduit-s3-access-key-id AWS_SECRET_ACCESS_KEY:conduit-s3-secret-access-key; do
  # The last two are the uploads bucket's key pair (GCS: an HMAC key), for STORAGE=s3.
  var=${pair%%:*}; name=${pair##*:}
  if exists gcloud secrets describe "$name"; then echo "  $name already set"; continue; fi
  read -r -s -p "  $var (Enter to skip): " value; echo
  [[ -n "$value" ]] && put_secret "$name" "$value"
done

say "Service accounts (each service gets only what it uses)"
for sa in "$GATEWAY_SA" "$WEB_SA" "$INGEST_SA" "$MIGRATE_SA"; do
  exists gcloud iam service-accounts describe "$sa@$PROJECT_ID.iam.gserviceaccount.com" ||
    gcloud iam service-accounts create "$sa" --display-name "$sa (Cloud Run)"
done
GATEWAY_SA_EMAIL="$GATEWAY_SA@$PROJECT_ID.iam.gserviceaccount.com"
WEB_SA_EMAIL="$WEB_SA@$PROJECT_ID.iam.gserviceaccount.com"
INGEST_SA_EMAIL="$INGEST_SA@$PROJECT_ID.iam.gserviceaccount.com"
MIGRATE_SA_EMAIL="$MIGRATE_SA@$PROJECT_ID.iam.gserviceaccount.com"
grant_project() { gcloud projects add-iam-policy-binding "$PROJECT_ID" --member "serviceAccount:$1" --role "$2" --condition None >/dev/null; echo "  $2 -> $1"; }
for sa in "$GATEWAY_SA_EMAIL" "$WEB_SA_EMAIL" "$INGEST_SA_EMAIL" "$MIGRATE_SA_EMAIL"; do
  grant_project "$sa" roles/cloudsql.client
done
grant_secret() { exists gcloud secrets describe "$2" && gcloud secrets add-iam-policy-binding "$2" --member "serviceAccount:$1" --role roles/secretmanager.secretAccessor >/dev/null && echo "  read $2 -> $1" || true; }
grant_secret "$GATEWAY_SA_EMAIL" conduit-db-url-gateway
grant_secret "$INGEST_SA_EMAIL" conduit-db-url-ingest
# The owner's URL and the runtime passwords: the migrate job only.
for s in conduit-db-url-owner conduit-db-password-gateway conduit-db-password-ingest conduit-db-password-web; do
  grant_secret "$MIGRATE_SA_EMAIL" "$s"
done
# The bucket's key pair: the gateway writes uploads, the worker reads them.
for s in conduit-s3-access-key-id conduit-s3-secret-access-key; do
  grant_secret "$GATEWAY_SA_EMAIL" "$s"
  grant_secret "$INGEST_SA_EMAIL" "$s"
done
for s in conduit-db-url-web conduit-better-auth-secret conduit-google-client-id conduit-google-client-secret \
         conduit-github-client-id conduit-github-client-secret conduit-resend-api-key; do
  grant_secret "$WEB_SA_EMAIL" "$s"
done
# The services' logins are created by the first deploy (the migrate job runs -logins).

say "Budget alert: \$$BUDGET_USD/month"
if gcloud billing budgets list --billing-account "${BILLING#billingAccounts/}" --format 'value(displayName)' | grep -qx "conduit-$PROJECT_ID"; then
  echo "  already exists"
else
  gcloud billing budgets create --billing-account "${BILLING#billingAccounts/}" \
    --display-name "conduit-$PROJECT_ID" --budget-amount "${BUDGET_USD}USD" \
    --filter-projects "projects/$PROJECT_ID" \
    --threshold-rule percent=0.5 --threshold-rule percent=0.9 --threshold-rule percent=1.0
fi

say "Done. Next: bash deploy/gcp/auth-migrate.sh, then bash deploy/gcp/deploy.sh"
