#!/usr/bin/env bash
set -euo pipefail
repo="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
cd "$repo"
if [[ -x .tools/go/bin/go ]]; then
  go_bin="$repo/.tools/go/bin/go"
else
  go_bin="$(command -v go || true)"
fi
[[ -n "$go_bin" ]] || { echo 'Go 1.23 or newer is required.' >&2; exit 1; }
mkdir -p "$HOME/.local/bin"
binary="$(mktemp "$HOME/.local/bin/.wp-sandbox-XXXXXX")"
trap 'rm -f -- "$binary"' EXIT
GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off "$go_bin" build -o "$binary" ./cmd/wp-sandbox
chmod 0755 "$binary"
mv -f -- "$binary" "$HOME/.local/bin/wp-sandbox"
printf 'Installed: %s\n' "$HOME/.local/bin/wp-sandbox"
