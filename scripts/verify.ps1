# Full verification pipeline. Stops at the first failure.
$ErrorActionPreference = 'Stop'
$env:GOTOOLCHAIN = 'auto'

$repoRoot = (Resolve-Path (Join-Path $PSScriptRoot '..')).Path
Push-Location $repoRoot

Write-Host '=== 1/4 gofmt -l . | Select-String -NotMatch "^(vendor|\.orch)" ==='
$fmt = & gofmt -l . | Select-String -NotMatch "^(vendor|\.orch)"
if ($LASTEXITCODE -ne 0) { Pop-Location; exit 1 }
if ($fmt) {
    Write-Host 'gofmt reported unformatted files:'
    $fmt | ForEach-Object { Write-Host $_ }
    Pop-Location; exit 1
}
Write-Host 'gofmt clean.'

Write-Host '=== 2/4 go vet -mod=readonly ./... ==='
& go vet -mod=readonly ./...
if ($LASTEXITCODE -ne 0) { Pop-Location; exit 1 }

Write-Host '=== 3/4 go test -mod=readonly -count=1 ./... ==='
& go test -mod=readonly -count=1 ./...
if ($LASTEXITCODE -ne 0) { Pop-Location; exit 1 }

Write-Host '=== 4/4 check-contracts.ps1 ==='
& (Join-Path $PSScriptRoot 'check-contracts.ps1')
if ($LASTEXITCODE -ne 0) { Pop-Location; exit 1 }

Write-Host ''
Write-Host 'All checks passed.'
exit 0
