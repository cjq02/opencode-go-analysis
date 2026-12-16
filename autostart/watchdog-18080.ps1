# Watchdog for the opencode-go-analysis dashboard on :18080.
# Runs every 5 minutes from the "OpencodeGoAnalysisWatchdog" scheduled task.
# Rules:
#   health OK                    -> do nothing (exit 0)
#   health down, tunnel down     -> wake WSL once, wait, retry next run
#   health down, tunnel up       -> restart through the autostart task
#                                   (keeps Task Scheduler restart tracking)
# ASCII-only: Windows PowerShell 5.1 reads UTF-8 without BOM as ANSI.
$ErrorActionPreference = 'Continue'

$root      = Split-Path -Parent $PSScriptRoot
$envFile   = Join-Path $root '.env'
$log       = Join-Path $PSScriptRoot 'watchdog.log'
$taskName  = 'OpencodeGoAnalysisAutostart'
$port      = 18080
$wslDistro = 'Ubuntu-24.04'

function L($m) {
  try {
    if ((Test-Path $log) -and (Get-Item $log).Length -gt 1MB) { Move-Item $log "$log.1" -Force }
    "$(Get-Date -Format 'yyyy-MM-dd HH:mm:ss') $m" | Add-Content -Path $log -Encoding UTF8
  } catch { }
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

function Test-Health {
  try {
    $r = Invoke-WebRequest ('http://127.0.0.1:{0}/api/meta' -f $port) -UseBasicParsing -TimeoutSec 3
    return ($r.StatusCode -eq 200)
  } catch {
    return $false
  }
}

# Tunnel local port comes from the DSN in .env.
$tunnelPort = 3306
$m = Select-String -LiteralPath $envFile -Pattern '^\s*MYSQL_DSN\s*=\s*(.+)$' -ErrorAction SilentlyContinue
if ($m -and ($m.Matches[0].Groups[1].Value -match 'tcp\([^()]*:(\d+)\)')) { $tunnelPort = [int]$Matches[1] }

if (Test-Health) { exit 0 }

$tunnelUp = Test-Port $tunnelPort
L "unhealthy: health=false tunnel=$tunnelPort($tunnelUp)"

if (-not $tunnelUp) {
  $wsl = Join-Path $env:SystemRoot 'System32\wsl.exe'
  if (Test-Path -LiteralPath $wsl) {
    L "tunnel down, waking WSL $wslDistro"
    try {
      Start-Process -FilePath $wsl -ArgumentList @('-d', $wslDistro, '-e', 'true') -WindowStyle Hidden | Out-Null
    } catch { }
    Start-Sleep -Seconds 8
    $tunnelUp = Test-Port $tunnelPort
    L "after WSL wake tunnel=$tunnelPort($tunnelUp)"
  }
  if (-not $tunnelUp) { exit 0 }
}

# Do not fight with a launcher that is still building/starting the exe.
$task = Get-ScheduledTask -TaskName $taskName -ErrorAction SilentlyContinue
if ($task -and $task.State -eq 'Running') {
  $info = Get-ScheduledTaskInfo -TaskName $taskName -ErrorAction SilentlyContinue
  if ($info -and $info.LastRunTime -and ((Get-Date) - $info.LastRunTime).TotalSeconds -lt 90) {
    L 'autostart task still starting (<90s), retry next run'
    exit 0
  }
}

L "restarting via $taskName"
Stop-ScheduledTask -TaskName $taskName -ErrorAction SilentlyContinue
Start-Sleep -Seconds 1
Get-CimInstance Win32_Process -Filter "Name='opencode-server.exe'" -ErrorAction SilentlyContinue |
  ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }
Start-Sleep -Milliseconds 500
Start-ScheduledTask -TaskName $taskName
$up = $false
$deadline = (Get-Date).AddSeconds(60)
while ((Get-Date) -lt $deadline) {
  Start-Sleep -Seconds 2
  if (Test-Health) { $up = $true; break }
}
L ('restart sent, health=' + $up)
