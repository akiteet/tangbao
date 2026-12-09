# Lists the members of the built NSIS installer and asserts that the packaged
# app executable and the bundled tangma sidecar are inside it.
#
# Usage:
#   powershell -NoProfile -ExecutionPolicy Bypass -File scripts/inspect-installer.ps1
#   powershell -NoProfile -ExecutionPolicy Bypass -File scripts/inspect-installer.ps1 -Installer <path> [-Lister <path>]
#
# The listing comes from an installed archive tool, not from the build tree:
# 7-Zip (7z/7zr/7za) reads NSIS archives and prints the member paths, innounp
# reads Inno Setup archives. The compiler (makensis) cannot list anything, so it
# is not a candidate. When no lister is available the script falls back to
# string evidence extracted from the raw file and from the LZMA-compressed NSIS
# header; that evidence is weaker (see the "limit:" line it prints).
#
# Exit codes: 0 every required member was found, 1 at least one was missing,
# 2 evidence was inconclusive. The check is path evidence only: it does not
# compare file payloads and does not prove the installer runs.
param(
    [string]$Installer,
    [string]$Lister
)

$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8

$repo = Split-Path -Parent $PSScriptRoot
if (-not $Installer) {
    $Installer = Join-Path (Join-Path (Join-Path $repo 'build') 'windows-amd64') 'tangbao-setup-0.1.0-amd64.exe'
}
if (-not (Test-Path -LiteralPath $Installer -PathType Leaf)) {
    throw "installer not found: $Installer"
}
$Installer = (Resolve-Path -LiteralPath $Installer).Path

# The app executable is named with CJK characters; build it from code points so
# this file stays readable in every console code page.
$appExe = ([string][char]0x7CD6) + [char]0x5305 + '.exe'

# Member paths are compared with forward slashes on every host.
function ConvertTo-MemberPath([string]$path) {
    return ($path -replace '\\', '/')
}

# Counts case-insensitive occurrences without a regex over a multi-megabyte
# decoded string.
function Count-Text([string]$text, [string]$needle) {
    $count = 0
    $at = 0
    while (($at = $text.IndexOf($needle, $at, [StringComparison]::OrdinalIgnoreCase)) -ge 0) {
        $count++
        $at += $needle.Length
    }
    return $count
}

function Get-Sha256([string]$path) {
    $stream = [IO.File]::OpenRead($path)
    try {
        $sha = [Security.Cryptography.SHA256]::Create()
        try {
            return ([BitConverter]::ToString($sha.ComputeHash($stream)) -replace '-', '')
        } finally { $sha.Dispose() }
    } finally { $stream.Dispose() }
}

function Find-Lister([string]$Explicit) {
    if ($Explicit) {
        if (-not (Test-Path -LiteralPath $Explicit -PathType Leaf)) {
            throw "lister not found: $Explicit"
        }
        $name = [IO.Path]::GetFileName($Explicit)
        $kind = if ($name -match '(?i)^innounp') { 'innounp' } else { '7z' }
        return @{ Path = (Resolve-Path -LiteralPath $Explicit).Path; Kind = $kind }
    }
    $names = @('7z.exe', '7zr.exe', '7za.exe', 'innounp.exe')
    foreach ($name in $names) {
        $cmd = Get-Command $name -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
        if ($cmd) {
            $kind = if ($name -match '(?i)^innounp') { 'innounp' } else { '7z' }
            return @{ Path = $cmd.Source; Kind = $kind }
        }
    }
    $dirs = @(
        (Join-Path $env:ProgramFiles '7-Zip'),
        $(if (${env:ProgramFiles(x86)}) { Join-Path ${env:ProgramFiles(x86)} '7-Zip' }),
        (Join-Path $env:LOCALAPPDATA 'Programs\7-Zip'),
        (Join-Path $env:ProgramData 'chocolatey\bin'),
        (Join-Path $env:USERPROFILE 'scoop\shims'),
        (Join-Path $env:ProgramFiles 'innounp')
    )
    foreach ($dir in $dirs) {
        if (-not $dir) { continue }
        foreach ($name in $names) {
            $candidate = Join-Path $dir $name
            if (Test-Path -LiteralPath $candidate -PathType Leaf) {
                $kind = if ($name -match '(?i)^innounp') { 'innounp' } else { '7z' }
                return @{ Path = $candidate; Kind = $kind }
            }
        }
    }
    return $null
}

function Invoke-Quiet([string]$tool, [string[]]$arguments) {
    # 7-Zip writes errors to stderr; with ErrorActionPreference Stop that would
    # become a terminating NativeCommandError without the text, so capture it.
    $previous = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    try {
        return @(& $tool @arguments 2>&1 | ForEach-Object { [string]$_ })
    } finally {
        $ErrorActionPreference = $previous
    }
}

