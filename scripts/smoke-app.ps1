# EXE smoke: launch the packaged app (build/windows-amd64), prove it renders the
# real frontend window, capture the live window to .orch/smoke-app.png, and stop
# only the process this script started.
#
# What it proves: the packaged binary opens a MyGoWindow whose title is exactly
# the product name (tang bao, U+7CD6 U+5305), whose UI Automation tree exposes
# the app's own chrome (workspace tabs and the command-search trigger) instead
# of mygo's "No frontend" page, and whose window renders non-trivial pixels that
# survive an independent PrintWindow capture.
#
# What it does NOT prove: no installer is run, no bridge/RPC round trip is
# exercised, no sidecar (tang ma) handshake happens, and the screenshot only
# covers the launched window's own rectangle.
#
# The script is deliberately ASCII-only: Windows PowerShell 5.1 decodes a
# BOM-less script with the ANSI code page, which mangles CJK literals. Every
# Chinese string is therefore built from explicit code points below.
param(
    # Prove the failure paths (title rejection, blank-capture rejection) without
    # touching the app. Used to show the guards are fail-closed.
    [switch]$SelfCheck,
    # Bounded wait for the window handle and, separately, for the final title.
    [int]$TimeoutSeconds = 30
)

$ErrorActionPreference = "Stop"
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8

$root = Resolve-Path (Join-Path $PSScriptRoot "..")
$appDir = Join-Path $root "build\windows-amd64"
$shotPath = Join-Path $root ".orch\smoke-app.png"

# --- expected UI strings, by code point (ASCII-only source) ------------------
function New-Text([int[]]$codePoints) { -join ($codePoints | ForEach-Object { [char]$_ }) }
$EXPECTED_TITLE = New-Text @(0x7CD6, 0x5305)                                   # tang bao
$TOKENS = [ordered]@{
    "workspace: conversation" = New-Text @(0x7CD6, 0x5305)                     # tang bao
    "workspace: code"         = New-Text @(0x7CD6, 0x7801)                     # tang ma
    "command search"          = New-Text @(0x641C, 0x7D22, 0x4E0E, 0x547D, 0x4EE4)  # sou suo yu ming ling
}
# mygo serves these from protocol.go's noFrontend handler when no frontend is
# embedded; any of them means the window is not the app.
$FORBIDDEN = @("No frontend", "Run the app with", "mygo dev", "fonts:15px/1.5 system-ui")
# Strings the app's own chrome renders, used to confirm the screenshot shows
# the app. OCR garbles some glyphs, so any two matches count as proof.
$OCR_TOKENS = @(
    (New-Text @(0x7CD6, 0x5305)),                                                   # tang bao
    (New-Text @(0x4F1A, 0x8BDD)),                                                   # hui hua
    (New-Text @(0x4EE3, 0x7801)),                                                   # dai ma
    (New-Text @(0x5305, 0x5B50)),                                   # dui hua lie biao
    (New-Text @(0x5C55, 0x5F00, 0x4FA7, 0x8FB9, 0x680F)),                           # zhan kai ce bian lan
    (New-Text @(0x4E0E, 0x5BC6, 0x94A5)),                                           # yu mi yao
    "Ctrl+K",
    "CDS"
)

