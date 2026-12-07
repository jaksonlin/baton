param(
    [string]$Version = "",
    [string]$OutDir = ""
)

$ErrorActionPreference = "Stop"
$RepoRoot = (Resolve-Path (Join-Path $PSScriptRoot "..")).Path
if ([string]::IsNullOrWhiteSpace($OutDir)) {
    $OutDir = Join-Path $RepoRoot "dist"
}
New-Item -ItemType Directory -Force -Path $OutDir | Out-Null

if ([string]::IsNullOrWhiteSpace($Version)) {
    try {
        $gitVer = (& git -C $RepoRoot describe --tags --always --dirty 2>$null | Select-Object -First 1)
        if ($LASTEXITCODE -eq 0 -and -not [string]::IsNullOrWhiteSpace($gitVer)) {
            $Version = $gitVer.Trim()
        }
    } catch {}
    if ([string]::IsNullOrWhiteSpace($Version)) {
        $Version = "dev"
    }
}

$utf8NoBom = [System.Text.UTF8Encoding]::new($false)
$stageRoot = Join-Path ([System.IO.Path]::GetTempPath()) ("baton-note-skill-stage-" + [System.Guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Force -Path $stageRoot | Out-Null

$origGOOS = $env:GOOS
$origGOARCH = $env:GOARCH
$origCGO = $env:CGO_ENABLED

function Invoke-CrossBuild([string]$goos, [string]$goarch, [string]$outPath) {
    $env:GOOS = $goos
    $env:GOARCH = $goarch
    $env:CGO_ENABLED = "0"
    & go build -trimpath -ldflags "-s -w -X main.version=$Version" -o $outPath (Join-Path $RepoRoot "cmd\baton-note")
    if ($LASTEXITCODE -ne 0) {
        throw "Cross-build failed for $goos/$goarch"
    }
}

$runPS1 = @'
param(
    [Parameter(ValueFromRemainingArguments = $true)]
    [string[]]$CliArgs
)

$ErrorActionPreference = "Stop"
$exe = Join-Path $PSScriptRoot "baton-note-windows-amd64.exe"
if (-not (Test-Path $exe)) {
    throw "Bundled baton-note binary not found: $exe"
}
& $exe @CliArgs
exit $LASTEXITCODE
'@ -replace "`r`n", "`n"

$runSH = @'
#!/usr/bin/env bash
set -euo pipefail
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ARCH="$(uname -m)"
case "$ARCH" in
  arm64|aarch64) BIN="$SCRIPT_DIR/baton-note-darwin-arm64" ;;
  x86_64|amd64)  BIN="$SCRIPT_DIR/baton-note-darwin-amd64" ;;
  *)
    echo "Unsupported macOS architecture: $ARCH" >&2
    exit 1
    ;;
esac
if [ ! -x "$BIN" ]; then
  chmod +x "$BIN"
fi
exec "$BIN" "$@"
'@ -replace "`r`n", "`n"

try {
    $binCache = Join-Path $stageRoot "bins"
    New-Item -ItemType Directory -Force -Path $binCache | Out-Null

    $winExe = Join-Path $binCache "baton-note-windows-amd64.exe"
    $macArm = Join-Path $binCache "baton-note-darwin-arm64"
    $macAmd = Join-Path $binCache "baton-note-darwin-amd64"

    Write-Output "Building baton-note ($Version) for windows/amd64, darwin/arm64, darwin/amd64..."
    Invoke-CrossBuild "windows" "amd64" $winExe
    Invoke-CrossBuild "darwin" "arm64" $macArm
    Invoke-CrossBuild "darwin" "amd64" $macAmd

    # Restore native host env before running Windows binary / packager.
    $env:GOOS = $origGOOS
    $env:GOARCH = $origGOARCH
    $env:CGO_ENABLED = $origCGO

    $tplDir = Join-Path $stageRoot "tpl"
    New-Item -ItemType Directory -Force -Path (Join-Path $tplDir "references") | Out-Null
    & $winExe skill --out (Join-Path $tplDir "SKILL.md") --ref-out (Join-Path $tplDir "references\format.md") | Out-Null
    if ($LASTEXITCODE -ne 0) {
        throw "Failed to generate SKILL.md / format.md from built binary"
    }

    # 1. Windows amd64 Skill ZIP
    $winSkillDir = Join-Path $stageRoot "win\baton-note-distill"
    New-Item -ItemType Directory -Force -Path (Join-Path $winSkillDir "scripts"), (Join-Path $winSkillDir "references") | Out-Null
    Copy-Item (Join-Path $tplDir "SKILL.md") (Join-Path $winSkillDir "SKILL.md")
    Copy-Item (Join-Path $tplDir "references\format.md") (Join-Path $winSkillDir "references\format.md")
    Copy-Item $winExe (Join-Path $winSkillDir "scripts\baton-note-windows-amd64.exe")
    [System.IO.File]::WriteAllText((Join-Path $winSkillDir "scripts\run.ps1"), $runPS1, $utf8NoBom)

    $winZip = Join-Path $OutDir "baton-note-distill-windows-amd64.zip"
    & go run (Join-Path $PSScriptRoot "pack_skill_zip.go") -src $winSkillDir -out $winZip
    if ($LASTEXITCODE -ne 0) { throw "Failed to pack $winZip" }

    # 2. macOS (arm64 + amd64 universal) Skill ZIP
    $macSkillDir = Join-Path $stageRoot "mac\baton-note-distill"
    New-Item -ItemType Directory -Force -Path (Join-Path $macSkillDir "scripts"), (Join-Path $macSkillDir "references") | Out-Null
    Copy-Item (Join-Path $tplDir "SKILL.md") (Join-Path $macSkillDir "SKILL.md")
    Copy-Item (Join-Path $tplDir "references\format.md") (Join-Path $macSkillDir "references\format.md")
    Copy-Item $macArm (Join-Path $macSkillDir "scripts\baton-note-darwin-arm64")
    Copy-Item $macAmd (Join-Path $macSkillDir "scripts\baton-note-darwin-amd64")
    [System.IO.File]::WriteAllText((Join-Path $macSkillDir "scripts\run.sh"), $runSH, $utf8NoBom)

    $macZip = Join-Path $OutDir "baton-note-distill-macos.zip"
    & go run (Join-Path $PSScriptRoot "pack_skill_zip.go") -src $macSkillDir -out $macZip
    if ($LASTEXITCODE -ne 0) { throw "Failed to pack $macZip" }

    Write-Output "`nPackaged Skill ZIPs:"
    foreach ($z in @($winZip, $macZip)) {
        $fi = Get-Item $z
        $hash = (Get-FileHash -Path $z -Algorithm SHA256).Hash.ToLower()
        Write-Output ("  {0} ({1:N2} MB)  sha256={2}" -f $fi.FullName, ($fi.Length / 1MB), $hash)
    }
} finally {
    $env:GOOS = $origGOOS
    $env:GOARCH = $origGOARCH
    $env:CGO_ENABLED = $origCGO
    Remove-Item -Recurse -Force $stageRoot -ErrorAction SilentlyContinue
}
