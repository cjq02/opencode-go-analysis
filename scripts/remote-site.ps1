# Open the home dashboard through cjq.tencent (reverse SSH tunnel).
#
#   powershell -NoProfile -ExecutionPolicy Bypass -File scripts\remote-site.ps1
#   powershell -NoProfile -ExecutionPolicy Bypass -File scripts\remote-site.ps1 -Stop
#
# The home host (the only writer) adds a reverse forward to its
# %LOCALAPPDATA%\ssh-tunnels\tunnels.json:
#   "extraArgs": ["-R", "127.0.0.1:18080:127.0.0.1:18080"]
# This machine then only needs an ordinary ssh -L, no extra software and no
# public port. LocalPort defaults to 18082 because :18080 is this machine's own
# read-only dashboard and :18081 is used by clash-proc-monitor.
# ASCII-only: keep it safe for Windows PowerShell 5.1.

param(
  [int]$LocalPort = 18082,
  [string]$Alias = 'cjq.tencent',
  [switch]$Stop,
  [switch]$NoBrowser
)

$ErrorActionPreference = 'Stop'
$repo = Split-Path $PSScriptRoot -Parent
$ssh = Join-Path $env:SystemRoot 'System32\OpenSSH\ssh.exe'
if (-not (Test-Path -LiteralPath $ssh)) { $ssh = 'ssh.exe' }
$logDir = Join-Path $repo 'logs'
$logPath = Join-Path $logDir 'remote-site.log'
$remote = '127.0.0.1:18080'
$forward = "127.0.0.1:${LocalPort}:$remote"
$url = "http://127.0.0.1:$LocalPort"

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

function Get-Forwarders {
  Get-CimInstance Win32_Process -Filter "Name='ssh.exe'" -ErrorAction SilentlyContinue |
    Where-Object { $_.CommandLine -and $_.CommandLine -like "*$forward*" -and $_.CommandLine -like "*$Alias*" }
}

if ($Stop) {
  $f = @(Get-Forwarders)
  if ($f.Count -eq 0) { "no forwarder for $forward (ok)"; return }
  foreach ($p in $f) {
    Stop-Process -Id $p.ProcessId -Force -ErrorAction SilentlyContinue
    "stopped ssh pid $($p.ProcessId)"
  }
  return
}

if (-not (Test-Port $LocalPort)) {
  New-Item -ItemType Directory -Path $logDir -Force | Out-Null
  Start-Process -FilePath $ssh -WindowStyle Hidden -RedirectStandardOutput "$logPath.out" -RedirectStandardError $logPath -ArgumentList @(
    '-N', '-o', 'BatchMode=yes', '-o', 'ExitOnForwardFailure=yes',
    '-o', 'ServerAliveInterval=30', '-o', 'ServerAliveCountMax=3',
    '-L', $forward, $Alias
  ) | Out-Null
  $deadline = (Get-Date).AddSeconds(20)
  while ((Get-Date) -lt $deadline -and -not (Test-Port $LocalPort)) { Start-Sleep -Milliseconds 500 }
} elseif (@(Get-Forwarders).Count -eq 0) {
  throw "local port $LocalPort is already in use by another process; pass -LocalPort <free port>"
}

if (-not (Test-Port $LocalPort)) {
  if (Test-Path -LiteralPath $logPath) { Get-Content -LiteralPath $logPath -Tail 10 | Write-Host }
  throw "remote dashboard not reachable on 127.0.0.1:$LocalPort (is the home host running?)"
}

$ok = $false
try {
  $r = Invoke-WebRequest "$url/api/meta" -UseBasicParsing -TimeoutSec 5
  $ok = ($r.StatusCode -eq 200)
} catch { }
if (-not $ok) {
  "warning: local tunnel is up, but $url/api/meta did not answer."
  "check that the home host dashboard runs and its ssh-tunnels has -R $remote."
}
"remote dashboard: $url"
if (-not $NoBrowser) { Start-Process $url }