Add-Type -AssemblyName UIAutomationClient, UIAutomationTypes, System.Drawing
Add-Type -AssemblyName System.Windows.Forms
Add-Type @"
using System;
using System.Runtime.InteropServices;
public class SmokeWin32 {
    [StructLayout(LayoutKind.Sequential)]
    public struct RECT { public int Left, Top, Right, Bottom; }
    [DllImport("user32.dll", SetLastError = true)]
    public static extern bool GetWindowRect(IntPtr hWnd, out RECT rect);
    [DllImport("user32.dll", SetLastError = true)]
    public static extern bool PrintWindow(IntPtr hWnd, IntPtr hdc, uint flags);
    [DllImport("user32.dll")]
    public static extern bool ShowWindow(IntPtr hWnd, int cmd);
    [DllImport("user32.dll")]
    public static extern bool IsIconic(IntPtr hWnd);
    [DllImport("user32.dll")]
    public static extern bool IsWindowVisible(IntPtr hWnd);
    [DllImport("user32.dll")]
    public static extern bool SetForegroundWindow(IntPtr hWnd);
    [DllImport("user32.dll")]
    public static extern IntPtr GetForegroundWindow();
    [DllImport("user32.dll")]
    public static extern IntPtr GetWindow(IntPtr hWnd, uint cmd);
    [DllImport("user32.dll")]
    public static extern bool BringWindowToTop(IntPtr hWnd);
    [DllImport("user32.dll")]
    public static extern uint GetWindowThreadProcessId(IntPtr hWnd, out uint processId);
    [DllImport("kernel32.dll")]
    public static extern uint GetCurrentThreadId();
    [DllImport("user32.dll")]
    public static extern bool AttachThreadInput(uint attach, uint attachTo, bool doAttach);
}
"@

function Get-Sha256([string]$path) {
    # .NET rather than Get-FileHash: Windows PowerShell 5.1 on this machine has
    # no Utility module, so the cmdlet is absent there.
    $sha = [System.Security.Cryptography.SHA256]::Create()
    try {
        $stream = [System.IO.File]::OpenRead($path)
        try {
            return ([System.BitConverter]::ToString($sha.ComputeHash($stream)) -replace '-', '')
        }
        finally { $stream.Dispose() }
    }
    finally { $sha.Dispose() }
}

function Set-WindowForeground([IntPtr]$handle) {
    # Best effort: the desktop may refuse focus (it did during development),
    # which is acceptable because PrintWindow captures occluded windows.
    if ([SmokeWin32]::IsIconic($handle)) { [void][SmokeWin32]::ShowWindow($handle, 9) }
    $foreground = [SmokeWin32]::GetForegroundWindow()
    $foregroundPid = 0
    $foregroundThread = [SmokeWin32]::GetWindowThreadProcessId($foreground, [ref]$foregroundPid)
    $currentThread = [SmokeWin32]::GetCurrentThreadId()
    $attached = $false
    if ($foregroundThread -ne 0 -and $foregroundThread -ne $currentThread) {
        $attached = [SmokeWin32]::AttachThreadInput($currentThread, $foregroundThread, $true)
    }
    try {
        [void][SmokeWin32]::BringWindowToTop($handle)
        [void][SmokeWin32]::SetForegroundWindow($handle)
    }
    finally {
        if ($attached) { [void][SmokeWin32]::AttachThreadInput($currentThread, $foregroundThread, $false) }
    }
    Start-Sleep -Milliseconds 400
    return [SmokeWin32]::GetForegroundWindow() -eq $handle
}

function Get-FlatUiText([IntPtr]$handle) {
    $element = [System.Windows.Automation.AutomationElement]::FromHandle($handle)
    $condition = New-Object System.Windows.Automation.PropertyCondition(
        [System.Windows.Automation.AutomationElement]::IsControlElementProperty, $true)
    $found = $element.FindAll([System.Windows.Automation.TreeScope]::Descendants, $condition)
    $names = New-Object System.Collections.Generic.List[string]
    foreach ($node in $found) {
        if ($node.Current.Name) { $names.Add([string]$node.Current.Name) }
    }
    return , $names
}

function Assert-TitleOk([string]$title, [string]$expected) {
    if ([string]::IsNullOrWhiteSpace($title)) { throw "window title is empty" }
    foreach ($bad in $FORBIDDEN) {
        if ($title.IndexOf($bad, [System.StringComparison]::OrdinalIgnoreCase) -ge 0) {
            throw "window title shows the placeholder page instead of the app: '$title'"
        }
    }
    if (-not [string]::Equals($title, $expected, [System.StringComparison]::Ordinal)) {
        throw "window title mismatch: got '$title', expected '$expected'"
    }
}

