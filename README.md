# WordPress Sandbox

Local WordPress development using Go, Apache, PHP, Docker Compose and isolated database volumes.

## CLI (Ubuntu / WSL 2)

Requirements: Go 1.23+, local Docker Engine, Compose, Buildx and an existing initialized, populated Lando environment for the first export. Runtime images and missing package dependencies may require internet access.

Install once from this repository:

```sh
bash install-cli.sh
```

Run from the root of any WordPress project:

```sh
wp-sandbox
```

If needed, add `~/.local/bin` to PATH. The CLI stays in the foreground and prints the host, port, URL, working-copy path and debug-log path. Run the same command in another project root to start an independent instance. Ctrl+C stops only that instance's Apache/PHP, database, dependency jobs and log processes. Database volumes and files are retained. Lando is managed separately.

```sh
wp-sandbox --verbose
wp-sandbox stop
wp-sandbox --refresh
wp-sandbox list
```

- `--verbose` streams setup diagnostics, service logs and the persistent WordPress/PHP debug log.
- `stop` stops the current instance from another terminal or after an interrupted run.
- `--refresh` creates a new snapshot from local files and the existing Lando database. It may allocate a new port and does not merge previous working-copy edits.
- `list` displays registered instances.

The default command resumes the last snapshot without another export. Edit the printed working-copy directory. Missing declared dependencies are checked again on startup.

The CLI reads local Lando service metadata and runs only `lando db-export` to retrieve database data. It preserves current WordPress core, inspects Composer manifests, lockfiles, installed packages and the local database's active plugins and themes. Missing files are reported rather than replaced with guessed versions. Composer/Node installation lifecycle scripts and application builds are not run. Composer install plugins may execute for package placement. WordPress debug logging is enabled by default and stored outside the public directory. The web port binds to loopback; the running containers use an internal Docker network.

Custom platform configuration, private package credentials, external symlinks, missing core files, unsupported PHP extensions and additional platform services may require adaptation. WSL browser access assumes localhost forwarding. If abrupt termination prevents cleanup, run `wp-sandbox stop` or start again. No deployment, synchronization, commit or push functionality is included in the CLI.

## Existing desktop tool

A desktop tool for creating and importing local WordPress installations with selectable PHP, WordPress, MySQL, and MariaDB versions. Built with Go, Wails, and plain HTML/CSS/JavaScript.

## First run

Download and extract this repository, then open a terminal in its folder.

Linux Mint, Ubuntu, or Debian:

```sh
bash ./setup.sh
```

Windows 11, from PowerShell:

```powershell
powershell -ExecutionPolicy Bypass -File .\setup.ps1
```

Setup installs the required Go toolchain, Git, Docker/Compose, and desktop dependencies, builds the app, and creates a launcher. Internet access and administrator approval are required. Windows may request a restart for Docker/WSL; rerun setup afterward.

### WSL 2 (Ubuntu or Debian)

If WSL 2 is already installed with systemd and Linux GUI support (WSLg), use `bash ./setup.sh` inside your WSL terminal as your normal Linux user. This setup is intended for Docker Engine running inside WSL, without Docker Desktop for Windows.

- Windows administrator approval is normally not required for setup inside an existing, configured WSL distribution. Installing or enabling WSL itself may require Windows administrator approval.
- Linux `sudo` access is required during setup to install system dependencies, configure the Docker group, and start the Docker service. This uses your Linux credentials, not your Windows administrator credentials.
- After successful setup, run `bash ./run.sh` from the project folder inside WSL. Normal use does not require `sudo` or Windows administrator privileges.

WSL-specific operation has not been tested. On managed computers, organizational restrictions still apply.

## Use

Open **WordPress Sandbox** from the applications menu on Linux or the desktop shortcut on Windows. Setup is only needed once.

Choose **Create / Import**, select your versions and source, and start. GitHub repositories, ZIP archives, and local folders are supported. Include one `.sql` or `.sql.gz` dump in the import root to restore existing content.

PHP, WordPress, databases, and declared project dependencies are installed automatically. **Stop** stops an installation; **Stop all** stops every installation. Closing the app also stops its installations. Files and databases are retained.
