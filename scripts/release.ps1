# Builds the signed update feed directory without a full mygo build.
#
# Usage:
#   scripts/release.ps1 [-Version <semver>] [-TargetUrl <https-url>] [-Archive <path>] [-OutDir <dir>]
#
# -Version    defaults to the version in mygo.config.ts
# -TargetUrl  defaults to updates.url from mygo.config.ts (the HTTPS feed root);
#             the local test feed is https://localhost:18443
# -Archive    optional path to an existing release artifact to sign instead of
#             building; when omitted the script runs `mygo build -upload`
#
# Either way the script produces <OutDir> holding, per GOOS/GOARCH target,
# tangbao-<version>-<target>.tar.gz (signed archive) and update-<target>.json
# (manifest per mygo v0.7.4: signature is base64 Ed25519 over the SHA-256
# digest of the archive, url resolved against TargetUrl).
param(
    [string]$Version,
    [string]$TargetUrl,
    [string]$Archive,
    [string]$OutDir = (Join-Path (Get-Location) "build\update-feed")
)
$ErrorActionPreference = "Stop"
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8

$repo = Resolve-Path (Join-Path $PSScriptRoot "..")
$cfgJson = & bun --cwd $repo -e "const c=(await import('./mygo.config.ts')).default; process.stdout.write(JSON.stringify({version:c.version, updates:c.updates ?? null}))"
if ($LASTEXITCODE -ne 0) { throw "could not evaluate mygo.config.ts" }
$cfg = $cfgJson | ConvertFrom-Json
if (-not $cfg.updates) { throw "mygo.config.ts has no updates section" }

# --- Resolve the signing key (private key never printed or copied) ---
# MYGO_UPDATER_PRIVATE_KEY (a path, as mygo build expects) wins; otherwise
# fall back to updates.privateKey from mygo.config.ts.
$keyPath = $env:MYGO_UPDATER_PRIVATE_KEY
if (-not ($keyPath -and (Test-Path -LiteralPath $keyPath -PathType Leaf))) {
    $keyPath = $cfg.updates.privateKey
}
if (-not $keyPath -or -not (Test-Path -LiteralPath $keyPath -PathType Leaf)) {
    throw "update signing key not found; set MYGO_UPDATER_PRIVATE_KEY or updates.privateKey"
}
$pubKey = (Get-Content -LiteralPath (Join-Path $repo "scripts\updater\mygo-update.pub") -Raw).Trim()

# --- Resolve the target URL ---
if (-not $TargetUrl) { $TargetUrl = $cfg.updates.url }
if ($TargetUrl -notmatch '^https://') { throw "TargetUrl must be https (got $TargetUrl)" }
# --- Default: discover the newest local release artifact (no build run) ---
if (-not $Archive) {
    $candidates = @()
    foreach ($dir in @((Join-Path $repo "build"), (Join-Path $repo "build\release"))) {
        if (Test-Path -LiteralPath $dir) {
            $candidates += Get-ChildItem -LiteralPath $dir -Filter "tangbao-*-windows-*.tar.gz" -File -ErrorAction SilentlyContinue
        }
    }
    if (-not $candidates) {
        throw "no release artifact found in build\ or build\release (tangbao-<version>-<goos>-<goarch>.tar.gz); build one or pass -Archive"
    }
    $Archive = ($candidates | Sort-Object LastWriteTime -Descending | Select-Object -First 1).FullName
    Write-Output ("artifact=" + $Archive)
}

# --- Local path: sign an existing release artifact into a real manifest ---
if (-not (Test-Path -LiteralPath $Archive -PathType Leaf)) { throw "archive not found: $Archive" }
$archive = (Resolve-Path -LiteralPath $Archive).Path
$archiveName = Split-Path $archive -Leaf
if ($archiveName -notmatch '-([0-9]+\.[0-9]+\.[0-9]+[^\-]*)-([a-z0-9]+)-([a-z0-9]+)\.tar\.gz$') {
    throw "archive name must be <slug>-<version>-<goos>-<goarch>.tar.gz (got $archiveName)"
}
$ver, $goos, $goarch = $Matches[1], $Matches[2], $Matches[3]
if (-not $Version) { $Version = $ver }   # default: the artifact's own version
if ($ver -ne $Version) { throw "archive version $ver differs from -Version $Version" }

New-Item -ItemType Directory -Force -Path $OutDir | Out-Null
Copy-Item -LiteralPath $archive -Destination (Join-Path $OutDir $archiveName) -Force

# Sign the SHA-256 digest of the archive with Ed25519 (mygo v0.7.4 algorithm)
# via the existing helper in scripts/updater, then write the manifest.
$sig = env GOTOOLCHAIN=auto go run ./scripts/updater/sign -key $keyPath -archive $archive
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

$size = (Get-Item -LiteralPath $archive).Length
$date = (Get-Date).ToUniversalTime().ToString("yyyy-MM-ddTHH:mm:ssZ")
$manifest = [ordered]@{
    version   = $Version
    notes     = "Tangbao $Version"
    date      = $date
    url       = ($TargetUrl.TrimEnd('/') + '/' + $archiveName)
    size      = $size
    signature = $sig
}
$manifestName = "update-$goos-$goarch.json"
# PS 5.1 has no utf8NoBOM encoding; write via .NET without a BOM.
[System.IO.File]::WriteAllText((Join-Path $OutDir $manifestName), ($manifest | ConvertTo-Json) + "`n", [System.Text.UTF8Encoding]::new($false))

Write-Output ("feed_dir=" + $OutDir)
Write-Output ("manifest=" + $manifestName)
Write-Output ("archive=" + $archiveName)
Write-Output ("size=" + $size)
Write-Output ("public_key=" + $pubKey)
Write-Output "private_key_not_printed"
