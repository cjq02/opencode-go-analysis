# Keep-alive SSH tunnel for the shared MySQL instance.
#
# Local 127.0.0.1:3306 -> cjq.tencent:127.0.0.1:3306
# Runs as the current user, so it reuses ~/.ssh/config and the default key.
# Started at logon by the Scheduled Task "ocg-mysql-tunnel" (see docs/second-machine.md).
#
# Logs: %LOCALAPPDATA%\ocg-mysql-tunnel\tunnel.log and tunnel.err.log

$ErrorActionPreference = 'Stop'

$ssh = Join-Path $env:SystemRoot 'System32\OpenSSH\ssh.exe'
if (-not (Test-Path $ssh)) { $ssh = 'ssh.exe' }

$logDir = Join-Path $env:LOCALAPPDATA 'ocg-mysql-tunnel'
New-Item -ItemType Directory -Force -Path $logDir | Out-Null
$log = Join-Path $logDir 'tunnel.log'
$err = Join-Path $logDir 'tunnel.err.log'

$port = 3306
$hostAlias = 'cjq.tencent'
$retrySeconds = 5

function Write-Log([string]$Message) {
    $line = '{0} {1}' -f (Get-Date -Format 'yyyy-MM-dd HH:mm:ss'), $Message
    Add-Content -Path $log -Value $line -Encoding UTF8
}

function Test-PortOpen([int]$Port) {
    $client = New-Object System.Net.Sockets.TcpClient
    try {
        $iar = $client.BeginConnect('127.0.0.1', $Port, $null, $null)
        if (-not $iar.AsyncWaitHandle.WaitOne(1000)) { return $false }
        $client.EndConnect($iar)
        return $true
    } catch {
        return $false
    } finally {
        $client.Dispose()
    }
}

$sshArgs = @(
    '-N'
    '-o', 'BatchMode=yes'
    '-o', 'ExitOnForwardFailure=yes'
    '-o', 'ConnectTimeout=15'
    '-o', 'ServerAliveInterval=30'
    '-o', 'ServerAliveCountMax=3'
    '-o', 'StrictHostKeyChecking=accept-new'
    '-L', "127.0.0.1:${port}:127.0.0.1:${port}"
    $hostAlias
)

# Keep the log small: one rotation at 1 MB.
if ((Test-Path $log) -and ((Get-Item $log).Length -gt 1MB)) {
    Move-Item -Force -Path $log -Destination "$log.1"
}

Write-Log "supervisor started (ssh=$ssh, port=$port, host=$hostAlias)"

while ($true) {
    if (Test-PortOpen $port) {
        Write-Log "port $port already listening, waiting"
        Start-Sleep -Seconds 30
        continue
    }

    Write-Log 'starting ssh tunnel'
    try {
        $proc = Start-Process -FilePath $ssh -ArgumentList $sshArgs -WindowStyle Hidden -PassThru -RedirectStandardError $err
        $proc.WaitForExit()
        Write-Log "ssh exited with code $($proc.ExitCode)"
    } catch {
        Write-Log "failed to start ssh: $($_.Exception.Message)"
    }

    Start-Sleep -Seconds $retrySeconds
}
