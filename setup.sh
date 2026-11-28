#!/usr/bin/env bash
set -euo pipefail
project_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
cd "$project_dir"

if ! command -v apt-get >/dev/null; then
  echo 'This installer supports Debian, Ubuntu, and Linux Mint.' >&2
  exit 1
fi
if [ "$(id -u)" = 0 ]; then
  echo 'Run setup as your desktop user so the application and launcher belong to you.' >&2
  exit 1
fi
sudo -v
sudo apt-get update
sudo apt-get install -y ca-certificates curl git build-essential pkg-config libgtk-3-dev libwebkit2gtk-4.1-dev

mkdir -p .tools build
if [ ! -x .tools/go/bin/go ]; then
  case "$(uname -m)" in
    x86_64) sandbox_arch=amd64 ;;
    aarch64) sandbox_arch=arm64 ;;
    *) echo 'Unsupported processor architecture.' >&2; exit 1 ;;
  esac
  sandbox_archive="$(mktemp)"
  trap 'rm -f "$sandbox_archive"' EXIT
  curl --fail --location --retry 3 "https://go.dev/dl/go1.25.5.linux-${sandbox_arch}.tar.gz" --output "$sandbox_archive"
  tar -xzf "$sandbox_archive" -C .tools
  rm -f "$sandbox_archive"
  trap - EXIT
fi

if ! command -v docker >/dev/null; then
  # Docker's maintained installer configures the correct repository for the distro.
  sandbox_installer="$(mktemp)"
  trap 'rm -f "$sandbox_installer"' EXIT
  curl --fail --location https://get.docker.com --output "$sandbox_installer"
  # Linux Mint identifies itself separately; Docker uses its Ubuntu base.
  if [ -f /etc/linuxmint/info ]; then
    sudo apt-get install -y docker.io
  else
    sudo sh "$sandbox_installer"
  fi
  rm -f "$sandbox_installer"
  trap - EXIT
fi
mkdir -p "$HOME/.docker/cli-plugins"
if ! docker compose version >/dev/null 2>&1; then
  curl --fail --location --retry 3 "https://github.com/docker/compose/releases/download/v2.39.4/docker-compose-linux-$(uname -m)" --output "$HOME/.docker/cli-plugins/docker-compose"
  chmod +x "$HOME/.docker/cli-plugins/docker-compose"
fi
if ! docker buildx version >/dev/null 2>&1; then
  case "$(uname -m)" in x86_64) sandbox_arch=amd64 ;; aarch64) sandbox_arch=arm64 ;; *) exit 1 ;; esac
  curl --fail --location --retry 3 "https://github.com/docker/buildx/releases/download/v0.28.0/buildx-v0.28.0.linux-${sandbox_arch}" --output "$HOME/.docker/cli-plugins/docker-buildx"
  chmod +x "$HOME/.docker/cli-plugins/docker-buildx"
fi
sudo usermod -aG docker "$(id -un)"
sudo systemctl enable --now docker

.tools/go/bin/go build -tags desktop,production,webkit2_41 -ldflags '-s -w' -o build/wordpress-sandbox .
chmod +x run.sh
mkdir -p "$HOME/.local/share/applications"
sandbox_launcher_path="${project_dir//\\/\\\\}"
sandbox_launcher_path="${sandbox_launcher_path//\"/\\\"}"
cat > "$HOME/.local/share/applications/wordpress-sandbox.desktop" <<EOF
[Desktop Entry]
Type=Application
Name=WordPress Sandbox
Comment=Manage local WordPress installations
Exec="${sandbox_launcher_path}/run.sh"
Terminal=false
Categories=Development;
EOF
echo 'Setup complete. Opening WordPress Sandbox. Later, use the applications menu.'
exec ./run.sh
