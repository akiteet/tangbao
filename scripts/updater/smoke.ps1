# Real HTTPS update smoke for mygo.Updater (built-in feed, v0.7.4).
#
# Produces the release artifact (scripts/release.ps1), serves it over a
# local HTTPS fixture (self-signed cert trusted only by the smoke
# client), and drives the BUILT-IN feed through four branches via
# -ldflags packageUpdateFeed/packageUpdateKey — the exact variables
# `mygo build` sets. The client runs from a disposable temp copy of the
# runner binary so Update.Install's swapFiles replaces temp files, never
# the repo app. No plain-HTTP listener; no app TLS weakening; fixture
# certs live only in %TEMP%\tangbao-update-fixture\ (never committed);
# a clean checkout builds without this script.
$ErrorActionPreference = "Stop"
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
$root = Resolve-Path (Join-Path $PSScriptRoot "..\..")
Set-Location $root

$pubPath = Join-Path $PSScriptRoot "mygo-update.pub"
$pub = (Get-Content -LiteralPath $pubPath -Raw).Trim()
if ($pub -notmatch '^[A-Za-z0-9+/]+=*$') { throw "public key file is not base64" }

$stage = Join-Path $root "build\updates-smoke"
$port = 18443
$base = "https://localhost:$port"
$target = "windows-amd64"