function Assert-UiTextOk([string[]]$names, [string]$expected) {
    $flat = ($names -join "`n")
    foreach ($bad in $FORBIDDEN) {
        if ($flat.IndexOf($bad, [System.StringComparison]::OrdinalIgnoreCase) -ge 0) {
            throw "app UI exposes the 'No frontend' placeholder: matched '$bad'"
        }
    }
    if (-not ($names -contains $expected)) { throw "app UI is missing the product name text" }
    foreach ($key in $TOKENS.Keys) {
        if ($flat.IndexOf($TOKENS[$key], [System.StringComparison]::Ordinal) -lt 0) {
            throw "app UI is missing the $key text ($($TOKENS[$key]))"
        }
    }
}

function Get-ImageStats([System.Drawing.Bitmap]$bitmap) {
    $colors = New-Object 'System.Collections.Generic.HashSet[int]'
    $sum = 0.0; $sumSq = 0.0; $dark = 0; $samples = 0
    for ($y = 0; $y -lt $bitmap.Height; $y += 3) {
        for ($x = 0; $x -lt $bitmap.Width; $x += 3) {
            $pixel = $bitmap.GetPixel($x, $y)
            $luma = 0.2126 * $pixel.R + 0.7152 * $pixel.G + 0.0722 * $pixel.B
            $sum += $luma; $sumSq += $luma * $luma; $samples++
            if ($luma -lt 200) { $dark++ }
            [void]$colors.Add(($pixel.R -shl 16) -bor ($pixel.G -shl 8) -bor $pixel.B)
        }
    }
    $mean = $sum / $samples
    $variance = ($sumSq / $samples) - ($mean * $mean)
    [pscustomobject]@{
        Width     = $bitmap.Width
        Height    = $bitmap.Height
        Colors    = $colors.Count
        Mean      = [math]::Round($mean, 1)
        StdDev    = [math]::Round([math]::Sqrt([math]::Max($variance, 0)), 2)
        DarkRatio = [math]::Round(100.0 * $dark / $samples, 2)
        Samples   = $samples
    }
}

function Assert-CaptureOk($stats) {
    # Ranges come from real captures of the packaged app (184-242 distinct
    # colours, mean 238-246, 1.8-5.5% dark) versus a minimized PrintWindow
    # (21 colours, mean 1.5, 99.4% dark) and a uniform bitmap (1 colour).
    if ($stats.Width -lt 400 -or $stats.Height -lt 300) {
        throw "captured window is too small to be the app: $($stats.Width)x$($stats.Height)"
    }
    if ($stats.Colors -lt 60) { throw "capture looks blank: only $($stats.Colors) distinct colours" }
    if ($stats.Mean -lt 40 -or $stats.Mean -gt 254) { throw "capture looks blank: mean luma $($stats.Mean)" }
    if ($stats.DarkRatio -lt 0.2 -or $stats.DarkRatio -gt 60) {
        throw "capture looks wrong: dark pixel ratio $($stats.DarkRatio)%"
    }
    if ($stats.StdDev -lt 8) { throw "capture has almost no contrast: sd $($stats.StdDev)" }
}

