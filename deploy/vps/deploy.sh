#!/usr/bin/env bash
# Deploys or updates Conduit on this VPS (docs/VPS.md). Safe to re-run.
#
#   ./deploy.sh                    build the images from this checkout (default)
#   ./deploy.sh --pull             pull them from $IMAGE_REGISTRY instead
#   IMAGE_TAG=sha-<sha> ./deploy.sh --pull     a given release (or roll back to one)
#   ./deploy.sh --no-site          skip installing the Caddy site
#
# In order: images, Postgres and Redis, Better Auth's tables, db/migrations and the
# runtime logins, the services (waiting until healthy), the Caddy site, a check
# through https, then the URLs. A failed migration stops it with the running
# services untouched. Migrations are forward-only: see docs/VPS.md, "Rollback".
set -euo pipefail
# shellcheck source=lib.sh
. "$(dirname "$0")/lib.sh"

MODE=build SITE=1
while [ $# -gt 0 ]; do
  case $1 in
    --build) MODE=build; shift ;;
    --pull) MODE=pull; shift ;;
    --no-site) SITE=0; shift ;;
    -h|--help) sed -n '2,13p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) die "unknown option $1" ;;
  esac
done

WEB_HOST=$(env_get CONDUIT_WEB_HOST)
API_HOST=$(env_get CONDUIT_API_HOST)
TAG=$(env_get IMAGE_TAG latest)
[ -n "$WEB_HOST" ] && [ -n "$API_HOST" ] || die "set CONDUIT_WEB_HOST and CONDUIT_API_HOST in $ENV_FILE"
command -v docker >/dev/null || die "docker is not installed"
docker compose version >/dev/null 2>&1 || die "the docker compose plugin is not installed"
docker network inspect edge >/dev/null 2>&1 || die "no docker network 'edge': run ./edge.sh install first"
guard_project

if [ -z "$(env_get RESEND_API_KEY)" ] && [ "$(env_get EMAIL_LOG_ONLY)" != 1 ]; then
  echo "warning: RESEND_API_KEY is empty: sign-up and password reset mail will fail" >&2
fi

PROFILES=()
[ "$(env_get SEED_DEMO 0)" = 1 ] && PROFILES=(--profile seed)

log "images ($MODE, tag $TAG)"
if [ "$MODE" = pull ]; then
  dc ${PROFILES[@]+"${PROFILES[@]}"} pull --quiet
else
  dc build
fi

log "postgres and redis"
dc up -d --wait postgres redis

log "Better Auth tables"
job auth-migrate

log "migrations and runtime logins"
job migrate

if [ "${#PROFILES[@]}" -gt 0 ]; then
  log "demo workspace"
  job seed
fi

log "services"
# The jobs above already ran; --no-deps keeps compose from running them again, so
# uploads-init comes first by hand.
job uploads-init
dc up -d --no-deps --wait --wait-timeout 300 embedder web
dc up -d --no-deps --wait --wait-timeout 180 gateway ingest
dc ps

if [ "$SITE" = 1 ]; then
  log "caddy site"
  rendered=$(mktemp)
  trap 'rm -f "$rendered"' EXIT
  sed -e "s|\${CONDUIT_WEB_HOST}|$WEB_HOST|g" -e "s|\${CONDUIT_API_HOST}|$API_HOST|g" \
    "$VPS_DIR/conduit.caddy.tmpl" > "$rendered"
  "$VPS_DIR/edge.sh" site conduit "$rendered"
fi

# What was deployed when, for rollbacks (docs/VPS.md).
printf '%s %s %s %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$TAG" "$MODE" \
  "$(git -C "$VPS_DIR" rev-parse --short HEAD 2>/dev/null || echo -)" >> "$VPS_DIR/.deploy-history"

if [ "$SITE" = 1 ]; then
  log "checking https://$API_HOST/readyz"
  # The first request for a new host waits for its certificate; give it two minutes.
  # CURL_RESOLVE=host:port:ip pins the address (a local test with no DNS).
  resolve=()
  [ -n "${CURL_RESOLVE:-}" ] && for r in ${CURL_RESOLVE//,/ }; do resolve+=(--resolve "$r"); done
  ok=0
  for _ in $(seq 1 24); do
    if curl -fsS ${CURL_INSECURE:+-k} ${resolve[@]+"${resolve[@]}"} --max-time 5 "https://$API_HOST/readyz" >/dev/null 2>&1; then
      ok=1; break
    fi
    sleep 5
  done
  if [ "$ok" = 1 ]; then
    echo "gateway ready through Caddy"
  else
    echo "warning: https://$API_HOST/readyz did not answer yet. Check DNS and 'docker logs edge-caddy-1'." >&2
  fi
fi

cat <<EOF

Conduit is up.
  Web app:   https://$WEB_HOST
  Gateway:   https://$API_HOST   (MCP: https://$API_HOST/mcp, readiness: /readyz)
  Logs:      docker compose -p $PROJECT -f $VPS_DIR/compose.yml logs -f gateway web ingest
EOF
