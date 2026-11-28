#!/usr/bin/env bash
set -euo pipefail
project_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
sandbox_binary="$project_dir/build/wordpress-sandbox"
if [ ! -x "$sandbox_binary" ]; then
  echo 'Run bash ./setup.sh once before starting the application.' >&2
  exit 1
fi
if id -nG | tr ' ' '\n' | grep -qx docker; then
  exec "$sandbox_binary"
fi
# Apply the group membership granted during setup without requiring a logout.
printf -v sandbox_command '%q' "$sandbox_binary"
exec sg docker -c "$sandbox_command"