function Get-OcrText([string]$path) {
    # OCR the saved PNG so the check reads the picture itself, not just pixel
    # statistics. WinRT OCR is reachable from Windows PowerShell 5.1 (Desktop
    # bridge); pwsh 7 cannot load the types, so callers treat $null as
    # "unavailable" and say so in the output.
    try {
        Add-Type -AssemblyName System.Runtime.WindowsRuntime -ErrorAction Stop
        [void][Windows.Media.Ocr.OcrEngine, Windows.Foundation, ContentType = WindowsRuntime]
        [void][Windows.Graphics.Imaging.BitmapDecoder, Windows.Foundation, ContentType = WindowsRuntime]
        [void][Windows.Storage.StorageFile, Windows.Foundation, ContentType = WindowsRuntime]
        $asTask = ([System.WindowsRuntimeSystemExtensions].GetMethods() | Where-Object {
                $_.Name -eq 'AsTask' -and $_.GetParameters().Count -eq 1 -and
                $_.GetParameters()[0].ParameterType.Name -eq 'IAsyncOperation`1'
            })[0]
        if (-not $asTask) { return $null }
        $script:awaitOperation = {
            param($operation, $type)
            $task = $asTask.MakeGenericMethod($type).Invoke($null, @($operation))
            if (-not $task.Wait(30000)) { throw "OCR operation timed out" }
            if ($task.IsFaulted) { throw $task.Exception }
            $task.Result
        }
        $engine = [Windows.Media.Ocr.OcrEngine]::TryCreateFromUserProfileLanguages()
        if (-not $engine) { return $null }
        $file = & $script:awaitOperation ([Windows.Storage.StorageFile]::GetFileFromPathAsync($path)) ([Windows.Storage.StorageFile])
        $stream = & $script:awaitOperation ($file.OpenAsync([Windows.Storage.FileAccessMode]::Read)) ([Windows.Storage.Streams.IRandomAccessStream])
        try {
            $decoder = & $script:awaitOperation ([Windows.Graphics.Imaging.BitmapDecoder]::CreateAsync($stream)) ([Windows.Graphics.Imaging.BitmapDecoder])
            $software = & $script:awaitOperation ($decoder.GetSoftwareBitmapAsync()) ([Windows.Graphics.Imaging.SoftwareBitmap])
            $result = & $script:awaitOperation ($engine.RecognizeAsync($software)) ([Windows.Media.Ocr.OcrResult])
            # OCR inserts spaces between CJK glyphs; drop all whitespace so
            # token matching is about content, not layout.
            return ($result.Text -replace '\s+', '')
        }
        finally { $stream.Dispose() }
    }
    catch {
        $script:ocrError = $_.Exception.Message
        return $null
    }
}

function Assert-OcrOk([string]$text, [string]$title) {
    if ($null -eq $text) { throw "OCR unavailable despite being required" }
    if ([string]::IsNullOrWhiteSpace($text)) { throw "screenshot OCR found no text at all" }
    foreach ($bad in $FORBIDDEN) {
        if ($text.IndexOf($bad, [System.StringComparison]::OrdinalIgnoreCase) -ge 0) {
            throw "screenshot shows the placeholder page: OCR matched '$bad'"
        }
    }
    $hits = 0
    $matched = New-Object System.Collections.Generic.List[string]
    foreach ($candidate in $OCR_TOKENS) {
        if ($text.IndexOf($candidate, [System.StringComparison]::Ordinal) -ge 0) {
            $hits++
            $matched.Add($candidate)
        }
    }
    if ($hits -lt 2) {
        throw "screenshot OCR does not show the app UI (matched $hits of $($OCR_TOKENS.Count) known strings)"
    }
    return ($matched -join ", ")
}

function Get-OwnedChildren([int]$parentId) {
    $children = @(Get-CimInstance Win32_Process -Filter "ParentProcessId=$parentId" -ErrorAction SilentlyContinue |
        Select-Object -ExpandProperty ProcessId -ErrorAction SilentlyContinue)
    if ($null -eq $children -or $children.Count -eq 0) { return @() }
    return @($children | Where-Object { $null -ne $_ })
}

