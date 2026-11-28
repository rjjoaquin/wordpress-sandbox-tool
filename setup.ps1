$ErrorActionPreference = 'Stop'
Set-Location $PSScriptRoot

function Install-Dependency([string]$Id) {
    & winget install --id $Id --exact --silent --accept-package-agreements --accept-source-agreements --disable-interactivity
    if ($LASTEXITCODE -ne 0 -and $LASTEXITCODE -ne 3010 -and $LASTEXITCODE -ne -1978335189) {
        throw "Could not install $Id (exit $LASTEXITCODE). Run setup again after resolving the installer error."
    }
}

if (-not (Get-Command winget -ErrorAction SilentlyContinue)) {
    throw 'Windows App Installer (winget) is required. Install App Installer from Microsoft Store, then run setup again.'
}
if (-not (Get-Command go -ErrorAction SilentlyContinue)) { Install-Dependency 'GoLang.Go' }
if (-not (Get-Command git -ErrorAction SilentlyContinue)) { Install-Dependency 'Git.Git' }
if (-not (Test-Path "$env:ProgramFiles\Docker\Docker\Docker Desktop.exe")) { Install-Dependency 'Docker.DockerDesktop' }
$sandboxWebView = @(
    'HKLM:\SOFTWARE\WOW6432Node\Microsoft\EdgeUpdate\Clients\{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}',
    'HKCU:\SOFTWARE\Microsoft\EdgeUpdate\Clients\{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}'
)
if (-not ($sandboxWebView | Where-Object { Test-Path $_ })) { Install-Dependency 'Microsoft.EdgeWebView2Runtime' }

$env:Path = [Environment]::GetEnvironmentVariable('Path', 'Machine') + ';' + [Environment]::GetEnvironmentVariable('Path', 'User')
Start-Process "$env:ProgramFiles\Docker\Docker\Docker Desktop.exe"
Write-Host 'Waiting for Docker Desktop. Complete any Windows restart or WSL setup requested by its installer.'
$sandboxDockerReady = $false
for ($i = 0; $i -lt 90; $i++) {
    try { & docker info --format '{{.ServerVersion}}' 2>$null | Out-Null } catch { }
    if ($LASTEXITCODE -eq 0) { $sandboxDockerReady = $true; break }
    Start-Sleep -Seconds 2
}
if (-not $sandboxDockerReady) { throw 'Docker is not ready. Complete its setup or restart Windows, then run this setup again.' }
New-Item -ItemType Directory -Force build | Out-Null
& go build -tags desktop,production -ldflags '-s -w -H windowsgui' -o build/wordpress-sandbox.exe .
if ($LASTEXITCODE -ne 0) { throw 'Application build failed.' }
$sandboxShell = New-Object -ComObject WScript.Shell
$sandboxShortcut = $sandboxShell.CreateShortcut([IO.Path]::Combine([Environment]::GetFolderPath('Desktop'), 'WordPress Sandbox.lnk'))
$sandboxShortcut.TargetPath = [IO.Path]::Combine($PSScriptRoot, 'build', 'wordpress-sandbox.exe')
$sandboxShortcut.WorkingDirectory = $PSScriptRoot
$sandboxShortcut.Save()
Write-Host 'Setup complete. Later, open WordPress Sandbox using the desktop shortcut.'
Start-Process $sandboxShortcut.TargetPath
