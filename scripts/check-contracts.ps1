# Contract ownership checks for the Go host.
#
# Checks cover implementation ownership and package boundaries.
# Exit code 1 means at least one contract failed.
# Known exceptions are reported explicitly; add new exceptions only in the
# contract document, not by weakening these checks silently.

$ErrorActionPreference = "Stop"
$root = Split-Path -Parent $PSScriptRoot
$failures = 0

function RepoPath([string]$path) {
  return $path.Substring($root.Length + 1).Replace('\', '/')
}

$excludedDirs = @('.git', '.ref', 'node_modules', 'testdata', 'vendor', 'build', 'third_party')
$goFiles = @(
  Get-ChildItem -LiteralPath $root -File -Filter '*.go'
  Get-ChildItem -LiteralPath $root -Directory |
    Where-Object { $_.Name -notin $excludedDirs } |
    Get-ChildItem -Recurse -File -Filter '*.go' |
    Where-Object { (RepoPath $_.FullName) -notmatch '/(?:node_modules|vendor|testdata|build|third_party)/' }
)
$sourceFiles = @($goFiles | Where-Object { $_.Name -notmatch '_test\.go$' })
$sourcePaths = @($sourceFiles.FullName)

function Report([string]$name, [bool]$ok, [string[]]$details) {
  if ($ok) {
    Write-Host "PASS  $name"
  } else {
    Write-Host "FAIL  $name"
    $script:failures++
  }
  foreach ($line in $details) { Write-Host "      $line" }
}

function Hits([string]$pattern, [string[]]$paths) {
  if (-not $paths -or $paths.Count -eq 0) { return @() }
  return @(Select-String -LiteralPath $paths -Pattern $pattern |
    ForEach-Object { "{0}:{1}: {2}" -f (RepoPath $_.Path), $_.LineNumber, $_.Line.Trim() })
}

function ImportHits([string]$packagePattern, [string[]]$paths) {
  foreach ($path in $paths) {
    $source = Get-Content -LiteralPath $path -Raw
    $declarations = [regex]::Matches($source, '(?m)^[ \t]*import\b[ \t]*(?:\((?<specs>[^)]*)\)|(?<specs>[^\r\n]+))')
    foreach ($declaration in $declarations) {
      $specs = $declaration.Groups['specs'].Value -replace '(?m)//.*$', ''
      $pattern = '(?:^|[;\r\n])[ \t]*(?:[\w.]+[ \t]+)?["\x60](?<path>' + $packagePattern + ')["\x60]'
      foreach ($match in [regex]::Matches($specs, $pattern)) {
        "{0}: imports {1}" -f (RepoPath $path), $match.Groups['path'].Value
      }
    }
  }
}

# 1. Native journal parsing belongs to internal/sessionlog.
$journalOwner = Join-Path $root 'internal/sessionlog/sessionlog.go'
$nativeSession = Join-Path $root 'internal/tangma/session.go'
$journalReader = @(Hits '^\s*func\s+Read\(' @($journalOwner | Where-Object { Test-Path -LiteralPath $_ }))
$nativeDelegation = @(Hits '\bsessionlog\s*\.\s*Read\s*\(' @($nativeSession | Where-Object { Test-Path -LiteralPath $_ }))
# JSON metadata decoding is separate from scanning the native JSONL journal.
$tangmaPaths = @($sourcePaths | Where-Object { (RepoPath $_) -like 'internal/tangma/*' })
$journalScanners = @(Hits '\bbufio\s*\.\s*New(?:Reader|Scanner)\b|\bjson\s*\.\s*NewDecoder\b' $tangmaPaths)
Report "session log reader owner" ($journalReader.Count -eq 1 -and $nativeDelegation.Count -gt 0 -and $journalScanners.Count -eq 0) @(
  $(if (-not $journalReader) { 'missing native journal reader in internal/sessionlog' })
  $(if (-not $nativeDelegation) { 'internal/tangma/session.go must call sessionlog.Read' })
  $journalReader
  $nativeDelegation
  $journalScanners
)

# 2. Check all application callers, including internal/tangma.
# Provider HTTP egress and credential headers belong to internal/provider/transport.
$transportPaths = @($sourcePaths | Where-Object { (RepoPath $_) -like 'internal/provider/transport/*' })
$outsideTransport = @($sourcePaths | Where-Object {
  $relative = RepoPath $_
  $relative -notlike 'internal/provider/transport/*' -and $relative -notlike 'scripts/*' -and
    # Update-feed download stream (signed updater), not provider egress.
    $relative -ne 'internal/platform/transport.go'
})
$requestOwner = @(Hits '^\s*func\s+\(\w+\s+Config\)\s+Request\s*\(' $transportPaths)
$streamOwner = @(Hits '^\s*func\s+\(\w+\s+Config\)\s+Stream\s*\(' $transportPaths)
$httpCalls = '\bhttp\s*\.\s*(?:NewRequest(?:WithContext)?|Get|Head|Post|PostForm|DefaultClient|DefaultTransport)\b|\.\s*RoundTrip\s*\(|\.\s*Do\s*\((?!\s*func\b)'
$headerName = '["\x60](?:authorization|x-api-key|anthropic-version)["\x60]'
$credentialHeaders = "(?:\[\s*|(?:Set|Add)\s*\(\s*)$headerName|$headerName\s*:"
$statusAndStream = '["\x60]provider HTTP %d|\bbufio\s*\.\s*NewScanner\s*\(\s*\w+\.Body\b'
$transportBypasses = @(Hits "$httpCalls|$credentialHeaders|$statusAndStream" $outsideTransport)
Report "provider transport owner" ($requestOwner.Count -eq 1 -and $streamOwner.Count -eq 1 -and $transportBypasses.Count -eq 0) @(
  $(if ($requestOwner.Count -ne 1 -or $streamOwner.Count -ne 1) { 'expected one Config.Request and one Config.Stream in internal/provider/transport' })
  $requestOwner
  $streamOwner
  $transportBypasses
)

# 3. Tool status vocabulary has one definition and ACP maps through it.
$statusOwners = @($sourceFiles | Where-Object {
  $source = Get-Content -LiteralPath $_.FullName -Raw
  if ((RepoPath $_.FullName) -eq 'agent/toolstatus.go') {
    $source = $source -replace 'func\s+NormalizeToolStatus\(status string\) string\s*\{\s*return string\(events\.NormalizeToolStatus\(status\)\)\s*\}', ''
  }
  $source -match 'func\s+NormalizeToolStatus\s*\('
})
$statusOK = $statusOwners.Count -eq 1 -and (RepoPath $statusOwners[0].FullName) -eq 'internal/events/runtime.go'
$acpHostPaths = @($sourcePaths | Where-Object { (RepoPath $_) -like 'internal/acphost/*' })
$acpMapping = @(Hits '\bevents\s*\.\s*NormalizeToolStatus\s*\(' $acpHostPaths)
$statusDetails = @($statusOwners | ForEach-Object { RepoPath $_.FullName })
$statusDetails += $acpMapping
Report "tool status vocabulary" ($statusOK -and $acpMapping.Count -gt 0) $statusDetails

# 4. Wire frame type literals must use frame_types.go constants in production Go.
$frameLiteral = @(Hits 'AgentUpdateFrame\{[^}]*Type:\s+["''](start|delta|reasoning_delta|tool_call|usage|done|error|context|system)["'']' $sourcePaths)
Report "frame type literals" ($frameLiteral.Count -eq 0) $frameLiteral

# 5. Approval JSON framing has one owner.
$approvalOwners = @($sourceFiles | Where-Object {
  (Get-Content -Raw $_.FullName) -match "func\s+marshalApproval"
})
$approvalOK = $approvalOwners.Count -eq 1 -and (RepoPath $approvalOwners[0].FullName) -like 'internal/approval/*'
$approvalDetails = @($approvalOwners | ForEach-Object { RepoPath $_.FullName })
Report "approval frame owner" $approvalOK $approvalDetails

# 6. Tool result completion belongs to agent (loop.go and context.go).
$toolResult = @(Hits 'Tool interrupted' @($sourcePaths | Where-Object {
  (RepoPath $_) -notin @('agent/loop.go', 'agent/context.go')
}))
Report "tool result completion owner" ($toolResult.Count -eq 0) $toolResult

function ServiceDefinitions([string]$name) {
  Hits "^\s*type\s+$name\b|^\s*func\s*\([^)]*\b$name\s*\)\s*\w+" $sourcePaths
}

# 7. GitService's API belongs to internal/git.
$gitDefinitions = @(ServiceDefinitions 'GitService')
$gitAlias = @($gitDefinitions | Where-Object { $_ -match '^host_aliases\.go:\d+: type GitService\s*=\s*git\.Service$' })
$gitUnexpected = @($gitDefinitions | Where-Object { $_ -notin $gitAlias })
$gitOwner = Test-Path -LiteralPath (Join-Path $root 'internal/git/git.go')
Report "GitService owner" ($gitOwner -and $gitUnexpected.Count -eq 0 -and $gitAlias.Count -eq 1) @(
  $(if ($gitOwner) { 'internal/git owns GitService' } else { 'missing internal/git owner' })
  $gitAlias
  $gitUnexpected
)

# 8. FilesService's API belongs to internal/files, with a main host-channel adapter.
$filesDefinitions = @(ServiceDefinitions 'FilesService')
$filesAdapter = @($filesDefinitions | Where-Object {
  $_ -match '^files\.go:\d+: (?:type FilesService\s+(?:=\s*files\.Service|struct\s*\{\s*files\.Service\s*\})$|func\s*\(\w+\s*\*FilesService\)\s*Watch\b)'
})
$filesUnexpected = @($filesDefinitions | Where-Object { $_ -notin $filesAdapter })
$filesOwner = Test-Path -LiteralPath (Join-Path $root 'internal/files/files.go')
Report "FilesService owner" ($filesOwner -and $filesUnexpected.Count -eq 0) @(
  $(if ($filesOwner) { 'internal/files owns FilesService' } else { 'missing internal/files owner' })
  $filesUnexpected
)

# 9. Production hideConsoleWindow behavior belongs to internal/winproc.
# Main aliases to winproc.Hide; ACP intentionally retains its process helper.
$hideDefinitions = @(Hits '^\s*(func\s+hideConsoleWindow\b|var\s+hideConsoleWindow\s*=)' $sourcePaths)
$hideUnexpected = @($hideDefinitions | Where-Object {
  $_ -notmatch '^host_aliases\.go:\d+: var\s+hideConsoleWindow\s*=\s*winproc\.Hide$' -and
  $_ -notmatch '^acp/proc_(windows|other)\.go:'
})
$hideOwner = (Test-Path (Join-Path $root 'internal/winproc/proc_windows.go')) -and (Test-Path (Join-Path $root 'internal/winproc/proc_other.go'))
$acpException = @($hideDefinitions | Where-Object { $_ -match '^acp/proc_(windows|other)\.go:' })
Report "hideConsoleWindow owner" ($hideOwner -and $hideUnexpected.Count -eq 0) @(
  $(if ($hideOwner) { 'internal/winproc owns production implementation' } else { 'missing internal/winproc implementation' })
  $hideUnexpected
  $(if ($acpException.Count -gt 0) { 'explicit ACP helper exception' })
  $acpException
)

# 10. TerminalService belongs to internal/terminal, with a main host-channel adapter.
$terminalDefinitions = @(ServiceDefinitions 'TerminalService')
$terminalUnexpected = @($terminalDefinitions | Where-Object {
  $_ -notmatch '^internal/terminal/' -and
  $_ -notmatch '^terminal\.go:\d+: (?:type TerminalService\s+(?:=\s*terminal\.Service|struct\s*\{\s*terminal\.Service\s*\})$|func\s*\(\w+\s*\*TerminalService\)\s*(?:Start|Stream)\b)'
})
$terminalOwner = Test-Path -LiteralPath (Join-Path $root 'internal/terminal/terminal.go')
Report "TerminalService owner" ($terminalOwner -and $terminalUnexpected.Count -eq 0) @(
  $(if ($terminalOwner) { 'internal/terminal owns TerminalService' } else { 'missing internal/terminal/terminal.go' })
  $terminalUnexpected
)

# 11. Native agent and ACP client state are private to their respective runtimes.
$outsideTangma = @($sourcePaths | Where-Object { $_ -notin $tangmaPaths })
$outsideACPHost = @($sourcePaths | Where-Object { $_ -notin $acpHostPaths })
$sessionAccess = @(
  Hits '\bsession\s*\.\s*agent\b' $outsideTangma
  Hits '\bsession\s*\.\s*client\b' $outsideACPHost
)
Report "runtime session state owners" ($sessionAccess.Count -eq 0) $sessionAccess

# 12. No legacy WebView native engine dispatch remains in production Go.
$nativeDispatch = @(Hits '\bengineID\s*(?:==|!=)\s*(?:nativeEngineID\b|"tangma")' $sourcePaths)
Report "native engine dispatch owner" ($nativeDispatch.Count -eq 0) $nativeDispatch

# 13. ACP frame synchronization belongs to the acphost Emitter.
$emitterOwners = @(Hits '^\s*type\s+Emitter\[.*\]\s+struct\b' $sourcePaths)
$emitterOK = $emitterOwners.Count -eq 1 -and $emitterOwners[0] -like 'internal/acphost/*'
$outsideEmitter = @(Hits '\bsession\s*\.\s*emitter\b|\b(?:frameMu|frameGeneration)\b' $outsideACPHost)
Report "frame synchronization owner" ($emitterOK -and $outsideEmitter.Count -eq 0) @(
  $(if (-not $emitterOK) { 'expected one Emitter in internal/acphost' })
  $emitterOwners
  $outsideEmitter
)

# 14. Main and the desktop adapters are the host. internal/platform remains
# the core exception. The standalone tooling and native PoC are not app code.
$corePaths = @($sourcePaths | Where-Object {
  $relative = RepoPath $_
  $relative.Contains('/') -and $relative -notmatch '^(?:adapters/nativeui|cmd/nativeui-poc|internal/platform|scripts)/'
})
$hostImports = @(ImportHits 'github\.com/egoist/mygo(?:/[^"\x60]+)?' $corePaths)
Report "mygo host import boundary" ($hostImports.Count -eq 0) $hostImports

# 15. The runtimes meet in the host adapter. Neither imports the other.
$tangmaGoPaths = @($goFiles.FullName | Where-Object { (RepoPath $_) -like 'internal/tangma/*' })
$acpHostGoPaths = @($goFiles.FullName | Where-Object { (RepoPath $_) -like 'internal/acphost/*' })
$runtimeImports = @(
  ImportHits 'tangbao/internal/acphost(?:/[^"\x60]+)?' $tangmaGoPaths
  ImportHits 'tangbao/internal/tangma(?:/[^"\x60]+)?' $acpHostGoPaths
)
Report "tangma and acphost import boundary" ($runtimeImports.Count -eq 0) $runtimeImports

# 16. Tools stay independent of the ACP host and the retired engine package.
$toolPaths = @($goFiles.FullName | Where-Object { (RepoPath $_) -like 'internal/tools/*' })
$toolImports = @(ImportHits 'tangbao/(?:engine|internal/acphost)(?:/[^"\x60]+)?' $toolPaths)
Report "tools import boundary" ($toolImports.Count -eq 0) $toolImports

# 17. Legacy chat package is retired and must not exist or be imported anywhere.
$legacyDir = Join-Path $root 'internal/legacychat'
$legacyExists = Test-Path -LiteralPath $legacyDir
$legacyImports = @(ImportHits 'tangbao/internal/legacychat(?:/[^"\x60]+)?' @($goFiles.FullName))
Report "legacychat retired" ((-not $legacyExists) -and $legacyImports.Count -eq 0) @(
  $(if ($legacyExists) { 'internal/legacychat directory still exists' })
  $legacyImports
)

# 18. indexdb enforces single connection, required PRAGMAs, contentless FTS5, and no large BLOBs.
$indexdbDir = Join-Path $root 'internal/indexdb'
$indexdbFile = Join-Path $indexdbDir 'db.go'
$indexdbGoPaths = @($sourcePaths | Where-Object { (RepoPath $_) -like 'internal/indexdb/*' })
$outsideIndexdb = @($sourcePaths | Where-Object {
  $relative = RepoPath $_
  $relative -notlike 'internal/indexdb/*' -and $relative -notlike 'internal/codedb/*' -and $relative -notlike 'scripts/*'
})
$sqliteOutside = @(ImportHits 'modernc\.org/sqlite' $outsideIndexdb)
$singleConn = @(Hits 'SetMaxOpenConns\s*\(\s*1\s*\)' @($indexdbFile | Where-Object { Test-Path -LiteralPath $_ }))
$pragmas = @(
  @(Hits 'cache_size=-2000' @($indexdbFile | Where-Object { Test-Path -LiteralPath $_ }))
  @(Hits 'temp_store=FILE' @($indexdbFile | Where-Object { Test-Path -LiteralPath $_ }))
  @(Hits 'mmap_size=0' @($indexdbFile | Where-Object { Test-Path -LiteralPath $_ }))
)
$valueLimit = @(Hits 'octet_length\(value\)\s*<=\s*65536' @($indexdbFile | Where-Object { Test-Path -LiteralPath $_ }))
$blobColumns = @(Hits '\bBLOB\b' $indexdbGoPaths)
$contentlessFTS = @(Hits "content=''" @($indexdbFile | Where-Object { Test-Path -LiteralPath $_ }))
$indexdbOK = (Test-Path -LiteralPath $indexdbFile) -and $sqliteOutside.Count -eq 0 -and
  $singleConn.Count -eq 1 -and $pragmas.Count -eq 3 -and $valueLimit.Count -eq 1 -and
  $blobColumns.Count -eq 0 -and $contentlessFTS.Count -ge 4
Report "indexdb single connection, PRAGMA, and no-BLOB boundary" $indexdbOK @(
  $sqliteOutside
  $singleConn
  $pragmas
  $valueLimit
  $blobColumns
  $(if ($contentlessFTS.Count -lt 4) { "expected >= 4 contentless FTS5 tables, found $($contentlessFTS.Count)" })
)

# 19. Memory owns Markdown/journal mutations; runtimes meet only in host assembly and native presentation.
$outsideMemory = @($sourcePaths | Where-Object {
  $relative = RepoPath $_
  $relative -notlike 'internal/memory/*' -and $relative -notlike 'scripts/*'
})
$memoryFileWrites = @(Hits '(?:USER\.md|MEMORY\.md).*WriteFile|WriteFile.*(?:USER\.md|MEMORY\.md)' $outsideMemory)
$acphostOutsideRoot = @($sourcePaths | Where-Object {
  $relative = RepoPath $_
  $relative.Contains('/') -and $relative -notmatch '^(?:adapters/nativeui|internal/acphost|scripts)/'
})
$acphostCrossImports = @(ImportHits 'tangbao/internal/acphost(?:/[^"\x60]+)?' $acphostOutsideRoot)
$tangmaOutsideRoot = @($sourcePaths | Where-Object {
  $relative = RepoPath $_
  $relative.Contains('/') -and $relative -notmatch '^(?:adapters/nativeui|internal/tangma|scripts)/'
})
$tangmaCrossImports = @(ImportHits 'tangbao/internal/tangma(?:/[^"\x60]+)?' $tangmaOutsideRoot)
Report "memory source and tangma/acphost package boundary" ($memoryFileWrites.Count -eq 0 -and $acphostCrossImports.Count -eq 0 -and $tangmaCrossImports.Count -eq 0) @(
  $memoryFileWrites
  $acphostCrossImports
  $tangmaCrossImports
)

Write-Host ""
if ($failures -gt 0) {
  Write-Host "$failures contract check(s) failed."
  exit 1
}
Write-Host "All contract checks passed."
exit 0