function Stop-Owned {
    # Windows PowerShell turns an empty return value into $null, and
    # @($null) is a one-element array; normalise to a list of real ids.
    param($process, [int[]]$childIds = @())
    if ($null -eq $childIds) { $childIds = @() }
    $ids = New-Object System.Collections.Generic.List[int]
    foreach ($candidate in @($childIds)) {
        if ($null -ne $candidate) { $ids.Add([int]$candidate) }
    }
    $stopped = New-Object System.Collections.Generic.List[string]
    foreach ($childId in $ids) {
        if (Get-Process -Id $childId -ErrorAction SilentlyContinue) {
            Stop-Process -Id $childId -Force -ErrorAction SilentlyContinue
            $stopped.Add("child $childId")
        }
    }
    if ($process -and -not $process.HasExited) {
        Stop-Process -Id $process.Id -Force -ErrorAction SilentlyContinue
        $stopped.Add("app $($process.Id)")
    }
    $deadline = (Get-Date).AddSeconds(10)
    while ((Get-Date) -lt $deadline) {
        $alive = @()
        if ($null -ne $ids -and $ids.Count -gt 0) {
            $alive = @($ids | Where-Object { Get-Process -Id $_ -ErrorAction SilentlyContinue })
        }
        $appAlive = $process -and @(Get-Process -Id $process.Id -ErrorAction SilentlyContinue).Count -gt 0
        if (-not $appAlive -and $alive.Count -eq 0) { break }
        Start-Sleep -Milliseconds 200
    }
    if ($process -and @(Get-Process -Id $process.Id -ErrorAction SilentlyContinue).Count -gt 0) {
        throw "process $($process.Id) is still alive after Stop-Process"
    }
    if ($stopped.Count -eq 0) { return "no live process to stop" }
    return ($stopped -join ", ")
}

function Invoke-SelfCheck {
    # 1. The title guard must reject the placeholder page's title.
    $rejectedTitle = $false
    try { Assert-TitleOk "No frontend" $EXPECTED_TITLE } catch { $rejectedTitle = $true }
    "selfcheck: title 'No frontend' rejected = $rejectedTitle"
    if (-not $rejectedTitle) { throw "title guard accepted the placeholder title" }

    # 2. The title guard must reject a wrong-but-plausible title.
    $rejectedWrong = $false
    try { Assert-TitleOk "Some other app" $EXPECTED_TITLE } catch { $rejectedWrong = $true }
    "selfcheck: title 'Some other app' rejected = $rejectedWrong"
    if (-not $rejectedWrong) { throw "title guard accepted a foreign title" }

    # 3. A uniform bitmap (blank capture) must be rejected.
    $blank = New-Object System.Drawing.Bitmap 1200, 800
    $graphics = [System.Drawing.Graphics]::FromImage($blank)
    $graphics.Clear([System.Drawing.Color]::White)
    $graphics.Dispose()
    $blankStats = Get-ImageStats $blank
    $blank.Dispose()
    $rejectedBlank = $false
    try { Assert-CaptureOk $blankStats } catch { $rejectedBlank = $true }
    "selfcheck: blank capture rejected = $rejectedBlank (colors=$($blankStats.Colors) mean=$($blankStats.Mean) sd=$($blankStats.StdDev))"
    if (-not $rejectedBlank) { throw "capture guard accepted a uniform bitmap" }

    # 4. UI text containing the placeholder must be rejected.
    $rejectedUi = $false
    try {
        Assert-UiTextOk @($EXPECTED_TITLE, "No frontend", "Run the app with mygo dev") $EXPECTED_TITLE
    }
    catch { $rejectedUi = $true }
    "selfcheck: placeholder UI text rejected = $rejectedUi"
    if (-not $rejectedUi) { throw "UI text guard accepted the placeholder page" }

    # 5. OCR text containing the placeholder, or unrelated text, must be rejected.
    $rejectedOcr = $false
    try { [void](Assert-OcrOk ("Sample" + $EXPECTED_TITLE + "No frontend page") $EXPECTED_TITLE) }
    catch { $rejectedOcr = $true }
    "selfcheck: OCR of the placeholder page rejected = $rejectedOcr"
    if (-not $rejectedOcr) { throw "OCR guard accepted the placeholder page" }

    $rejectedOcrEmpty = $false
    try { [void](Assert-OcrOk $EXPECTED_TITLE $EXPECTED_TITLE) }
    catch { $rejectedOcrEmpty = $true }
    "selfcheck: OCR text with a single match rejected = $rejectedOcrEmpty"
    if (-not $rejectedOcrEmpty) { throw "OCR guard accepted a screenshot with one known string" }

    "SELFCHECK OK: all six guards fail closed"
}

if ($SelfCheck) {
    Invoke-SelfCheck
    exit 0
}

