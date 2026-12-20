# Settings for deploy/gcp/*.sh. Edit these, then run setup.sh once and deploy.sh per release.
# Nothing secret belongs in this file: secrets go to Secret Manager (setup.sh asks for them).
#
# UNTESTED: production hosting is deferred (docs/DEPLOYMENT.md). These scripts are adapted
# from Tracebase's working ones but have never been run against a Conduit project.

# Your Google Cloud project id (not the name). One project per product.
PROJECT_ID="${PROJECT_ID:-conduit-prod}"
# Where everything runs. Cloud Run, Cloud SQL and the image registry should sit together.
REGION="${REGION:-us-central1}"

# Resource names. Change only if they clash with something in your project.
AR_REPO="conduit"                   # Artifact Registry repository for the images
SQL_INSTANCE="conduit-db"           # Cloud SQL instance (Postgres 17 + pgvector)
SQL_TIER="db-f1-micro"              # smallest shared-core tier (~$9-10/month, always on)
DB_NAME="conduit"
DB_USER="conduit"
GATEWAY_SERVICE="conduit-gateway"   # Go: admin API, /mcp, the eight-stage pipeline
WEB_SERVICE="conduit-web"           # Next.js, port 3001
INGEST_JOB="conduit-ingest"         # Python worker as a Cloud Run job: drain the queue, exit
MIGRATE_JOB="conduit-migrate"       # the gateway image's migrate binary
INGEST_SCHEDULE="conduit-ingest-every-5m"
GATEWAY_SA="conduit-gateway"        # service account names (…@PROJECT.iam.gserviceaccount.com)
WEB_SA="conduit-web"
INGEST_SA="conduit-ingest"

# Monthly budget alert, in USD. Alerts by email at 50/90/100%. It does NOT stop spending.
BUDGET_USD="${BUDGET_USD:-15}"

# The public domain, once mapped to the web service. Placeholder until then.
DOMAIN="${DOMAIN:-conduit.samanp.xyz}"
# Set to https://$DOMAIN after mapping it. Empty = the Cloud Run URL, which deploy.sh
# works out from the project number.
WEB_URL_OVERRIDE="${WEB_URL_OVERRIDE:-}"

# Sender for account email (Resend). Must be on a domain you verified in Resend.
EMAIL_FROM="${EMAIL_FROM:-}"
