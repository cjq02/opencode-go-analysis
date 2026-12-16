# Launcher for the opencode-go-analysis dashboard on :18080.
# Runs under inbox Windows PowerShell 5.1 (hidden) from the scheduled task
# "OpencodeGoAnalysisAutostart". Runs the exe in the FOREGROUND
# (Start-Process -Wait) so Task Scheduler tracks the task and can restart it.
#
# Every start rebuilds bin\opencode-server.exe with -H=windowsgui (no console
# window), waits for the MySQL tunnel port from .env (waking WSL once if
# needed), rotates the previous log to *.1, and captures stderr/stdout.
# ASCII-only: Windows PowerShell 5.1 reads UTF-8 without BOM as ANSI.

param(
  [string]$LogFile = 'logs\server.log'
)

$ErrorActionPreference = 'Stop'

$work      = Split-Path -Parent $PSScriptRoot
$envFile   = Join-Path $work '.env'
$binDir    = Join-Path $work 'bin'
$exe       = Join-Path $binDir 'opencode-server.exe'
$port      = 18080
$wslDistro = 'Ubuntu-24.04'

if (-not (Test-Path -LiteralPath $envFile)) { throw "missing env file: $envFile" }
$dsnMatch = Select-String -LiteralPath $envFile -Pattern '^\s*MYSQL_DSN\s*=\s*(.+)$'
if (-not $dsnMatch) {
  throw "$envFile has no MYSQL_DSN, refusing to start"
}

$dsn = $dsnMatch.Matches[0].Groups[1].Value.Trim()
$tunnelPort = 3306
if ($dsn -match 'tcp\([^()]*:(\d+)\)') { $tunnelPort = [int]$Matches[1] }

$logPath = if ([IO.Path]::IsPathRooted($LogFile)) { $LogFile } else { Join-Path $work $LogFile }
$outPath = "$logPath.out"
$logDir  = Split-Path -Parent $logPath
if ($logDir) { New-Item -ItemType Directory -Path $logDir -Force | Out-Null }

function Resolve-Go {
  $cmd = Get-Command 'go.exe' -ErrorAction SilentlyContinue
  if ($cmd) { return $cmd.Source }
  $candidates = @(
    (Join-Path $env:ProgramFiles 'Go\bin\go.exe'),
    (Join-Path $env:LOCALAPPDATA 'Programs\go\bin\go.exe')
  )
  foreach ($c in $candidates) {
    if (Test-Path -LiteralPath $c) { return $c }
  }
  return $null
}

function Test-TcpPort([string]$hostName, [int]$tcpPort) {
  $c = New-Object Net.Sockets.TcpClient
  try {
    if ($c.ConnectAsync($hostName, $tcpPort).Wait(500) -and $c.Connected) { return $true }
    return $false
  } catch {
    return $false
  } finally {
    $c.Dispose()
  }
}

function Invoke-WslWake {
  $wsl = Join-Path $env:SystemRoot 'System32\wsl.exe'
  if (-not (Test-Path -LiteralPath $wsl)) { return }
  try {
    Start-Process -FilePath $wsl -ArgumentList @('-d', $wslDistro, '-e', 'true') -WindowStyle Hidden | Out-Null
  } catch { }
}

Set-Location $work
New-Item -ItemType Directory -Path $binDir -Force | Out-Null

$go = Resolve-Go
if (-not $go) { throw 'go.exe not found (checked PATH, Program Files\Go, LOCALAPPDATA\Programs\go)' }

$buildLog = Join-Path $logDir 'build.log'
$prevEap = $ErrorActionPreference
$ErrorActionPreference = 'Continue'
& $go build -trimpath -ldflags '-H=windowsgui' -o $exe ./cmd/server 2> $buildLog
$buildCode = $LASTEXITCODE
$ErrorActionPreference = $prevEap
if ($buildCode -ne 0) {
  $detail = ''
  if (Test-Path -LiteralPath $buildLog) { $detail = (Get-Content -LiteralPath $buildLog -Raw) }
  throw "go build failed (exit $buildCode): $detail"
}
if (-not (Test-Path -LiteralPath $exe)) { throw "missing exe after build: $exe" }

# Wait for the MySQL tunnel (on this machine ssh -L 3306 lives in WSL).
$started = Get-Date
$deadline = $started.AddSeconds(120)
$wslTried = $false
$ready = $false
while ((Get-Date) -lt $deadline) {
  if (Test-TcpPort '127.0.0.1' $tunnelPort) { $ready = $true; break }
  if (-not $wslTried -and ((Get-Date) - $started).TotalSeconds -ge 10) {
    $wslTried = $true
    Invoke-WslWake
  }
  Start-Sleep -Seconds 2
}
if (-not $ready) { throw "tunnel 127.0.0.1:$tunnelPort not listening after 120s" }

# Rotate the previous run's logs, then run the exe and wait for it.
foreach ($f in @($logPath, $outPath)) {
  if (Test-Path -LiteralPath $f) { Move-Item -LiteralPath $f -Destination "$f.1" -Force }
}
$p = Start-Process -FilePath $exe -ArgumentList @('-addr', ":$port") -WorkingDirectory $work -Wait -PassThru `
  -RedirectStandardOutput $outPath -RedirectStandardError $logPath
exit $p.ExitCode