function Get-Listing7z([string]$tool, [string]$file) {
    $lines = Invoke-Quiet $tool @('l', '-slt', '-sccUTF-8', $file)
    $code = $LASTEXITCODE
    if ($code -ne 0 -or -not ($lines -match '^Path = ')) {
        $errorText = (@($lines | Where-Object { $_ -match 'ERROR:' }) | Select-Object -First 1) -join ' '
        if (-not $errorText) { $errorText = ($lines | Select-Object -Last 2) -join ' ' }
        throw "7-Zip could not list the file as an archive (exit $code): $errorText"
    }
    $archiveType = ''
    $members = New-Object System.Collections.Generic.List[string]
    $sizes = @{}
    $inMembers = $false
    $current = $null
    foreach ($line in $lines) {
        $text = [string]$line
        if ($text -match '^-{3,}$') { $inMembers = $true; continue }
        if (-not $inMembers) {
            if ($text -match '^Type = (.+)$') { $archiveType = $Matches[1].Trim() }
            continue
        }
        if ($text -match '^Path = (.*)$') {
            $current = ConvertTo-MemberPath $Matches[1].TrimEnd()
            $members.Add($current)
            continue
        }
        if ($current -and $text -match '^Size = (\d+)$') {
            $sizes[$current] = [long]$Matches[1]
            continue
        }
        if ($text -eq '') { $current = $null }
    }
    return @{ Kind = '7z'; ArchiveType = $archiveType; Members = $members; Sizes = $sizes }
}

function Get-ListingInnounp([string]$tool, [string]$file) {
    $lines = Invoke-Quiet $tool @('-l', $file)
    $code = $LASTEXITCODE
    if ($code -ne 0) {
        $tail = ($lines | Select-Object -Last 3) -join ' '
        throw "innounp could not list the installer (exit $code): $tail"
    }
    $members = New-Object System.Collections.Generic.List[string]
    $sizes = @{}
    foreach ($line in $lines) {
        $text = [string]$line
        # Rows look like: "  1234 2026-11-05 19:51:50  file\name.ext"
        if ($text -match '^\s*(\d+)\s+\d{4}-\d{2}-\d{2}\s+\d{2}:\d{2}(?::\d{2})?\s+(.+?)\s*$') {
            $member = ConvertTo-MemberPath $Matches[2]
            $members.Add($member)
            $sizes[$member] = [long]$Matches[1]
        }
    }
    return @{ Kind = 'innounp'; ArchiveType = 'Inno Setup'; Members = $members; Sizes = $sizes }
}

