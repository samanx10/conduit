#!/bin/sh
# Installs the conduit CLI from a GitHub release, after checking the archive
# against the release's SHA256SUMS.
#
#   sh install.sh
#
# CONDUIT_VERSION picks a tag (default: the latest release), CONDUIT_BIN_DIR the
# directory (default: ~/.local/bin). Windows: unzip the release archive.
set -eu

main() {
  repo="samanx10/conduit"
  version="${CONDUIT_VERSION:-latest}"
  bin_dir="${CONDUIT_BIN_DIR:-$HOME/.local/bin}"

  case "$(uname -s)" in
    Linux) os=linux ;;
    Darwin) os=darwin ;;
    *) fail "no prebuilt binary for $(uname -s)" ;;
  esac
  case "$(uname -m)" in
    x86_64 | amd64) arch=amd64 ;;
    arm64 | aarch64) arch=arm64 ;;
    *) fail "no prebuilt binary for $(uname -m)" ;;
  esac

  if [ "$version" = latest ]; then
    base="https://github.com/$repo/releases/latest/download"
  else
    base="https://github.com/$repo/releases/download/$version"
  fi
  base="${CONDUIT_DOWNLOAD_URL:-$base}"
  archive="conduit_${os}_${arch}.tar.gz"

  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  curl -fsSL -o "$tmp/$archive" "$base/$archive" || fail "could not download $base/$archive"
  curl -fsSL -o "$tmp/SHA256SUMS" "$base/SHA256SUMS" || fail "could not download the checksums"

  want=$(awk -v f="$archive" '$2 == f { print $1 }' "$tmp/SHA256SUMS")
  [ -n "$want" ] || fail "SHA256SUMS has no entry for $archive"
  if command -v sha256sum >/dev/null 2>&1; then
    got=$(sha256sum "$tmp/$archive" | awk '{ print $1 }')
  else
    got=$(shasum -a 256 "$tmp/$archive" | awk '{ print $1 }')
  fi
  [ "$got" = "$want" ] || fail "checksum mismatch for $archive, nothing was installed"

  tar -xzf "$tmp/$archive" -C "$tmp" conduit
  mkdir -p "$bin_dir"
  install -m 755 "$tmp/conduit" "$bin_dir/conduit"
  echo "Installed $bin_dir/conduit"
  case ":$PATH:" in
    *":$bin_dir:"*) ;;
    *) echo "Add $bin_dir to your PATH, then run: conduit init --url <gateway>" ;;
  esac
}

fail() {
  echo "install.sh: $*" >&2
  exit 1
}

# Wrapped in a function so a half-downloaded script runs nothing.
main "$@"
