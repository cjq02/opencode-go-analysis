# Undoes install.ps1: removes the two scheduled tasks and stops any leftover
# opencode-server.exe. Logs are left in place. No admin needed unless task
# removal is denied (then it re-runs itself elevated via UAC).
# ASCII-only: Windows PowerShell 5.1 reads UTF-8 without BOM as ANSI.

$ErrorActionPreference = 'Stop'
$root = $PSScriptRoot
$logPath = Join-Path $root 'uninstall.log'

function Log([string]$msg) {
  $line = '{0} {1}' -f (Get-Date -Format 'yyyy-MM-dd HH:mm:ss'), $msg
  Add-Content -Path $logPath -Value $line -Encoding UTF8
  Write-Host $line
}

function Test-Admin {
  return ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
}

Set-Content -Path $logPath -Value ('=== run {0} ===' -f (Get-Date -Format 'yyyy-MM-dd HH:mm:ss')) -Encoding UTF8

try {
  foreach ($n in 'OpencodeGoAnalysisAutostart', 'OpencodeGoAnalysisWatchdog') {
    $t = Get-ScheduledTask -TaskName $n -ErrorAction SilentlyContinue
    if ($t) {
      if ($t.State -eq 'Running') { Stop-ScheduledTask -TaskName $n -ErrorAction SilentlyContinue }
      Unregister-ScheduledTask -TaskName $n -Confirm:$false
      Log "removed task: $n"
    } else {
      Log "not present (ok): $n"
    }
  }
} catch {
  if (-not (Test-Admin)) {
    Log "unregister denied, requesting elevation via UAC: $($_.Exception.Message)"
    Start-Process -FilePath (Join-Path $env:SystemRoot 'System32\WindowsPowerShell\v1.0\powershell.exe') `
      -Verb RunAs -ArgumentList @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', ('"{0}"' -f $PSCommandPath))
    exit 0
  }
  throw
}

Get-CimInstance Win32_Process -Filter "Name='opencode-server.exe'" -ErrorAction SilentlyContinue |
  ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }
Log 'done (left logs and bin\opencode-server.exe in place)'