# Returns the LZMA-compressed NSIS header expanded to bytes, or $null with a
# reason. PowerShell has no LZMA decoder, so this uses an existing Python.
function Get-NsisHeaderText([string]$file, [byte[]]$bytes) {
    # The first NSIS header starts right after the 4-byte flag word and the
    # 4-byte 0xDEADBEEF marker, then carries "NullsoftInst" and the header size.
    $marker = [byte[]](0x4E, 0x75, 0x6C, 0x6C, 0x73, 0x6F, 0x66, 0x74, 0x49, 0x6E, 0x73, 0x74)
    $sig = -1
    $limit = [Math]::Min(1048576, $bytes.Length - 12)
    for ($i = 4; $i -lt $limit; $i++) {
        if ($bytes[$i] -ne 0x4E) { continue }
        $same = $true
        for ($j = 0; $j -lt $marker.Length; $j++) {
            if ($bytes[$i + $j] -ne $marker[$j]) { $same = $false; break }
        }
        # 0xDEADBEEF is stored little-endian, so the bytes read EF BE AD DE.
        if ($same -and $bytes[$i - 4] -eq 0xEF -and $bytes[$i - 3] -eq 0xBE -and
            $bytes[$i - 2] -eq 0xAD -and $bytes[$i - 1] -eq 0xDE) {
            $sig = $i
            break
        }
    }
    if ($sig -lt 8) { return @{ Ok = $false; Reason = 'no NSIS signature found' } }
    $base = $sig - 8
    $headerSize = [BitConverter]::ToUInt32($bytes, $base + 20)
    if ($headerSize -le 0 -or ($base + 33 + $headerSize) -gt $bytes.Length) {
        return @{ Ok = $false; Reason = 'NSIS header size is out of range' }
    }
    $python = Get-Command python, python3 -CommandType Application -ErrorAction SilentlyContinue |
        Where-Object { $_.Source -notmatch 'WindowsApps' } | Select-Object -First 1
    if (-not $python) {
        return @{ Ok = $false; Reason = 'no Python available to decode the LZMA header' }
    }
    $script = @'
import lzma, struct, sys
src, dst = sys.argv[1], sys.argv[2]
d = open(src, 'rb').read()
base = d.find(b'NullsoftInst') - 8
size = struct.unpack_from('<I', d, base + 20)[0]
p = d[base + 28:base + 33]
pb = p[0]
lc, rest = pb % 9, pb // 9
lp, pr = rest % 5, rest // 5
ds = struct.unpack_from('<I', p, 1)[0]
f = [{'id': lzma.FILTER_LZMA1, 'dict_size': ds, 'lc': lc, 'lp': lp, 'pb': pr}]
out = lzma.LZMADecompressor(format=lzma.FORMAT_RAW, filters=f).decompress(d[base + 33:base + 33 + size - 5])
open(dst, 'wb').write(out)
'@
    $tmp = Join-Path ([IO.Path]::GetTempPath()) ([IO.Path]::GetRandomFileName())
    $scriptPath = Join-Path ([IO.Path]::GetTempPath()) ([IO.Path]::GetRandomFileName() + '.py')
    try {
        [IO.File]::WriteAllText($scriptPath, $script)
        $output = & $python.Source $scriptPath $file $tmp 2>&1
        if ($LASTEXITCODE -ne 0 -or -not (Test-Path -LiteralPath $tmp)) {
            return @{ Ok = $false; Reason = ("Python could not decode the header (exit {0}): {1}" -f $LASTEXITCODE, ($output | Out-String).Trim()) }
        }
        $expanded = [IO.File]::ReadAllBytes($tmp)
        return @{ Ok = $true; Bytes = $expanded; Decoder = $python.Source }
    } catch {
        return @{ Ok = $false; Reason = $_.Exception.Message }
    } finally {
        Remove-Item -LiteralPath $tmp, $scriptPath -Force -ErrorAction SilentlyContinue
    }
}

$file = Get-Item -LiteralPath $Installer
Write-Output ("installer: " + (ConvertTo-MemberPath $Installer))
Write-Output ("size: {0} bytes" -f $file.Length)
Write-Output ("sha256: {0}" -f (Get-Sha256 $Installer))

$required = @(
    @{ Path = 'tangma'; Kind = 'directory'; Label = 'bundled sidecar directory' },
    @{ Path = 'tangma/main.js'; Kind = 'file'; Label = 'sidecar entry script' },
    @{ Path = 'tangma/package.json'; Kind = 'file'; Label = 'sidecar manifest' },
    @{ Path = (ConvertTo-MemberPath $appExe); Kind = 'file'; Label = 'application executable' }
)

$tool = Find-Lister $Lister
$listing = $null
if ($tool) {
    Write-Output ("lister: {0} ({1})" -f $tool.Path, $tool.Kind)
    try {
        $listing = if ($tool.Kind -eq 'innounp') { Get-ListingInnounp $tool.Path $Installer } else { Get-Listing7z $tool.Path $Installer }
    } catch {
        Write-Output ("lister error: " + $_.Exception.Message)
    }
}