# 1. Fixture certificate: written to Go's os.TempDir() only (nothing
#    committed). PowerShell's $env:TEMP can differ from Go's TempDir
#    (e.g. C:\Windows\Temp under an elevated session); every temp path
#    below uses the same Go-consistent base so the client and server
#    agree on cert locations.
$tmp = [System.IO.Path]::GetTempPath().TrimEnd('\')
& (Join-Path $PSScriptRoot "gen-fixture-cert.ps1")
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
$fixDir = Join-Path $tmp "tangbao-update-fixture"
$caPem = Join-Path $fixDir "fixture-ca.pem"
$unrelatedCa = Join-Path $fixDir "unrelated-ca.pem"
if (-not (Test-Path $unrelatedCa)) {
    & openssl req -x509 -newkey rsa:2048 -nodes -days 30 -subj "/CN=unrelated.example" -keyout (Join-Path $fixDir "unrelated.key") -out $unrelatedCa
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
}

# 2. Real release artifact: build a disposable 0.1.1 archive (the running
#    version is 0.1.0), then sign it into a genuine manifest via
#    release.ps1 (local path; `mygo build -upload` needs github/s3, which
#    this url-based feed does not have).
$work = Join-Path $tmp "tangbao-update-smoke-release"
$appDir = Join-Path $work "tangbao-0.1.1-windows-amd64"
Remove-Item -Recurse -Force -Path $work -ErrorAction SilentlyContinue
New-Item -ItemType Directory -Force -Path $appDir | Out-Null
Set-Content -LiteralPath (Join-Path $appDir "糖包.exe") -Value "tangbao smoke payload`r`n" -Encoding ASCII
Set-Content -LiteralPath (Join-Path $appDir "resources.dat") -Value "resource" -Encoding ASCII
$tarball = Join-Path $work "tangbao-0.1.1-windows-amd64.tar.gz"
& tar -czf $tarball -C $work "tangbao-0.1.1-windows-amd64"
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
& (Join-Path $PSScriptRoot "..\release.ps1") -Version 0.1.1 -Archive $tarball -OutDir $stage -TargetUrl $base
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

# 3. Variant manifests for the other branches (same archive, different
#    signature), laid out as subdirectories so each branch gets its own
#    feed URL.
$name = "update-$target.json"
$archiveName = (Get-ChildItem -LiteralPath $stage -Filter *.tar.gz | Select-Object -First 1).Name
$sameDir = Join-Path $stage "same"; $badDir = Join-Path $stage "badsig"
New-Item -ItemType Directory -Force -Path $sameDir, $badDir | Out-Null
Copy-Item -LiteralPath (Join-Path $stage $archiveName) -Destination (Join-Path $sameDir $archiveName)
Copy-Item -LiteralPath (Join-Path $stage $archiveName) -Destination (Join-Path $badDir $archiveName)
$m = Get-Content -LiteralPath (Join-Path $stage $name) -Raw | ConvertFrom-Json
# Variants keep the ABSOLUTE archive URL (mygo's httpGet refuses relative
# URLs); only the version comparison and signature differ.
$m.url = "$base/$archiveName"
[System.IO.File]::WriteAllText((Join-Path $sameDir $name), ($m | ConvertTo-Json) + "`n", [System.Text.UTF8Encoding]::new($false))
# badsig: flip the first signature byte.
$badsigBytes = [byte[]][System.Convert]::FromBase64String($m.signature)
$badsigBytes[0] = $badsigBytes[0] -bxor 0xFF
$m.signature = [System.Convert]::ToBase64String($badsigBytes)
[System.IO.File]::WriteAllText((Join-Path $badDir $name), ($m | ConvertTo-Json) + "`n", [System.Text.UTF8Encoding]::new($false))

# 4. Build the runner once, then copy it into a disposable temp dir: the
#    client binary's own directory is what Update.Install replaces.
$env:GOTOOLCHAIN = "auto"
$env:MYGO_ENV = "production"
$env:GOPROXY = "off"; $env:GOSUMDB = "off"
$clientExe = Join-Path $tmp "tangbao-update-smoke\check.exe"
New-Item -ItemType Directory -Force -Path (Split-Path $clientExe) | Out-Null
& go build -o $clientExe ./scripts/updater
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

# 5. Start the fixture server (job) and wait for the TLS listener.
$serverJob = Start-Job -ScriptBlock {
    param($exe, $stageDir)
    & $exe -role server -stage $stageDir 2>&1
} -ArgumentList $clientExe, $stage
try {
    $deadline = (Get-Date).AddSeconds(15)
    do {
        Start-Sleep -Milliseconds 200
        $up = Test-NetConnection -ComputerName localhost -Port $port -InformationLevel Quiet -WarningAction SilentlyContinue
    } while (-not $up -and (Get-Date) -lt $deadline)
    if (-not $up) {
        Write-Output "fixture server failed to listen on $port; server output:"
        Receive-Job $serverJob -Keep | Write-Output
        throw "fixture server did not listen on $port"
    }

    function Invoke-Branch([string]$Branch, [string]$Feed, [string]$Ca) {
        Write-Output "`n===== branch $Branch (feed $Feed) ====="
        # Link the branch's manifest URL and the repo public key exactly
        # as `mygo build` links them for apps with updates configured.
        & go build -ldflags "-X github.com/egoist/mygo.packageUpdateFeed=$Feed -X github.com/egoist/mygo.packageUpdateKey=$pub" -o $clientExe ./scripts/updater
        if ($LASTEXITCODE -ne 0) { throw "build for branch $Branch failed" }
        & $clientExe -role client -branch $Branch -pub $pubPath -ca $Ca 2>&1
        if ($LASTEXITCODE -ne 0) { throw "branch $Branch failed" }
    }
    Invoke-Branch "new"     "$base/$name"        $caPem
    Invoke-Branch "same"    "$base/same/$name"   $caPem
    Invoke-Branch "badsig"  "$base/badsig/$name" $caPem
    Invoke-Branch "badcert" "$base/$name"        $unrelatedCa

    Invoke-Branch "new"     "$base/$name"        $caPem
    Invoke-Branch "same"    "$base/same/$name"   $caPem
    Invoke-Branch "badsig"  "$base/badsig/$name" $caPem
    Invoke-Branch "badcert" "$base/$name"        $unrelatedCa
    Write-Output "`nRECEIVED-SERVER-LOG:"
    Receive-Job $serverJob -Keep | Write-Output
    Write-Output "UPDATES SMOKE OK: new-version install accepted, same-version up to date, bad signature rejected, untrusted certificate refused"
} finally {
    Stop-Job $serverJob -ErrorAction SilentlyContinue
    Remove-Job $serverJob -Force -ErrorAction SilentlyContinue
}
