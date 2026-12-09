$ErrorActionPreference = 'Stop'
$repo = Split-Path -Parent $PSScriptRoot
Set-Location -LiteralPath $repo
$env:GOTOOLCHAIN = 'auto'
$env:CGO_ENABLED = '0'
& mygo build -platform windows/amd64 -skip-build-command -o build
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

$releaseDir = Join-Path $repo 'build/windows-amd64'
$appName = ([string][char]0x7cd6) + [char]0x5305 + '.exe'
$app = Join-Path $releaseDir $appName
if (-not (Test-Path -LiteralPath $app -PathType Leaf)) { throw "Missing native executable: $app" }
$daemonExe = Join-Path $releaseDir 'tangbaod.exe'
$env:GOOS = 'windows'
$env:GOARCH = 'amd64'
& go build -mod=readonly -ldflags "-H=windowsgui -s -w" -o $daemonExe ./cmd/tangbaod
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
if (-not (Test-Path -LiteralPath $daemonExe -PathType Leaf)) { throw "Missing daemon executable: $daemonExe" }
$ghosttyDll = Join-Path $releaseDir 'ghostty-vt.dll'
if (-not (Test-Path -LiteralPath $ghosttyDll -PathType Leaf)) { throw "Missing Ghostty VT library alongside tangbaod.exe: $ghosttyDll" }
$installer = Get-ChildItem -LiteralPath $releaseDir -Filter 'tangbao-setup-*-amd64.exe' -File |
    Sort-Object LastWriteTime -Descending | Select-Object -First 1
if (!$installer) { throw 'Windows installer missing' }
$seven = Get-Command 7z.exe -ErrorAction SilentlyContinue
$extractor = if ($seven) { $seven.Source } else { Join-Path $env:ProgramFiles '7-Zip/7z.exe' }
# Hash the extracted bytes without writing or launching the application.
foreach ($member in @($appName, 'ghostty-vt.dll')) {
    $expected = (Get-FileHash -LiteralPath (Join-Path $releaseDir $member)).Hash
    & python -c "import hashlib,subprocess,sys; data=subprocess.check_output([sys.argv[1],'e','-so',sys.argv[2],'-r',sys.argv[3]]); sys.exit(0 if hashlib.sha256(data).hexdigest()==sys.argv[4].lower() else 1)" $extractor $installer.FullName $member $expected
    if ($LASTEXITCODE -ne 0) { throw "Installer payload mismatch for $member" }
}
Get-FileHash -LiteralPath $installer.FullName
