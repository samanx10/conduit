#!/usr/bin/env bash
# The shared Caddy stack that fronts every product on this VPS (docs/VPS.md).
#
#   edge.sh install [--email you@example.com]   copy the edge files to $EDGE_DIR if missing,
#                                                create the `edge` network, start Caddy
#   edge.sh site <name> <rendered-file>          install sites/<name>.caddy and reload Caddy
#   edge.sh reload                               reload Caddy's config
#   edge.sh status                               the stack and its sites
#
# EDGE_DIR defaults to /srv/edge. Conduit and Tracebase ship the same edge files;
# whichever product installs first creates the stack and the other reuses it.
set -euo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
EDGE_DIR=${EDGE_DIR:-/srv/edge}

die() { echo "edge.sh: $*" >&2; exit 1; }

# Always project `edge`, whatever COMPOSE_PROJECT_NAME the caller has set.
compose() { docker compose -p edge --project-directory "$EDGE_DIR" -f "$EDGE_DIR/compose.yml" "$@"; }

reload() {
  compose exec -T caddy caddy reload --config /etc/caddy/Caddyfile --adapter caddyfile < /dev/null
}

install_edge() {
  local email=${ACME_EMAIL:-}
  while [ $# -gt 0 ]; do
    case $1 in
      --email) email=${2:?--email needs an address}; shift 2 ;;
      *) die "unknown option $1" ;;
    esac
  done

  mkdir -p "$EDGE_DIR/sites"
  for f in compose.yml Caddyfile; do
    if [ ! -f "$EDGE_DIR/$f" ]; then
      cp "$HERE/edge/$f" "$EDGE_DIR/$f"
      echo "copied $f to $EDGE_DIR"
    elif ! cmp -s "$HERE/edge/$f" "$EDGE_DIR/$f"; then
      echo "note: $EDGE_DIR/$f differs from $HERE/edge/$f; leaving it as is"
    fi
  done

  if [ ! -f "$EDGE_DIR/.env" ]; then
    if [ -z "$email" ] && [ -t 0 ]; then
      read -r -p "Email for Let's Encrypt (expiry notices): " email
    fi
    [ -n "$email" ] || die "no ACME email: pass --email or set ACME_EMAIL"
    (umask 077 && printf 'ACME_EMAIL=%s\n' "$email" > "$EDGE_DIR/.env")
    echo "wrote $EDGE_DIR/.env"
  fi

  if ! docker network inspect edge >/dev/null 2>&1; then
    docker network create edge >/dev/null
    echo "created docker network edge"
  fi

  compose up -d
  echo "edge is up: $(compose ps --format '{{.Name}} {{.Status}}' caddy)"
}

install_site() {
  local name=${1:-} file=${2:-}
  [ -n "$name" ] && [ -n "$file" ] || die "usage: edge.sh site <name> <rendered-file>"
  [[ $name =~ ^[a-z0-9][a-z0-9-]*$ ]] || die "site name must be lowercase letters, digits and dashes"
  [ -f "$file" ] || die "$file not found"
  [ -f "$EDGE_DIR/compose.yml" ] || die "no edge stack in $EDGE_DIR: run edge.sh install first"

  local target="$EDGE_DIR/sites/$name.caddy" backup=""
  if [ -f "$target" ]; then
    backup=$(mktemp)
    cp "$target" "$backup"
  fi
  cp "$file" "$target"
  chmod 644 "$target"
  if reload; then
    echo "installed $target and reloaded Caddy"
    [ -z "$backup" ] || rm -f "$backup"
  else
    # Keep the running config valid for the other sites.
    if [ -n "$backup" ]; then
      mv "$backup" "$target"
      die "Caddy refused $file; the previous $name.caddy is back in place"
    fi
    rm -f "$target"
    die "Caddy refused $file; nothing was installed"
  fi
}

case ${1:-} in
  install) shift; install_edge "$@" ;;
  site) shift; install_site "$@" ;;
  reload) reload ;;
  status) compose ps; ls -1 "$EDGE_DIR/sites" ;;
  *) sed -n '2,10p' "$0" | sed 's/^# \{0,1\}//'; exit 2 ;;
esac
