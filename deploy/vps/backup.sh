#!/usr/bin/env bash
# Backs up Conduit (docs/VPS.md, "Backups"). conduit-backup.timer runs it daily.
#
#   ./backup.sh
#
# Writes to $BACKUP_DIR (default /srv/backups/conduit, mode 700):
#   conduit-db-<UTC time>.dump.gz       pg_dump custom format, gzipped
#   conduit-roles-<UTC time>.sql.gz     the cluster's roles (the runtime logins and
#                                       their group roles), which a dump leaves out
#   conduit-uploads-<UTC time>.tar.gz   the uploads volume (STORAGE=local only)
# keeps the newest $BACKUP_KEEP (default 14) of each, and copies the new files off
# the box when BACKUP_RCLONE_REMOTE (rclone) or BACKUP_S3_URI (aws CLI) is set.
# The secrets in .env are not in the backup: keep a copy of .env elsewhere.
set -euo pipefail
# shellcheck source=lib.sh
. "$(dirname "$0")/lib.sh"

DIR=$(env_get BACKUP_DIR /srv/backups/conduit)
KEEP=$(env_get BACKUP_KEEP 14)
RCLONE_REMOTE=$(env_get BACKUP_RCLONE_REMOTE)
S3_URI=$(env_get BACKUP_S3_URI)
STORAGE=$(env_get STORAGE local)
[[ $KEEP =~ ^[1-9][0-9]*$ ]] || die "BACKUP_KEEP must be a positive number"

mkdir -p "$DIR"
chmod 700 "$DIR"
umask 077
ts=$(date -u +%Y%m%dT%H%M%SZ)
db="$DIR/conduit-db-$ts.dump.gz"
roles="$DIR/conduit-roles-$ts.sql.gz"
uploads="$DIR/conduit-uploads-$ts.tar.gz"
new=()

[ -n "$(dc ps -q postgres 2>/dev/null)" ] || die "postgres is not running"

log "database dump"
# -Z0: gzip below compresses; pg_dump's own compression would be compressed twice.
dc exec -T postgres pg_dump -U conduit -d conduit -Fc -Z0 < /dev/null | gzip -6 > "$db.part"
# A dump pg_restore can list is a dump that is whole.
gunzip -c "$db.part" | dc exec -T postgres pg_restore --list > /dev/null \
  || die "the new dump does not read back; kept as $db.part"
mv "$db.part" "$db"
new+=("$db")

log "roles"
dc exec -T postgres pg_dumpall -U conduit --roles-only < /dev/null | gzip -6 > "$roles.part"
mv "$roles.part" "$roles"
new+=("$roles")

if [ "$STORAGE" = local ]; then
  log "uploads volume"
  volume=$(project_volume uploads)
  if [ -n "$volume" ]; then
    image=$(dc config --images postgres 2>/dev/null | head -n 1)
    docker run --rm --network none -v "$volume":/data:ro --entrypoint tar "${image:-alpine}" \
      -czf - -C /data . < /dev/null > "$uploads.part"
    mv "$uploads.part" "$uploads"
    new+=("$uploads")
  else
    echo "no uploads volume yet; skipped"
  fi
fi

# Rotation: the newest $KEEP of each kind.
for kind in db roles uploads; do
  # shellcheck disable=SC2012  # names are ours, no odd characters
  ls -1t "$DIR"/conduit-"$kind"-*.gz 2>/dev/null | tail -n +"$((KEEP + 1))" | while read -r old; do
    rm -f -- "$old"
  done
done

if [ -n "$RCLONE_REMOTE" ]; then
  command -v rclone >/dev/null || die "BACKUP_RCLONE_REMOTE is set but rclone is not installed"
  log "off-site copy: $RCLONE_REMOTE"
  for f in "${new[@]}"; do rclone copy --no-traverse "$f" "$RCLONE_REMOTE"; done
elif [ -n "$S3_URI" ]; then
  command -v aws >/dev/null || die "BACKUP_S3_URI is set but the aws CLI is not installed"
  log "off-site copy: $S3_URI"
  for f in "${new[@]}"; do aws s3 cp --only-show-errors "$f" "${S3_URI%/}/$(basename "$f")"; done
fi

log "done"
for f in "${new[@]}"; do ls -lh "$f"; done