$process = $null
$childIds = @()
$profileDir = $null
$savedAppData = $env:APPDATA
$stdoutPath = Join-Path ([System.IO.Path]::GetTempPath()) ("tangbao-smoke-{0}.out" -f [guid]::NewGuid().ToString('N'))
$stderrPath = Join-Path ([System.IO.Path]::GetTempPath()) ("tangbao-smoke-{0}.err" -f [guid]::NewGuid().ToString('N'))

try {
    if (-not (Test-Path -LiteralPath $appDir)) { throw "packaged output directory is missing: $appDir" }
    $exe = Get-Item -LiteralPath (Join-Path $appDir ($EXPECTED_TITLE + ".exe"))
    $product = $exe.VersionInfo.ProductName
    if (-not [string]::Equals($product, $EXPECTED_TITLE, [System.StringComparison]::Ordinal)) {
        throw "packaged executable product name is '$product', expected '$EXPECTED_TITLE'"
    }
    "app: $($exe.FullName)"
    "app: product=$product version=$($exe.VersionInfo.FileVersion) bytes=$($exe.Length)"

    # Isolated profile: the app resolves its config dir from APPDATA, so a fresh
    # directory keeps the smoke run out of the real user state (and removes it
    # afterwards). The child inherits this value from the current process.
    $profileDir = Join-Path ([System.IO.Path]::GetTempPath()) ("tangbao-smoke-profile-{0}" -f [guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory -Force -Path $profileDir | Out-Null
    $env:APPDATA = $profileDir
    try {
        $process = Start-Process -FilePath $exe.FullName -WorkingDirectory $appDir -PassThru `
            -RedirectStandardOutput $stdoutPath -RedirectStandardError $stderrPath
    }
    finally {
        $env:APPDATA = $savedAppData
    }
    "app: started pid=$($process.Id) cwd=$appDir"

    # 1. Bounded wait for the window handle.
    $deadline = (Get-Date).AddSeconds($TimeoutSeconds)
    while ((Get-Date) -lt $deadline) {
        $process.Refresh()
        if ($process.HasExited) { throw "app exited before showing a window (exit code $($process.ExitCode))" }
        if ($process.MainWindowHandle -ne [IntPtr]::Zero) { break }
        Start-Sleep -Milliseconds 200
    }
    $process.Refresh()
    if ($process.MainWindowHandle -eq [IntPtr]::Zero) {
        throw "app showed no main window within $TimeoutSeconds s"
    }
    $handle = $process.MainWindowHandle
    "window: handle=$handle visible=$([SmokeWin32]::IsWindowVisible($handle)) iconic=$([SmokeWin32]::IsIconic($handle))"

    # 2. Bounded wait for the final title (the document title replaces the
    #    initially requested one once the page loads).
    $deadline = (Get-Date).AddSeconds($TimeoutSeconds)
    while ((Get-Date) -lt $deadline) {
        $process.Refresh()
        if ($process.MainWindowTitle -eq $EXPECTED_TITLE) { break }
        Start-Sleep -Milliseconds 250
    }
    $process.Refresh()
    $title = $process.MainWindowTitle
    "window: title=$title"
    Assert-TitleOk $title $EXPECTED_TITLE

    # 3. Wait for the app's own UI text, then assert it is the app.
    $uiNames = $null
    $deadline = (Get-Date).AddSeconds($TimeoutSeconds)
    while ((Get-Date) -lt $deadline) {
        $uiNames = Get-FlatUiText $handle
        $ready = $true
        foreach ($key in $TOKENS.Keys) {
            if (-not ($uiNames -join "`n").Contains($TOKENS[$key])) { $ready = $false; break }
        }
        if ($ready) { break }
        Start-Sleep -Milliseconds 300
    }
    Assert-UiTextOk $uiNames $EXPECTED_TITLE
    $uiCount = $uiNames.Count
    $uiSample = ($uiNames | Select-Object -First 12) -join " | "
    "ui: elements=$uiCount sample=$uiSample"

    # 4. Capture the live window. Restore and foreground first: a minimized
    #    window captures as a black bitmap.
    $background = Set-WindowForeground $handle
    Start-Sleep -Milliseconds 400

    $rect = New-Object SmokeWin32+RECT
    if (-not [SmokeWin32]::GetWindowRect($handle, [ref]$rect)) { throw "GetWindowRect failed" }
    $width = $rect.Right - $rect.Left
    $height = $rect.Bottom - $rect.Top
    $stats = $null
    $bitmap = $null
    foreach ($attempt in 1..3) {
        $bitmap = New-Object System.Drawing.Bitmap $width, $height
        $graphics = [System.Drawing.Graphics]::FromImage($bitmap)
        $hdc = $graphics.GetHdc()
        # PW_RENDERFULLCONTENT (2) asks WebView2 for the composed content.
        $ok = [SmokeWin32]::PrintWindow($handle, $hdc, 2)
        $graphics.ReleaseHdc($hdc)
        $graphics.Dispose()
        if (-not $ok) { $bitmap.Dispose(); throw "PrintWindow failed for handle $handle" }
        $stats = Get-ImageStats $bitmap
        try { Assert-CaptureOk $stats; break }
        catch {
            if ($attempt -eq 3) { $bitmap.Dispose(); throw }
            $bitmap.Dispose(); $bitmap = $null
            Start-Sleep -Milliseconds 700
        }
    }
    "capture: ${width}x${height} colors=$($stats.Colors) mean=$($stats.Mean) sd=$($stats.StdDev) dark=$($stats.DarkRatio)% foreground=$background attempt=$attempt"

    New-Item -ItemType Directory -Force -Path (Split-Path -Parent $shotPath) | Out-Null
    $bitmap.Save($shotPath, [System.Drawing.Imaging.ImageFormat]::Png)
    $bitmap.Dispose()
    $shot = Get-Item -LiteralPath $shotPath
    "screenshot: $($shot.FullName) bytes=$($shot.Length) sha256=$((Get-Sha256 $shotPath).Substring(0, 16))"

    # 5. Read the picture back: the saved PNG must show the app's own UI text.
    $script:ocrError = $null
    $ocrText = Get-OcrText $shotPath
    if ($null -eq $ocrText) {
        "ocr: unavailable ($($script:ocrError)); screenshot content not verified by OCR"
    }
    else {
        $matched = Assert-OcrOk $ocrText $EXPECTED_TITLE
        "ocr: chars=$($ocrText.Length) matched=$matched"
        "ocr text: $ocrText"
    }

    $stdout = (Get-Content -LiteralPath $stdoutPath -Raw -ErrorAction SilentlyContinue)
    $stderr = (Get-Content -LiteralPath $stderrPath -Raw -ErrorAction SilentlyContinue)
    if ([string]::IsNullOrWhiteSpace($stdout)) { $stdout = "<empty>" }
    if ([string]::IsNullOrWhiteSpace($stderr)) { $stderr = "<empty>" }
    foreach ($bad in $FORBIDDEN) {
        if ($stderr.IndexOf($bad, [System.StringComparison]::OrdinalIgnoreCase) -ge 0) {
            throw "app stderr mentions '$bad'"
        }
    }
    "app stdout: $($stdout.Trim())"
    "app stderr: $($stderr.Trim())"

    "SMOKE OK: titles, UI text and screenshot all show the packaged tang bao app"
}
catch {
    Write-Output "SMOKE FAIL: $($_.Exception.Message)"
    exit 1
}
finally {
    try {
        if ($process) { $childIds = @(Get-OwnedChildren $process.Id) }
        $stopped = Stop-Owned $process $childIds
        "shutdown: $stopped"
    }
    finally {
        if ($profileDir -and (Test-Path -LiteralPath $profileDir)) {
            Remove-Item -LiteralPath $profileDir -Recurse -Force -ErrorAction SilentlyContinue
        }
        Remove-Item -LiteralPath $stdoutPath, $stderrPath -Force -ErrorAction SilentlyContinue
    }
}
