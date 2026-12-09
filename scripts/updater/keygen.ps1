# Regenerates the update signing key pair with `mygo keygen` into a NEW
# timestamped directory under %APPDATA%\tangbao-update-keys (never clobbers a
# previous pair) and refreshes the canonical repo public key.
# The private key never leaves that directory and is never printed.
$ErrorActionPreference = "Stop"
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8

$root = Join-Path $env:APPDATA "tangbao-update-keys"
New-Item -ItemType Directory -Force -Path $root | Out-Null
$dir = Join-Path $root ("v" + (Get-Date -Format "yyyyMMdd-HHmmss"))

env GOTOOLCHAIN=auto mygo keygen -o $dir
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

# Stable path: keep "current" pointing at the newest pair so mygo.config.ts
# (which stores an absolute path) and release.ps1 keep working after reruns.
# Keep a junctionless copy — a copy is immune to directory-rename issues.
$current = Join-Path $root "current"
if (Test-Path -LiteralPath $current) { Remove-Item -LiteralPath $current -Recurse -Force }
New-Item -ItemType Directory -Force -Path $current | Out-Null
Copy-Item -LiteralPath (Join-Path $dir "mygo-update.key") -Destination (Join-Path $current "mygo-update.key")
Copy-Item -LiteralPath (Join-Path $dir "mygo-update.pub") -Destination (Join-Path $current "mygo-update.pub")

# Least privilege on Windows: Go's 0600 does not map to NTFS ACLs, so reset
# inheritance explicitly. Private key: current user only. Public key: read.
foreach ($d in @($dir, $current)) {
    icacls (Join-Path $d "mygo-update.key") /inheritance:r /grant:r "$env:USERDOMAIN\$env:USERNAME:F" | Out-Null
    icacls (Join-Path $d "mygo-update.pub") /inheritance:r /grant:r "$env:USERDOMAIN\$env:USERNAME:R" "BUILTIN\Administrators:R" "NT AUTHORITY\SYSTEM:F" | Out-Null
}

# Publish the new public key to the repo (updates.publicKey reads it).
Copy-Item -LiteralPath (Join-Path $dir "mygo-update.pub") -Destination (Join-Path $PSScriptRoot "mygo-update.pub") -Force

Write-Output ("keydir=" + $dir)
Write-Output ("repo_pub=" + (Join-Path $PSScriptRoot "mygo-update.pub"))
Write-Output "public_key_line:"
Get-Content -LiteralPath (Join-Path $PSScriptRoot "mygo-update.pub")
Write-Output ("stable_key=" + (Join-Path $current "mygo-update.key"))
Write-Output "NOTE: mygo.config.ts updates.privateKey points at the stable 'current' copy."
Write-Output "private_key_not_printed"
