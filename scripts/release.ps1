# Builds a signed update feed directory from an existing release archive
# without running a full `mygo build`.
#
# Usage:
#   scripts/release.ps1 [-Version <semver>] [-TargetUrl <https-url>] [-Archive <path>] [-OutDir <dir>]
#
# -Version    defaults to the archive's embedded semver (or mygo.config.ts version)
# -TargetUrl  defaults to updates.url from mygo.config.ts, or when updates.github is
#             configured, https://github.com/<owner>/<repo>/releases/download/v<Version>
#             (local smoke feed passes https://localhost:18443)
# -Archive    optional path to an existing tangbao-<version>-<goos>-<goarch>.tar.gz;
#             when omitted, discovers the newest archive produced by
#             scripts/build-native.ps1 in build\windows-amd64 (or build\)
#
# Produces <OutDir> holding tangbao-<version>-<goos>-<goarch>.tar.gz and
# update-<goos>-<goarch>.json (manifest per mygo v0.7.4: signature is base64
# Ed25519 over the SHA-256 digest of the archive, url resolved against TargetUrl).
param(
    [string]$Version,
    [string]$TargetUrl,
    [string]$Archive,
    [string]$OutDir
)
$ErrorActionPreference = "Stop"
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8

$repo = (Resolve-Path (Join-Path $PSScriptRoot "..")).Path
if (-not $OutDir) { $OutDir = Join-Path $repo "build\update-feed" }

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

# --- Default: discover the newest local release artifact (aligned with scripts/build-native.ps1) ---
if (-not $Archive) {
    $candidates = @()
    foreach ($dir in @((Join-Path $repo "build\windows-amd64"), (Join-Path $repo "build"))) {
        if (Test-Path -LiteralPath $dir) {
            $candidates += Get-ChildItem -LiteralPath $dir -Filter "tangbao-*-windows-*.tar.gz" -File -ErrorAction SilentlyContinue
        }
    }
    if (-not $candidates) {
        throw "no release artifact found in build\windows-amd64 or build\ (tangbao-<version>-<goos>-<goarch>.tar.gz); run scripts/build-native.ps1 or pass -Archive"
    }
    $Archive = ($candidates | Sort-Object LastWriteTime -Descending | Select-Object -First 1).FullName
    Write-Output ("artifact=" + $Archive)
}

# --- Validate archive and version ---
if (-not (Test-Path -LiteralPath $Archive -PathType Leaf)) { throw "archive not found: $Archive" }
$archive = (Resolve-Path -LiteralPath $Archive).Path
$archiveName = Split-Path $archive -Leaf
if ($archiveName -notmatch '-([0-9]+\.[0-9]+\.[0-9]+[^\-]*)-([a-z0-9]+)-([a-z0-9]+)\.tar\.gz$') {
    throw "archive name must be <slug>-<version>-<goos>-<goarch>.tar.gz (got $archiveName)"
}
$ver, $goos, $goarch = $Matches[1], $Matches[2], $Matches[3]
if (-not $Version) { $Version = $ver }   # default: the artifact's own version
if ($ver -ne $Version) { throw "archive version $ver differs from -Version $Version" }

# --- Resolve the target URL (supports updates.url and updates.github) ---
if (-not $TargetUrl) {
    if ($cfg.updates.url) {
        $TargetUrl = [string]$cfg.updates.url
    } elseif ($cfg.updates.github) {
        $TargetUrl = "https://github.com/$(([string]$cfg.updates.github).Trim('/'))/releases/download/v$Version"
    }
}
if ($TargetUrl -notmatch '^https://') { throw "TargetUrl must be https (got $TargetUrl)" }

New-Item -ItemType Directory -Force -Path $OutDir | Out-Null
$dstArchive = Join-Path (Resolve-Path -LiteralPath $OutDir).Path $archiveName
if ([System.IO.Path]::GetFullPath($archive) -ne [System.IO.Path]::GetFullPath($dstArchive)) {
    Copy-Item -LiteralPath $archive -Destination $dstArchive -Force
}

# Sign the SHA-256 digest of the archive with Ed25519 (mygo v0.7.4 algorithm)
# via the existing helper in scripts/updater, then write the manifest.
$prevToolchain = $env:GOTOOLCHAIN
try {
    $env:GOTOOLCHAIN = "auto"
    Push-Location -LiteralPath $repo
    try {
        $sig = (& go run ./scripts/updater/sign -key $keyPath -archive $archive) | Out-String
        if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
        $sig = $sig.Trim()
    } finally {
        Pop-Location
    }
} finally {
    if ($null -eq $prevToolchain) {
        Remove-Item Env:GOTOOLCHAIN -ErrorAction SilentlyContinue
    } else {
        $env:GOTOOLCHAIN = $prevToolchain
    }
}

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
