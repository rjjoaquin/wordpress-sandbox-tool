# WordPress Sandbox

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

## Use

Open **WordPress Sandbox** from the applications menu on Linux or the desktop shortcut on Windows. Setup is only needed once.

Choose **Create / Import**, select your versions and source, and start. GitHub repositories, ZIP archives, and local folders are supported. Include one `.sql` or `.sql.gz` dump in the import root to restore existing content.

PHP, WordPress, databases, and declared project dependencies are installed automatically. **Stop** stops an installation; **Stop all** stops every installation. Closing the app also stops its installations. Files and databases are retained.
