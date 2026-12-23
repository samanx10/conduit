#!/usr/bin/env bash
# Build, migrate, deploy. Run from the repo root on a clean commit:
#   bash deploy/gcp/deploy.sh
# Order matters: the database migrates before the new gateway starts, and the gateway is
# deployed before the web app that calls it.
# UNTESTED: adapted from Tracebase, never run for Conduit (docs/DEPLOYMENT.md).
set -euo pipefail
cd "$(dirname "$0")"
source ./config.sh

say() { printf '\n\033[1m==> %s\033[0m\n' "$*"; }
gcloud config set project "$PROJECT_ID" >/dev/null

if [[ -n "$(git status --porcelain)" ]]; then
  echo "Uncommitted changes. Commit first, so the image tag matches what's running."; exit 1
fi
TAG=$(git rev-parse --short HEAD)
REG="$REGION-docker.pkg.dev/$PROJECT_ID/$AR_REPO"
CONN=$(gcloud sql instances describe "$SQL_INSTANCE" --format 'value(connectionName)')
NUM=$(gcloud projects describe "$PROJECT_ID" --format 'value(projectNumber)')
# Cloud Run's deterministic URLs: known before the first deploy, so each service can be
# told the other's address up front.
GATEWAY_URL="https://$GATEWAY_SERVICE-$NUM.$REGION.run.app"
WEB_URL="${WEB_URL_OVERRIDE:-https://$WEB_SERVICE-$NUM.$REGION.run.app}"

# Uploads: STORAGE=s3 adds the bucket settings (config.sh) and its key pair (secrets) to
# the gateway, and the read side to the ingest job. UNTESTED like the rest of this file.
GATEWAY_ENV="AUTH_JWKS_URL=$WEB_URL/api/auth/jwks,AUTH_ISSUER=$WEB_URL,CORS_ORIGINS=$WEB_URL"
GATEWAY_SECRETS="DATABASE_URL=conduit-db-url-gateway:latest"
INGEST_ENV=""
INGEST_SECRETS="DATABASE_URL=conduit-db-url-ingest:latest"
if [[ "$STORAGE" == "s3" ]]; then
  [[ -n "$S3_BUCKET" ]] || { echo "STORAGE=s3 needs S3_BUCKET (config.sh)."; exit 1; }
  for s in conduit-s3-access-key-id conduit-s3-secret-access-key; do
    gcloud secrets describe "$s" >/dev/null 2>&1 || { echo "STORAGE=s3 needs secret $s (run setup.sh)."; exit 1; }
  done
  s3_env="S3_ENDPOINT=$S3_ENDPOINT,S3_REGION=$S3_REGION,S3_PATH_STYLE=$S3_PATH_STYLE"
  s3_secrets="AWS_ACCESS_KEY_ID=conduit-s3-access-key-id:latest,AWS_SECRET_ACCESS_KEY=conduit-s3-secret-access-key:latest"
  GATEWAY_ENV+=",STORAGE=s3,S3_BUCKET=$S3_BUCKET,$s3_env"
  [[ -n "$S3_PREFIX" ]] && GATEWAY_ENV+=",S3_PREFIX=$S3_PREFIX"
  GATEWAY_SECRETS+=",$s3_secrets"
  INGEST_ENV="$s3_env"
  INGEST_SECRETS+=",$s3_secrets"
elif [[ "$STORAGE" != "local" ]]; then
  echo "STORAGE must be local or s3, got '$STORAGE'."; exit 1
else
  echo "Warning: STORAGE=local. Uploads stay on one gateway instance and the ingest job can't read them."
fi

say "Building images $TAG with Cloud Build (no local Docker needed)"
# The gateway image builds from the repo root (it bundles db/migrations), so it needs a
# build config to point at gateway/Dockerfile. The upload honours .gitignore.
CB=$(mktemp)
trap 'rm -f "$CB"' EXIT
cat > "$CB" <<YAML
steps:
  - name: gcr.io/cloud-builders/docker
    args: ["build", "-f", "gateway/Dockerfile", "-t", "$REG/gateway:$TAG", "."]
images: ["$REG/gateway:$TAG"]
YAML
gcloud builds submit ../.. --config "$CB"
gcloud builds submit ../../ingest --tag "$REG/ingest:$TAG"
gcloud builds submit ../../web --tag "$REG/web:$TAG"

say "Migrating the database (Cloud Run job, the gateway image's migrate binary)"
# As the owner; then -logins creates or re-passwords the three runtime logins and
# re-grants Better Auth's tables (run auth-migrate.sh before the first deploy).
MIGRATE_SECRETS="MIGRATE_DATABASE_URL=conduit-db-url-owner:latest"
MIGRATE_SECRETS+=",GATEWAY_DB_PASSWORD=conduit-db-password-gateway:latest"
MIGRATE_SECRETS+=",INGEST_DB_PASSWORD=conduit-db-password-ingest:latest"
MIGRATE_SECRETS+=",WEB_DB_PASSWORD=conduit-db-password-web:latest"
gcloud run jobs deploy "$MIGRATE_JOB" --image "$REG/gateway:$TAG" --region "$REGION" \
  --service-account "$MIGRATE_SA@$PROJECT_ID.iam.gserviceaccount.com" \
  --set-cloudsql-instances "$CONN" \
  --set-secrets "$MIGRATE_SECRETS" \
  --command /usr/local/bin/migrate --args=-dir,/migrations,-logins,up \
  --max-retries 0 --task-timeout 300