$failures = 0
if ($listing -and $listing.Members.Count -gt 0) {
    $members = @($listing.Members)
    Write-Output ("archive type: {0}" -f $listing.ArchiveType)
    Write-Output ("members: {0}" -f $members.Count)
    Write-Output "evidence: archive member list printed by the lister"

    $set = New-Object 'System.Collections.Generic.HashSet[string]' ([System.StringComparer]::OrdinalIgnoreCase)
    foreach ($m in $members) { [void]$set.Add($m) }
    $dirs = New-Object 'System.Collections.Generic.HashSet[string]' ([System.StringComparer]::OrdinalIgnoreCase)
    foreach ($m in $members) {
        $slash = $m.LastIndexOf('/')
        if ($slash -gt 0) { [void]$dirs.Add($m.Substring(0, $slash)) }
    }

    foreach ($item in $required) {
        if ($item.Kind -eq 'directory') {
            if ($dirs.Contains($item.Path) -or $set.Contains($item.Path)) {
                $count = @($members | Where-Object { $_ -like ($item.Path + '/*') }).Count
                Write-Output ("present {0}: {1}, {2} entries below" -f $item.Path, $item.Label, $count)
            } else {
                $failures++
                Write-Output ("MISSING {0}: {1}" -f $item.Path, $item.Label)
            }
        } elseif ($set.Contains($item.Path)) {
            $size = $listing.Sizes[$item.Path]
            if ($null -ne $size) {
                Write-Output ("present {0}: {1}, {2} bytes" -f $item.Path, $item.Label, $size)
            } else {
                Write-Output ("present {0}: {1} (size not recorded by the lister)" -f $item.Path, $item.Label)
            }
        } else {
            $failures++
            Write-Output ("MISSING {0}: {1}" -f $item.Path, $item.Label)
        }
    }
    Write-Output ("info tangma/node_modules members: {0}" -f @($members | Where-Object { $_ -like 'tangma/node_modules/*' }).Count)
    Write-Output ("info installer runtime members: {0}" -f @($members | Where-Object { $_ -like '$PLUGINSDIR/*' }).Count)
} else {
    Write-Output "lister: none usable (looked on PATH and in Program Files, LOCALAPPDATA\Programs, chocolatey and scoop for 7z/7zr/7za/innounp)"
    $bytes = [IO.File]::ReadAllBytes($Installer)
    $header = Get-NsisHeaderText $Installer $bytes
    $sources = @()
    $sources += @{ Name = 'raw file, UTF-8'; Text = [Text.Encoding]::UTF8.GetString($bytes) }
    $sources += @{ Name = 'raw file, UTF-16LE even offset'; Text = [Text.Encoding]::Unicode.GetString($bytes) }
    if ($bytes.Length -gt 1) {
        $sources += @{ Name = 'raw file, UTF-16LE odd offset'; Text = [Text.Encoding]::Unicode.GetString($bytes, 1, $bytes.Length - 1) }
    }
    if ($header.Ok) {
        Write-Output ("evidence: NSIS header decompressed from LZMA with {0}, {1} bytes" -f $header.Decoder, $header.Bytes.Length)
        $sources += @{ Name = 'NSIS header, UTF-16LE even offset'; Text = [Text.Encoding]::Unicode.GetString($header.Bytes) }
        $sources += @{ Name = 'NSIS header, UTF-8'; Text = [Text.Encoding]::UTF8.GetString($header.Bytes) }
        if ($header.Bytes.Length -gt 1) {
            $sources += @{ Name = 'NSIS header, UTF-16LE odd offset'; Text = [Text.Encoding]::Unicode.GetString($header.Bytes, 1, $header.Bytes.Length - 1) }
        }
    } else {
        Write-Output ("evidence: raw string scan only ({0})" -f $header.Reason)
    }
    Write-Output "evidence kind: content strings, not an archive member list"
    Write-Output "note: mygo copies the listed resource sidecar/tangma by basename, so the installer member for sidecar/tangma/main.js is tangma/main.js"

    $found = 0
    foreach ($item in $required) {
        # A compressed NSIS name table stores the directory and the file name as
        # separate strings, so the fallback needs every token of the member.
        $tokens = @($item.Path.Split('/') | Where-Object { $_ })
        $counts = @{}
        foreach ($token in $tokens) {
            $n = 0
            foreach ($source in $sources) {
                $n += (Count-Text $source.Text $token)
            }
            $counts[$token] = $n
        }
        $missing = @($tokens | Where-Object { $counts[$_] -eq 0 })
        $detail = ($tokens | ForEach-Object { "{0}={1}" -f $_, $counts[$_] }) -join ', '
        if ($missing.Count -eq 0) {
            $found++
            Write-Output ("found {0}: every token present ({1})" -f $item.Path, $detail)
        } else {
            Write-Output ("not found {0}: missing token(s) {1} ({2})" -f $item.Path, ($missing -join ', '), $detail)
        }
    }
    if ($found -eq $required.Count) {
        Write-Output "limit: string evidence only. A token match proves the name appears in the header text, not that the member is present with that exact path; no payload is compared."
    } elseif (-not $header.Ok -and $header.Reason -eq 'no NSIS signature found') {
        Write-Output "limit: the file has no NSIS signature, so it is not an NSIS installer; no packaged member can be asserted from it."
        $failures = $required.Count
    } elseif (-not $header.Ok) {
        Write-Output ("limit: the NSIS header could not be decoded ({0}), so names inside it are unobservable. This is inconclusive, not evidence of absence." -f $header.Reason)
        Write-Output "hint: install 7-Zip or run with -Lister <path to 7z.exe or innounp.exe>"
        Write-Output ("result: INCONCLUSIVE ({0} of {1} required names found)" -f $found, $required.Count)
        exit 2
    } else {
        $failures = $required.Count - $found
    }
}

if ($failures -eq 0) {
    Write-Output ("result: PASS ({0}/{0} required members present)" -f $required.Count)
    exit 0
} else {
    Write-Output ("result: FAIL ({0} of {1} required members present)" -f ($required.Count - $failures), $required.Count)
    exit 1
}
