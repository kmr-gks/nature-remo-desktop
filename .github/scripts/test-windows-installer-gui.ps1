# Drives the dialogs of the self-installing Windows exe the way a person
# would, using UI Automation. GitHub's hosted Windows runners run jobs in a
# logged-on desktop session, so MessageBoxW really shows up.
#
#   pwsh .github/scripts/test-windows-installer-gui.ps1 -Setup .\remo-panel-setup.exe -Shots shots
#
# Paths covered (the CI's other Windows job covers the -quiet ones):
#   1. double-click: no arguments -> installs -> "インストールしました" -> OK
#   2. uninstall from the installed exe, answer いいえ -> nothing removed
#   3. uninstall again, answer はい -> "アンインストールしました" -> OK -> all gone
# A screenshot is saved at each step so a failure can be seen afterwards.
param(
    [Parameter(Mandatory)] [string] $Setup,
    [string] $Shots = "shots"
)

$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName UIAutomationClient, UIAutomationTypes, System.Windows.Forms, System.Drawing

# pwsh 7's managed UI Automation has no client-side proxies for Win32
# controls, so the MessageBox text and buttons show up as plain Panes. Find
# them by window class (Static / Button) and press buttons with WM_COMMAND,
# the way the dialog itself is told a button was clicked.
Add-Type @"
using System;
using System.Runtime.InteropServices;
public static class Win32 {
    [DllImport("user32.dll")]
    public static extern bool PostMessage(IntPtr hWnd, uint msg, IntPtr wParam, IntPtr lParam);
    [DllImport("user32.dll")]
    public static extern bool IsWindow(IntPtr hWnd);
}
"@

$AE = [System.Windows.Automation.AutomationElement]
$CT = [System.Windows.Automation.ControlType]
$Scope = [System.Windows.Automation.TreeScope]

$dir = Join-Path $env:LOCALAPPDATA 'RemoPanel'
$exe = Join-Path $dir 'remo-panel.exe'
$runKey = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Run'
$uninstKey = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Uninstall\RemoPanel'
New-Item -ItemType Directory -Force -Path $Shots | Out-Null
$shot = 0

function Save-Shot([string] $name) {
    $script:shot++
    $b = [System.Windows.Forms.Screen]::PrimaryScreen.Bounds
    $bmp = New-Object System.Drawing.Bitmap $b.Width, $b.Height
    $g = [System.Drawing.Graphics]::FromImage($bmp)
    $g.CopyFromScreen($b.Location, [System.Drawing.Point]::Empty, $b.Size)
    $path = Join-Path $Shots ('{0:D2}-{1}.png' -f $script:shot, $name)
    $bmp.Save($path, [System.Drawing.Imaging.ImageFormat]::Png)
    $g.Dispose(); $bmp.Dispose()
    Write-Host "screenshot: $path"
}

# Not Start-Process -Wait: that also waits for child processes, and the
# installer leaves the server running as one.
function Start-Exe([string] $path, [string[]] $argList) {
    if ($argList) { Start-Process -FilePath $path -ArgumentList $argList -PassThru }
    else { Start-Process -FilePath $path -PassThru }
}

function Wait-Dialog($proc, [int] $timeoutSec = 60) {
    $cond = New-Object System.Windows.Automation.AndCondition(
        (New-Object System.Windows.Automation.PropertyCondition($AE::ProcessIdProperty, $proc.Id)),
        (New-Object System.Windows.Automation.PropertyCondition($AE::ControlTypeProperty, $CT::Window)))
    $deadline = (Get-Date).AddSeconds($timeoutSec)
    while ((Get-Date) -lt $deadline) {
        $w = $AE::RootElement.FindFirst($Scope::Children, $cond)
        if ($w) { return $w }
        if ($proc.HasExited) { throw "process exited ($($proc.ExitCode)) without showing a dialog" }
        Start-Sleep -Milliseconds 250
    }
    Save-Shot 'no-dialog'
    throw "no dialog from PID $($proc.Id) within $timeoutSec s"
}

# After a button press the window takes a moment to go; wait so the next
# Wait-Dialog does not find the closing one again. Asks Win32 rather than
# the element: a gone element just reads back empty instead of failing.
function Wait-Closed([IntPtr] $hwnd, [int] $timeoutSec = 10) {
    $deadline = (Get-Date).AddSeconds($timeoutSec)
    while ((Get-Date) -lt $deadline) {
        if (-not [Win32]::IsWindow($hwnd)) { return }
        Start-Sleep -Milliseconds 100
    }
    throw 'dialog did not close'
}

function Find-ByClass($w, [string] $class) {
    $w.FindAll($Scope::Descendants,
        (New-Object System.Windows.Automation.PropertyCondition($AE::ClassNameProperty, $class)))
}

function Get-DialogText($w) {
    (Find-ByClass $w 'Static' | ForEach-Object { $_.Current.Name } | Where-Object { $_ }) -join "`n"
}

