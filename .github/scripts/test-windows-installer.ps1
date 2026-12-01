# Installs, reinstalls and uninstalls the self-installing Windows exe with
# -quiet (no dialogs), checking what each step leaves behind. The dialogs
# themselves are covered by test-windows-installer-gui.ps1.
#
#   pwsh .github/scripts/test-windows-installer.ps1 -Setup .\remo-panel-setup.exe
param(
    [Parameter(Mandatory)] [string] $Setup,
    [string] $Version = '0.0.0-ci'
)

$ErrorActionPreference = 'Stop'
$dir = Join-Path $env:LOCALAPPDATA 'RemoPanel'
$exe = Join-Path $dir 'remo-panel.exe'
$run = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Run'
$uninst = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Uninstall\RemoPanel'

function Invoke-Exe($path, $argList) {
    # A GUI-subsystem exe does not block the shell, so wait for it.
    # Not Start-Process -Wait: that also waits for child processes,
    # and the installer leaves the server running as one.
    $p = Start-Process -FilePath $path -ArgumentList $argList -PassThru
    if (-not $p.WaitForExit(60000)) { throw "$path $argList timed out" }
    if ($p.ExitCode -ne 0) { throw "$path $argList exited $($p.ExitCode)" }
}
function Test-Up {
    for ($i = 0; $i -lt 40; $i++) {
        try { Invoke-WebRequest http://127.0.0.1:8080/ -UseBasicParsing -TimeoutSec 2 | Out-Null; return $true } catch { Start-Sleep -Milliseconds 250 }
    }
    return $false
}

Invoke-Exe $Setup @('-install', '-quiet')
if (-not (Test-Path $exe)) { throw "not copied to $exe" }
$cmd = (Get-ItemProperty $run).RemoPanel
if ($cmd -notlike "*remo-panel.exe*-log*") { throw "Run entry: $cmd" }
if ((Get-ItemProperty $uninst).DisplayVersion -ne $Version) { throw 'uninstall entry missing' }
if (-not (Test-Up)) { throw 'panel did not come up' }

# Reinstalling replaces the running copy; exactly one may be left.
Invoke-Exe $Setup @('-install', '-quiet')
if (-not (Test-Up)) { throw 'panel did not come up after reinstall' }
$n = @(Get-Process remo-panel -ErrorAction SilentlyContinue).Count
if ($n -ne 1) { throw "$n remo-panel processes running" }

# Uninstall the way 設定 → アプリ does: through the installed exe.
Write-Host "QuietUninstallString: $((Get-ItemProperty $uninst).QuietUninstallString)"
Invoke-Exe $exe @('-uninstall', '-quiet')
Start-Sleep -Seconds 5   # the folder goes once the exe has exited
if (Test-Path $dir) { throw "$dir still exists" }
if ((Get-ItemProperty $run).PSObject.Properties.Name -contains 'RemoPanel') { throw 'Run entry left behind' }
if (Test-Path $uninst) { throw 'uninstall entry left behind' }
if (Get-Process remo-panel -ErrorAction SilentlyContinue) { throw 'still running' }
Write-Host 'Windows installer (quiet) OK'
