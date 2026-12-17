# Installs logon-triggered scheduled tasks for the opencode-go-analysis
# dashboard on 127.0.0.1:18080:
#   1. OpencodeGoAnalysisAutostart  - at logon (20s delay) and workstation
#                                     unlock; runs autostart\launch-18080.ps1
#   2. OpencodeGoAnalysisWatchdog   - every 5 min + logon; restarts #1 when
#                                     http://127.0.0.1:18080/api/meta is down
# Both tasks launch inbox Windows PowerShell 5.1 through scripts\run-hidden.vbs
# (wscript.exe //B //Nologo, style-0 child) so Task Scheduler never flashes a
# console window; the exe is built with -H=windowsgui. The exe is rebuilt on every start.
#
# Re-run any time; it is idempotent. Undo with uninstall.cmd.
# -SwitchNow: stop the old instance and start through the new task right away.
#
# ASCII-only: Windows PowerShell 5.1 reads UTF-8 without BOM as ANSI.

param([switch]$SwitchNow)

$ErrorActionPreference = 'Stop'
$root = $PSScriptRoot
$logPath = Join-Path $root 'install.log'
$port = 18080
$taskAutostart = 'OpencodeGoAnalysisAutostart'
$taskWatchdog = 'OpencodeGoAnalysisWatchdog'

function Resolve-ShellExe {
  return (Join-Path $env:SystemRoot 'System32\WindowsPowerShell\v1.0\powershell.exe')
}
$shellExe = Resolve-ShellExe
$wscriptExe = Join-Path $env:SystemRoot 'System32\wscript.exe'
$repoRoot = Split-Path -Parent $root
$hiddenVbs = Join-Path $repoRoot 'scripts\run-hidden.vbs'
if (-not (Test-Path -LiteralPath $hiddenVbs)) { throw ("missing hidden launcher: " + $hiddenVbs) }

