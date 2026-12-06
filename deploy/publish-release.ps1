param(
    [string]$HostAddr = "ubuntu@43.162.93.103",
    [string]$RemoteReleasesDir = "/var/lib/baton/releases",
    [string]$Version = "",
    [string]$Notes = "",
    [bool]$UpgradeServer = $true
)

$ErrorActionPreference = "Stop"
$RepoRoot = Split-Path -Parent $PSScriptRoot
Push-Location $RepoRoot

try {
    $gitHash = (git rev-parse --short HEAD).Trim()
    if ([string]::IsNullOrWhiteSpace($Version)) {
        $Version = (Get-Date -Format "yyyyMMdd") + "-" + $gitHash
    }

    $StageDir = Join-Path $RepoRoot "dist\release-stage"
    if (Test-Path $StageDir) {
        Remove-Item -Recurse -Force $StageDir
    }
    New-Item -ItemType Directory -Path $StageDir -Force | Out-Null

    $env:CGO_ENABLED = "0"
    $ldCli = "-s -w -X main.version=$Version"
    $ldTray = "-s -w -H=windowsgui -X main.version=$Version"

    Write-Host "[1/4] Cross-compiling release binaries (version=$Version)..."

    $env:GOOS = "linux"; $env:GOARCH = "amd64"
    go build -trimpath -ldflags="$ldCli" -o (Join-Path $StageDir "baton-linux-amd64") ./cmd/baton
    if ($LASTEXITCODE -ne 0) { throw "build baton-linux-amd64 failed" }

    $env:GOOS = "linux"; $env:GOARCH = "arm64"
    go build -trimpath -ldflags="$ldCli" -o (Join-Path $StageDir "baton-linux-arm64") ./cmd/baton
    if ($LASTEXITCODE -ne 0) { throw "build baton-linux-arm64 failed" }

    $env:GOOS = "windows"; $env:GOARCH = "amd64"
    go build -trimpath -ldflags="$ldCli" -o (Join-Path $StageDir "baton-windows-amd64.exe") ./cmd/baton
    if ($LASTEXITCODE -ne 0) { throw "build baton-windows-amd64.exe failed" }

    go build -trimpath -ldflags="$ldTray" -o (Join-Path $StageDir "baton-tray-windows-amd64.exe") ./cmd/baton-tray
    if ($LASTEXITCODE -ne 0) { throw "build baton-tray-windows-amd64.exe failed" }

    $env:GOOS = "darwin"; $env:GOARCH = "arm64"
    go build -trimpath -ldflags="$ldCli" -o (Join-Path $StageDir "baton-darwin-arm64") ./cmd/baton
    if ($LASTEXITCODE -ne 0) { throw "build baton-darwin-arm64 failed" }

    $env:GOOS = "darwin"; $env:GOARCH = "amd64"
    go build -trimpath -ldflags="$ldCli" -o (Join-Path $StageDir "baton-darwin-amd64") ./cmd/baton
    if ($LASTEXITCODE -ne 0) { throw "build baton-darwin-amd64 failed" }

    Write-Host "[2/4] Generating signed SHA-256 manifest.json..."
    $winCli = Join-Path $StageDir "baton-windows-amd64.exe"
    $manifestArgs = @("release", "manifest", "--dir", $StageDir, "--version", $Version)
    if (-not [string]::IsNullOrWhiteSpace($Notes)) {
        $manifestArgs += @("--notes", $Notes)
    }
    & $winCli @manifestArgs
    if ($LASTEXITCODE -ne 0) { throw "generate manifest failed" }

    Write-Host "[3/4] Uploading release bundle to $HostAddr..."
    ssh $HostAddr "rm -rf /tmp/baton-release-stage"
    if ($LASTEXITCODE -ne 0) { throw "prepare remote staging dir failed" }

    scp -r "$StageDir" "${HostAddr}:/tmp/baton-release-stage"
    if ($LASTEXITCODE -ne 0) { throw "scp release bundle failed" }

    $upgradeCmd = ""
    if ($UpgradeServer) {
        $upgradeCmd = "sudo systemctl stop baton-serve && sudo install -m 755 '$RemoteReleasesDir/baton-linux-amd64' /usr/local/bin/baton && sudo systemctl start baton-serve && sleep 1 && sudo systemctl is-active baton-serve && /usr/local/bin/baton version"
    } else {
        $upgradeCmd = "echo 'Skipped server binary restart (-UpgradeServer:$false)'"
    }

    $remoteScript = @"
set -euo pipefail
sudo mkdir -p "`$(dirname '$RemoteReleasesDir')"
sudo rm -rf '${RemoteReleasesDir}.next' '${RemoteReleasesDir}.prev'
sudo mv -T /tmp/baton-release-stage '${RemoteReleasesDir}.next'
sudo chown -R baton:baton '${RemoteReleasesDir}.next'
sudo chmod 755 '${RemoteReleasesDir}.next'
if sudo test -d '$RemoteReleasesDir'; then sudo mv -T '$RemoteReleasesDir' '${RemoteReleasesDir}.prev'; fi
sudo mv -T '${RemoteReleasesDir}.next' '$RemoteReleasesDir'
sudo rm -rf '${RemoteReleasesDir}.prev'
$upgradeCmd
"@

    Write-Host "[4/4] Activating releases directory ($RemoteReleasesDir)..."
    $remoteLf = $remoteScript -replace "`r`n", "`n"
    $remoteLf | ssh $HostAddr "tr -d '\r' | bash -s"
    if ($LASTEXITCODE -ne 0) { throw "remote activation failed" }

    Write-Host "Release $Version published successfully to $HostAddr ($RemoteReleasesDir)!"
}
finally {
    Remove-Item Env:\GOOS -ErrorAction SilentlyContinue
    Remove-Item Env:\GOARCH -ErrorAction SilentlyContinue
    Pop-Location
}
