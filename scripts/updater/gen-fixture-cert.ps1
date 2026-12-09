param([string]$Dir)
# Generates a self-signed certificate for the HTTPS update fixture
# (fixture.crt + fixture.key + the client-trust fixture-ca.pem). The
# directory defaults to Go's os.TempDir()\tangbao-update-fixture — the
# exact path scripts/updater/check.go loads at runtime (PowerShell's
# $env:TEMP may differ, e.g. C:\Windows\Temp under an elevated session).
# Nothing certificate-shaped is written to the repository; a clean
# checkout builds without running this script. Nothing here touches the
# app's TLS or the update signing keys.
$ErrorActionPreference = "Stop"
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
if (-not $Dir) {
    $Dir = Join-Path ([System.IO.Path]::GetTempPath().TrimEnd('\')) "tangbao-update-fixture"
}
$dir = $Dir
New-Item -ItemType Directory -Force -Path $dir | Out-Null
$crt = Join-Path $dir "fixture.crt"
$key = Join-Path $dir "fixture.key"
$ca  = Join-Path $dir "fixture-ca.pem"

& openssl req -x509 -newkey rsa:2048 -nodes -days 30 `
    -subj "/CN=localhost" -addext "subjectAltName=DNS:localhost,IP:127.0.0.1" `
    -keyout $key -out $crt
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
# Client trust file: certificate only (no private key).
Copy-Item -LiteralPath $crt -Destination $ca -Force

Write-Output "fixture_dir=$dir"
Write-Output "ca_pem=$ca"