function New-HiddenAction([string]$psArgs, [string]$workDir) {
  return New-ScheduledTaskAction -Execute $wscriptExe `
    -Argument ('//B //Nologo "{0}" "{1}" {2}' -f $hiddenVbs, $shellExe, $psArgs) -WorkingDirectory $workDir
}

function Test-Admin {
  return ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
}

function Log([string]$msg) {
  $line = '{0} {1}' -f (Get-Date -Format 'yyyy-MM-dd HH:mm:ss'), $msg
  Add-Content -Path $logPath -Value $line -Encoding UTF8
  Write-Host $line
}

function Test-Port([int]$p) {
  try {
    $c = New-Object Net.Sockets.TcpClient
    $c.Connect('127.0.0.1', $p)
    $c.Close()
    return $true
  } catch {
    return $false
  }
}

function Invoke-Elevated {
  $psArgs = @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', ('"{0}"' -f $PSCommandPath))
  if ($SwitchNow) { $psArgs += '-SwitchNow' }
  Start-Process -FilePath $shellExe -Verb RunAs -ArgumentList $psArgs
}

function Stop-OldServer {
  Get-CimInstance Win32_Process -Filter "Name='server.exe' OR Name='go.exe' OR Name='opencode-server.exe'" -ErrorAction SilentlyContinue |
    Where-Object { $_.Name -eq 'opencode-server.exe' -or $_.CommandLine -match 'cmd[/\\]server' -or $_.CommandLine -match 'go-build' } |
    ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }
  Get-NetTCPConnection -LocalPort $port -State Listen -ErrorAction SilentlyContinue |
    Select-Object -ExpandProperty OwningProcess -Unique |
    Where-Object { $_ -and $_ -ne $PID } |
    ForEach-Object { Stop-Process -Id $_ -Force -ErrorAction SilentlyContinue }
}

Set-Content -Path $logPath -Value ('=== run {0} ===' -f (Get-Date -Format 'yyyy-MM-dd HH:mm:ss')) -Encoding UTF8

$user = '{0}\{1}' -f $env:USERDOMAIN, $env:USERNAME
Log "user=$user shell=$shellExe admin=$(Test-Admin)"

# ---- task plumbing ---------------------------------------------------------

$principal = New-ScheduledTaskPrincipal -UserId $user -LogonType Interactive -RunLevel Limited
$settings = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries `
  -DontStopOnIdleEnd -StartWhenAvailable -MultipleInstances IgnoreNew -RestartCount 3 -RestartInterval (New-TimeSpan -Minutes 1)
try { $settings.ExecutionTimeLimit = 'PT0S' } catch { Log "WARN could not clear ExecutionTimeLimit: $($_.Exception.Message)" }

function New-LogonTrigger([int]$delaySec) {
  $t = New-ScheduledTaskTrigger -AtLogOn -User $user
  # Delay must be ISO-8601 ("PT20S") or Task Scheduler rejects it.
  $t.Delay = 'PT{0}S' -f $delaySec
  return $t
}

# Fires when the session is unlocked (after sleep/resume or Ctrl+Alt+Del).
function New-UnlockTrigger {
  $cls = Get-CimClass -ClassName MSFT_TaskSessionStateChangeTrigger -Namespace Root/Microsoft/Windows/TaskScheduler
  $t = New-CimInstance -CimClass $cls -ClientOnly -Property @{
    Enabled     = $true
    StateChange = 8   # TASK_SESSION_UNLOCK
    UserId      = $user
  }
  return $t
}

function New-WatchdogTrigger {
  # Every 5 minutes starting a minute after registration. StartWhenAvailable
  # makes a slot missed during sleep/shutdown run as soon as possible.
  return New-ScheduledTaskTrigger -Once -At ((Get-Date).AddMinutes(1)) `
    -RepetitionInterval (New-TimeSpan -Minutes 5) `
    -RepetitionDuration (New-TimeSpan -Days 3650)
}

function Install-Task([string]$name, [string]$desc, $action, [int]$delaySec, [object[]]$extraTriggers = @()) {
  Log ("registering {0} (delay {1}s, extraTriggers {2}) ..." -f $name, $delaySec, $extraTriggers.Count)
  $triggers = @(
    New-LogonTrigger $delaySec
    $extraTriggers
  )
  Register-ScheduledTask -TaskName $name -Description $desc -Trigger $triggers `
    -Action $action -Principal $principal -Settings $settings -Force | Out-Null
  $t = Get-ScheduledTask -TaskName $name
  Log ("task {0}: state={1} triggers={2} runAs={3} cmd={4}" -f $t.TaskName, $t.State, $t.Triggers.Count, $t.Principal.UserId, $t.Actions[0].Execute)
}

$launch = Join-Path $root 'launch-18080.ps1'
$watch = Join-Path $root 'watchdog-18080.ps1'
$autostartAction = New-HiddenAction ('-NoProfile -ExecutionPolicy Bypass -File "{0}" -LogFile "logs\server.log"' -f $launch) $repoRoot
$watchdogAction = New-HiddenAction ('-NoProfile -ExecutionPolicy Bypass -File "{0}"' -f $watch) $repoRoot

try {
  Install-Task $taskAutostart 'opencode-go-analysis dashboard 127.0.0.1:18080' $autostartAction 20 @(New-UnlockTrigger)
  Install-Task $taskWatchdog 'restart the dashboard if it died (5 min)' $watchdogAction 60 @(New-WatchdogTrigger)
} catch {
  if (-not (Test-Admin)) {
    Log "registration denied, requesting elevation via UAC: $($_.Exception.Message)"
    Invoke-Elevated
    exit 0
  }
  throw
}

# ---- optional immediate verification ---------------------------------------

if ($SwitchNow) {
  Log '--SwitchNow: restarting the server through the new task'
  $old = Get-ScheduledTask -TaskName $taskAutostart -ErrorAction SilentlyContinue
  if ($old -and $old.State -eq 'Running') { Stop-ScheduledTask -TaskName $taskAutostart -ErrorAction SilentlyContinue }
  Stop-OldServer
  Start-Sleep -Seconds 2

  Start-ScheduledTask -TaskName $taskAutostart
  $deadline = (Get-Date).AddSeconds(150)
  $up = $false
  while ((Get-Date) -lt $deadline) {
    Start-Sleep -Seconds 2
    if (Test-Port $port) { $up = $true; break }
  }
  Log "after task start: $port=$up"
  if (-not $up) {
    $srvLog = Join-Path (Split-Path -Parent $root) 'logs\server.log'
    $buildLog = Join-Path (Split-Path -Parent $root) 'logs\build.log'
    if (Test-Path -LiteralPath $buildLog) { Log ('build.log: ' + ((Get-Content -LiteralPath $buildLog -Raw) -replace "`r?`n", ' | ')) }
    if (Test-Path -LiteralPath $srvLog) { Log ('server.log: ' + ((Get-Content -LiteralPath $srvLog -Tail 10) -join ' | ')) }
  }
  $i = Get-ScheduledTaskInfo -TaskName $taskAutostart
  Log ("{0}: lastResult={1} lastRun={2}" -f $taskAutostart, $i.LastTaskResult, $i.LastRunTime)

  Log '--SwitchNow: running the watchdog once as a smoke test'
  Start-ScheduledTask -TaskName $taskWatchdog
  Start-Sleep -Seconds 3
  Log ("watchdog state={0}" -f (Get-ScheduledTask -TaskName $taskWatchdog).State)
}

Log 'done'