# MessageBox buttons are named by the OS language (OK / Yes / はい ...), so
# match by pattern rather than exact text.
function Invoke-Button($w, [string] $pattern) {
    $buttons = Find-ByClass $w 'Button'
    $names = $buttons | ForEach-Object { $_.Current.Name }
    $b = $buttons | Where-Object { ($_.Current.Name -replace '&', '') -match $pattern } | Select-Object -First 1
    if (-not $b) { throw "no button matching '$pattern' (buttons: $($names -join ', '))" }
    # AutomationId of a Win32 control is its control ID (IDOK, IDYES, ...).
    $id = [int] $b.Current.AutomationId
    $name = $b.Current.Name
    $hwnd = [IntPtr] $w.Current.NativeWindowHandle
    if (-not [Win32]::PostMessage($hwnd, 0x0111, [IntPtr] $id, [IntPtr]::Zero)) { throw 'PostMessage failed' } # WM_COMMAND
    Write-Host "pressed '$name' (id $id)"
    Wait-Closed $hwnd
}

# Lists everything inside the dialog, for when the expected text is missing.
function Show-Tree($w) {
    $w.FindAll($Scope::Descendants, [System.Windows.Automation.Condition]::TrueCondition) | ForEach-Object {
        Write-Host ("  {0} class={1} id={2} name='{3}'" -f $_.Current.ControlType.ProgrammaticName,
            $_.Current.ClassName, $_.Current.AutomationId, $_.Current.Name)
    }
}

function Assert-Dialog($w, [string] $title, [string] $needle) {
    $t = $w.Current.Name
    # The window can be found before its controls exist; give them a moment.
    $deadline = (Get-Date).AddSeconds(10)
    do {
        $body = Get-DialogText $w
        if ($body -like "*$needle*") { break }
        Start-Sleep -Milliseconds 250
    } while ((Get-Date) -lt $deadline)
    Write-Host "dialog [$t]: $($body -replace "`n", ' / ')"
    if ($body -notlike "*$needle*") { Show-Tree $w }
    if ($t -ne $title) { throw "dialog title '$t', expected '$title'" }
    if ($body -notlike "*$needle*") { throw "dialog text lacks '$needle': $body" }
}

function Wait-Exit($proc, [int] $timeoutSec = 30) {
    if (-not $proc.WaitForExit($timeoutSec * 1000)) { throw "PID $($proc.Id) did not exit" }
    if ($proc.ExitCode -ne 0) { throw "PID $($proc.Id) exited $($proc.ExitCode)" }
}

function Test-Up {
    for ($i = 0; $i -lt 40; $i++) {
        try { Invoke-WebRequest http://127.0.0.1:8080/ -UseBasicParsing -TimeoutSec 2 | Out-Null; return $true }
        catch { Start-Sleep -Milliseconds 250 }
    }
    return $false
}

function Assert-Installed {
    if (-not (Test-Path $exe)) { throw "$exe missing" }
    if (-not ((Get-ItemProperty $runKey).PSObject.Properties.Name -contains 'RemoPanel')) { throw 'Run entry missing' }
    if (-not (Test-Path $uninstKey)) { throw 'uninstall entry missing' }
    if (-not (Test-Up)) { throw 'panel is not answering' }
}

try {
    # --- 1. double-click ----------------------------------------------------
    $p = Start-Exe $Setup @()
    $w = Wait-Dialog $p
    Save-Shot 'install-done'
    Assert-Dialog $w 'Remo Panel' 'インストールしました'
    Invoke-Button $w '^(OK)$'
    Wait-Exit $p
    Assert-Installed
    # The installer opens the panel in the default browser after OK.
    Start-Sleep -Seconds 3
    Save-Shot 'browser'
    Get-Process msedge, rundll32 -ErrorAction SilentlyContinue | Stop-Process -Force -ErrorAction SilentlyContinue

    # --- 2. uninstall, answer No --------------------------------------------
    $p = Start-Exe $exe @('-uninstall')
    $w = Wait-Dialog $p
    Save-Shot 'uninstall-confirm-no'
    Assert-Dialog $w 'Remo Panel のアンインストール' 'アンインストールしますか'
    Invoke-Button $w '^(No|いいえ)'
    Wait-Exit $p
    Assert-Installed
    Write-Host 'answered No: still installed'

    # --- 3. uninstall, answer Yes -------------------------------------------
    $p = Start-Exe $exe @('-uninstall')
    $w = Wait-Dialog $p
    Save-Shot 'uninstall-confirm-yes'
    Invoke-Button $w '^(Yes|はい)'
    $w = Wait-Dialog $p
    Save-Shot 'uninstall-done'
    Assert-Dialog $w 'Remo Panel' 'アンインストールしました'
    Invoke-Button $w '^(OK)$'
    Wait-Exit $p
    Start-Sleep -Seconds 5   # the folder goes once the exe has exited
    if (Test-Path $dir) { throw "$dir still exists" }
    if ((Get-ItemProperty $runKey).PSObject.Properties.Name -contains 'RemoPanel') { throw 'Run entry left behind' }
    if (Test-Path $uninstKey) { throw 'uninstall entry left behind' }
    if (Get-Process remo-panel -ErrorAction SilentlyContinue) { throw 'still running' }
    Save-Shot 'after-uninstall'
    Write-Host 'Windows installer dialogs OK'
}
catch {
    Save-Shot 'failure'
    throw
}
