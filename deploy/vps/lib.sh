# Shared by deploy.sh, backup.sh and restore.sh. Sourced, not run.
# shellcheck shell=bash

VPS_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
ENV_FILE=${ENV_FILE:-$VPS_DIR/.env}

die() { echo "$(basename "$0"): $*" >&2; exit 1; }
log() { printf '\033[1m==> %s\033[0m\n' "$*"; }

[ -f "$ENV_FILE" ] || die "$ENV_FILE not found: run ./init-env.sh first"

# env_get KEY [default]: a value from .env, read the way compose reads it (no shell
# evaluation, so values with spaces or <> are safe), or the default when unset or empty.
# A variable already in the environment wins, as it does for compose.
env_get() {
  local key=$1 default=${2:-} line value
  if [ -n "${!key:-}" ]; then
    printf '%s' "${!key}"
    return
  fi
  line=$(grep -E "^[[:space:]]*${key}=" "$ENV_FILE" | tail -n 1 || true)
  value=${line#*=}
  value=${value%$'\r'}
  # Strip one pair of surrounding quotes.
  if [[ $value =~ ^\"(.*)\"$ ]] || [[ $value =~ ^\'(.*)\'$ ]]; then
    value=${BASH_REMATCH[1]}
  fi
  printf '%s' "${value:-$default}"
}

# The compose project. `conduit` on a server; set COMPOSE_PROJECT_NAME to run a second
# copy (a test next to the development stack, whose project is also `conduit`).
PROJECT=${COMPOSE_PROJECT_NAME:-conduit}

# dc ...: docker compose for this stack.
dc() {
  docker compose -p "$PROJECT" --project-directory "$VPS_DIR" -f "$VPS_DIR/compose.yml" --env-file "$ENV_FILE" "$@"
}

# job NAME: run a one-shot service and remove it. No stdin and no tty: a job must
# not swallow the input of the script (or heredoc) that runs this.
job() {
  dc run --rm -T --no-deps "$@" < /dev/null
}

# project_volume NAME: the docker volume behind one of compose.yml's volumes.
project_volume() {
  docker volume ls -q --filter "label=com.docker.compose.project=$PROJECT" \
    --filter "label=com.docker.compose.volume=$1" | head -n 1
}

# guard_project: refuse to touch a compose project that another compose file made.
# Two files under one project name share container and volume names: this stack's
# postgres would open the other one's data directory while it is running.
guard_project() {
  local files
  files=$(docker ps -a --filter "label=com.docker.compose.project=$PROJECT" \
    --format '{{.Label "com.docker.compose.project.config_files"}}' | sort -u)
  [ -z "$files" ] && return 0
  while IFS= read -r f; do
    case ",$f," in
      *",$VPS_DIR/compose.yml,"*) ;;
      *) die "compose project '$PROJECT' has containers from $f. Use another name: COMPOSE_PROJECT_NAME=conduit-vps $0" ;;
    esac
  done <<< "$files"
}