gcloud run jobs execute "$MIGRATE_JOB" --region "$REGION" --wait

say "Deploying the gateway"
gcloud run deploy "$GATEWAY_SERVICE" --image "$REG/gateway:$TAG" --region "$REGION" \
  --service-account "$GATEWAY_SA@$PROJECT_ID.iam.gserviceaccount.com" \
  --add-cloudsql-instances "$CONN" \
  --set-secrets "$GATEWAY_SECRETS" \
  --set-env-vars "$GATEWAY_ENV" \
  --port 8080 --allow-unauthenticated \
  --min-instances 0 --max-instances 2 --cpu 1 --memory 256Mi --concurrency 80

say "Deploying the ingest worker (Cloud Run job) and its schedule"
gcloud run jobs deploy "$INGEST_JOB" --image "$REG/ingest:$TAG" --region "$REGION" \
  --service-account "$INGEST_SA@$PROJECT_ID.iam.gserviceaccount.com" \
  --set-cloudsql-instances "$CONN" \
  --set-secrets "$INGEST_SECRETS" \
  ${INGEST_ENV:+--set-env-vars "$INGEST_ENV"} \
  --max-retries 1 --task-timeout 1800 --memory 1Gi
# A job only runs when executed. Until the upload endpoint executes it on enqueue, a
# scheduler drains the queue every 5 minutes; a crashed run leaves its job to the next
# one (leases). Execution needs run.invoker on the job for the ingest SA.
gcloud run jobs add-iam-policy-binding "$INGEST_JOB" --region "$REGION" \
  --member "serviceAccount:$INGEST_SA@$PROJECT_ID.iam.gserviceaccount.com" \
  --role roles/run.invoker >/dev/null
RUN_URI="https://run.googleapis.com/v2/projects/$PROJECT_ID/locations/$REGION/jobs/$INGEST_JOB:run"
if gcloud scheduler jobs describe "$INGEST_SCHEDULE" --location "$REGION" >/dev/null 2>&1; then
  echo "  schedule $INGEST_SCHEDULE exists"
else
  gcloud scheduler jobs create http "$INGEST_SCHEDULE" --location "$REGION" \
    --schedule "*/5 * * * *" --http-method POST --uri "$RUN_URI" \
    --oauth-service-account-email "$INGEST_SA@$PROJECT_ID.iam.gserviceaccount.com"
fi

say "Deploying the web app"
secret_flags="BETTER_AUTH_SECRET=conduit-better-auth-secret:latest,DATABASE_URL=conduit-db-url-web:latest"
for pair in GOOGLE_CLIENT_ID:conduit-google-client-id GOOGLE_CLIENT_SECRET:conduit-google-client-secret \
            GITHUB_CLIENT_ID:conduit-github-client-id GITHUB_CLIENT_SECRET:conduit-github-client-secret \
            RESEND_API_KEY:conduit-resend-api-key; do
  # Only wire secrets that exist; a provider without its secret just hides its button.
  gcloud secrets describe "${pair##*:}" >/dev/null 2>&1 && secret_flags+=",${pair%%:*}=${pair##*:}:latest"
done
env_flags="BETTER_AUTH_URL=$WEB_URL,API_URL=$GATEWAY_URL"
# Cloud Run appends the client address to X-Forwarded-For. A client that sends its own
# header makes the value a list, which Better Auth skips (a shared bucket) instead of trusting it.
env_flags+=",AUTH_IP_HEADERS=x-forwarded-for"
[[ -n "$EMAIL_FROM" ]] && env_flags+=",EMAIL_FROM=$EMAIL_FROM"
gcloud run deploy "$WEB_SERVICE" --image "$REG/web:$TAG" --region "$REGION" \
  --service-account "$WEB_SA@$PROJECT_ID.iam.gserviceaccount.com" \
  --add-cloudsql-instances "$CONN" \
  --set-secrets "$secret_flags" --set-env-vars "^@^${env_flags//,/@}" \
  --port 3001 --allow-unauthenticated --min-instances 0 --max-instances 3 --cpu 1 --memory 512Mi

say "Smoke test"
curl -fsS "$GATEWAY_URL/healthz" && echo
curl -fsS -o /dev/null -w "web $WEB_URL -> %{http_code}\n" "$WEB_URL/login"
echo "Live: $WEB_URL  (gateway: $GATEWAY_URL, image tag $TAG)"
