#!/usr/bin/env bash
# Runs the shell blocks in the docs that are marked as checkable, so a command
# a doc tells people to run can't silently stop working.
#
# A fenced block (```bash, ```sh or ```shell) whose first line is exactly
#
#   # ci-check
#
# is run from the repo root with bash -euo pipefail, in CI and here:
#
#   scripts/docs-lint.sh            every Markdown file in the repo
#   scripts/docs-lint.sh docs/X.md  just these
#
# Mark only blocks that are safe and quick with nothing running: no servers, no
# network, no secrets, nothing that writes outside a temp directory. Every other
# block is left alone (placeholders such as <tenant> aren't valid shell).
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT"

if [ $# -gt 0 ]; then
  files=("$@")
else
  files=()
  while IFS= read -r f; do files+=("$f"); done < <(
    git ls-files '*.md' 2>/dev/null || find . -name '*.md' -not -path '*/node_modules/*'
  )
fi

blocks=0
failed=0
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

for file in "${files[@]}"; do
  [ -f "$file" ] || continue
  # Split the file's marked blocks into numbered scripts with the line they start on.
  awk -v out="$tmp/block" -v file="$file" '
    /^[[:space:]]*```(bash|sh|shell)[[:space:]]*$/ && !inblock { inblock = 1; first = 1; start = NR; next }
    /^[[:space:]]*```[[:space:]]*$/ && inblock { if (keep) close(name); inblock = 0; keep = 0; next }
    inblock && first { first = 0; if ($0 ~ /^[[:space:]]*# ci-check[[:space:]]*$/) { keep = 1; n++; name = out "-" n; print file ":" start + 1 > (name ".where") ; close(name ".where") }; next }
    inblock && keep { print > name }
  ' "$file"
  for script in "$tmp"/block-*; do
    [ -e "$script" ] || continue
    case "$script" in *.where) continue ;; esac
    where=$(cat "$script.where")
    blocks=$((blocks + 1))
    if bash -n "$script" 2>"$tmp/err" && (bash -euo pipefail "$script") >"$tmp/out" 2>&1; then
      echo "ok    $where"
    else
      failed=$((failed + 1))
      echo "FAIL  $where" >&2
      cat "$tmp/err" "$tmp/out" | sed 's/^/      /' >&2
    fi
    rm -f "$script" "$script.where"
  done
done

echo "$blocks checked block(s), $failed failed"
[ "$failed" -eq 0 ]
