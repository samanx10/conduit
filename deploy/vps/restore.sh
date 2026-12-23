#!/usr/bin/env bash
# Restores a backup.sh backup (docs/VPS.md, "Restore").
#
#   ./restore.sh --db conduit-db-<time>.dump.gz --target conduit_restore_check
#       into a scratch database next to the live one; nothing else changes.
#       Prints the row counts of a few tables. Drop it after: --drop-target NAME.
#
#   ./restore.sh --db conduit-db-<time>.dump.gz [--roles conduit-roles-<time>.sql.gz]
#                [--uploads conduit-uploads-<time>.tar.gz] --live [--yes]
#       replaces the live database (and the uploads volume): stops web, gateway and
#       ingest, recreates the `conduit` database from the dump, runs migrate -logins
#       (newer migrations, and the logins' passwords from this .env), starts again.
#       On a new server pass --roles too, before the first deploy's services start.
#
# The secrets in .env (CONDUIT_SECRETS_KEY, CONDUIT_SECRET_PEPPER) must be the ones
# the backup was made with, or sealed keys and peppered agent secrets won't open.
set -euo pipefail
# shellcheck source=lib.sh
. "$(dirname "$0")/lib.sh"

DUMP="" ROLES="" UPLOADS="" TARGET="" LIVE=0 YES=0 DROP=""
while [ $# -gt 0 ]; do
  case $1 in
    --db) DUMP=${2:?}; shift 2 ;;
    --roles) ROLES=${2:?}; shift 2 ;;
    --uploads) UPLOADS=${2:?}; shift 2 ;;
    --target) TARGET=${2:?}; shift 2 ;;
    --drop-target) DROP=${2:?}; shift 2 ;;
    --live) LIVE=1; shift ;;
    --yes) YES=1; shift ;;
    -h|--help) sed -n '2,17p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) die "unknown option $1" ;;
  esac
done

name_ok() { [[ $1 =~ ^[a-z_][a-z0-9_]{0,62}$ ]] && [ "$1" != conduit ] && [ "$1" != postgres ]; }
psql_owner() { dc exec -T postgres psql -U conduit -d "${1:-postgres}" -v ON_ERROR_STOP=1 -qAt "${@:2}" < /dev/null; }

if [ -n "$DROP" ]; then
  name_ok "$DROP" || die "refusing to drop '$DROP'"
  psql_owner postgres -c "DROP DATABASE IF EXISTS \"$DROP\" WITH (FORCE)"
  echo "dropped $DROP"
  exit 0
fi

[ -n "$DUMP" ] && [ -f "$DUMP" ] || die "--db <dump.gz> is required (a file from backup.sh)"
[ -z "$ROLES" ] || [ -f "$ROLES" ] || die "$ROLES not found"
[ -z "$UPLOADS" ] || [ -f "$UPLOADS" ] || die "$UPLOADS not found"
[ "$LIVE" = 1 ] || [ -n "$TARGET" ] || die "say where: --target <scratch db> or --live"
[ "$LIVE" = 0 ] || [ -z "$TARGET" ] || die "--live and --target are exclusive"

guard_project
dc up -d --wait postgres

restore_roles() {
  [ -n "$ROLES" ] || return 0
  log "roles from $ROLES"
  # Roles that already exist (the owner, at least) only report "already exists".
  gunzip -c "$ROLES" | dc exec -T postgres psql -U conduit -d postgres -q -v ON_ERROR_STOP=0 >/dev/null 2>&1 || true
}

restore_into() {
  local db=$1
  log "dump $DUMP into $db"
  psql_owner postgres -c "CREATE DATABASE \"$db\" OWNER conduit"
  # --exit-on-error: a partial restore must not look like a good one. The dump's
  # grants name the group roles (conduit_gateway, ...): on a new server, --roles.
  gunzip -c "$DUMP" | dc exec -T postgres pg_restore -U conduit -d "$db" --exit-on-error
}

counts() {
  psql_owner "$1" -F ' ' -c "
    SELECT 'tenants', count(*) FROM tenants
    UNION ALL SELECT 'documents', count(*) FROM documents
    UNION ALL SELECT 'chunks', count(*) FROM chunks
    UNION ALL SELECT 'agents', count(*) FROM agents
    UNION ALL SELECT 'audit_events', count(*) FROM audit_events
    UNION ALL SELECT 'users', count(*) FROM \"user\""
}

if [ -n "$TARGET" ]; then
  name_ok "$TARGET" || die "--target must be a new lowercase database name other than conduit"
  exists=$(psql_owner postgres -c "SELECT 1 FROM pg_database WHERE datname = '$TARGET'")
  [ -z "$exists" ] || die "database $TARGET exists; drop it first: ./restore.sh --drop-target $TARGET"
  restore_roles
  restore_into "$TARGET"
  log "restored into $TARGET"
  counts "$TARGET"
  echo "drop it when done: ./restore.sh --drop-target $TARGET"
  exit 0
fi

if [ "$YES" != 1 ]; then
  [ -t 0 ] || die "--live replaces the database: pass --yes to confirm"
  read -r -p "Replace the live Conduit database with $(basename "$DUMP")? Type 'restore': " answer
  [ "$answer" = restore ] || die "not confirmed"
fi

log "stopping web, gateway and ingest"
dc stop web gateway ingest 2>/dev/null || true
restore_roles
psql_owner postgres -c "DROP DATABASE IF EXISTS conduit_previous WITH (FORCE)"
# Keep the database being replaced until the restore has worked.
psql_owner postgres -c "ALTER DATABASE conduit RENAME TO conduit_previous" 2>/dev/null \
  || die "could not set the live database aside (is something still connected?)"
if ! restore_into conduit; then
  psql_owner postgres -c "DROP DATABASE IF EXISTS conduit WITH (FORCE)" || true
  psql_owner postgres -c "ALTER DATABASE conduit_previous RENAME TO conduit"
  die "restore failed; the previous database is back in place (services are stopped: ./deploy.sh)"
fi

if [ -n "$UPLOADS" ]; then
  log "uploads from $UPLOADS"
  job uploads-init >/dev/null
  volume=$(project_volume uploads)
  image=$(dc config --images postgres | head -n 1)
  docker run --rm -i --network none -v "$volume":/data --entrypoint sh "$image" \
    -c 'find /data -mindepth 1 -delete && tar -xzf - -C /data && chown -R 65532:65532 /data' < "$UPLOADS"
fi

log "migrations and logins"
job migrate
dc up -d --no-deps --wait embedder web
dc up -d --no-deps --wait gateway ingest
counts conduit
echo "restored. The replaced database is kept as conduit_previous; drop it once you're satisfied:"
echo "  docker compose -p $PROJECT -f $VPS_DIR/compose.yml exec postgres dropdb -U conduit conduit_previous"
