# Machine-wide SSH tunnel supervisor for native Windows (no admin, no WSL, no systemd).
#
# One ssh process per remote host, carrying every -L forward listed for that host,
# so N projects share a single connection instead of N connections.
# Forward list is configured in %LOCALAPPDATA%\ssh-tunnels\tunnels.json (see
# deploy/ssh-tunnels.example.json); the file is re-read when it changes and the
# affected host is restarted, so adding a project needs no reinstall.
#
# Reuses the current user's ~/.ssh/config and default key; no -F override needed
# because this runs as the logged-on user, not as LocalSystem.
#
# Logs: %LOCALAPPDATA%\ssh-tunnels\tunnel.log, per-host stderr in \err\.
# Started at logon by Scheduled Task "ssh-tunnels" (see docs/second-machine.md).

[CmdletBinding()]
param(
    [string]$ConfigPath = (Join-Path $env:LOCALAPPDATA 'ssh-tunnels\tunnels.json'),
    [int]$RetryMinSeconds = 5,
    [int]$RetryMaxSeconds = 60
)

$ErrorActionPreference = 'Stop'

$ssh = Join-Path $env:SystemRoot 'System32\OpenSSH\ssh.exe'
if (-not (Test-Path $ssh)) { $ssh = 'ssh.exe' }

$stateDir = Join-Path $env:LOCALAPPDATA 'ssh-tunnels'
$errDir = Join-Path $stateDir 'err'
New-Item -ItemType Directory -Force -Path $errDir | Out-Null
$logPath = Join-Path $stateDir 'tunnel.log'

function Write-Log([string]$Message) {
    $line = '{0} {1}' -f (Get-Date -Format 'yyyy-MM-dd HH:mm:ss'), $Message
    Add-Content -Path $logPath -Value $line -Encoding UTF8
}

function Test-PortOpen([int]$Port) {
    $client = New-Object System.Net.Sockets.TcpClient
    try {
        $iar = $client.BeginConnect('127.0.0.1', $Port, $null, $null)
        if (-not $iar.AsyncWaitHandle.WaitOne(800)) { return $false }
        $client.EndConnect($iar)
        return $true
    } catch {
        return $false
    } finally {
        $client.Dispose()
    }
}

function Get-LocalPort([string]$Forward) {
    # "127.0.0.1:13306:127.0.0.1:3306" -> 13306
    $parts = $Forward.Split(':')
    if ($parts.Length -ge 4) { return [int]$parts[1] }
    if ($parts.Length -eq 3) { return [int]$parts[0] }
    return 0
}

function Read-TunnelConfig([string]$Path) {
    if (-not (Test-Path -LiteralPath $Path)) {
        throw "config not found: $Path"
    }
    $raw = Get-Content -LiteralPath $Path -Raw -Encoding UTF8
    $cfg = $raw | ConvertFrom-Json

    $result = @()
    foreach ($entry in @($cfg.hosts)) {
        if (-not $entry -or -not $entry.alias) { continue }
        $forwards = @()
        foreach ($f in @($entry.forwards)) {
            if ($f) { $forwards += [string]$f }
        }
        if ($forwards.Count -eq 0) { continue }

        $extra = @()
        foreach ($a in @($entry.extraArgs)) { if ($a) { $extra += [string]$a } }

        $result += [pscustomobject]@{
            Alias    = [string]$entry.alias
            Forwards = $forwards
            Extra    = $extra
            Process  = $null
            Failures = 0
            NextTry  = [datetime]::MinValue
        }
    }
    return $result
}

function Get-PortOwner([int]$Port) {
    try {
        $conn = Get-NetTCPConnection -LocalPort $Port -State Listen -ErrorAction Stop | Select-Object -First 1
        if ($conn) {
            return Get-CimInstance Win32_Process -Filter "ProcessId=$($conn.OwningProcess)" -ErrorAction Stop
        }
    } catch { }
    return $null
}

function Start-Host($state) {
    foreach ($forward in $state.Forwards) {
        $port = Get-LocalPort $forward
        if ($port -le 0 -or -not (Test-PortOpen $port)) { continue }

        # A previous run (or a logoff that left ssh.exe behind) may still hold the
        # port. Take it over only when it is an ssh.exe for this same alias.
        $owner = Get-PortOwner $port
        if ($owner -and $owner.Name -eq 'ssh.exe' -and $owner.CommandLine -like "*$($state.Alias)*") {
            Write-Log "[$($state.Alias)] taking over stale ssh (pid $($owner.ProcessId)) on port $port"
            Stop-Process -Id $owner.ProcessId -Force -ErrorAction SilentlyContinue
            Start-Sleep -Seconds 1
        }

        if (Test-PortOpen $port) {
            Write-Log "[$($state.Alias)] local port $port already in use, not starting (free it or remove a stale ssh.exe)"
            $state.NextTry = (Get-Date).AddSeconds($RetryMaxSeconds)
            return
        }
    }

    $sshArgs = @(
        '-N'
        '-o', 'BatchMode=yes'
        '-o', 'ExitOnForwardFailure=yes'
        '-o', 'ConnectTimeout=15'
        '-o', 'ServerAliveInterval=30'
        '-o', 'ServerAliveCountMax=3'
        '-o', 'TCPKeepAlive=yes'
        '-o', 'StrictHostKeyChecking=accept-new'
    )
    foreach ($forward in $state.Forwards) { $sshArgs += @('-L', $forward) }
    $sshArgs += $state.Extra
    $sshArgs += $state.Alias

    $safeName = $state.Alias -replace '[^\w\.-]', '_'
    $errFile = Join-Path $errDir "$safeName.err.log"

    Write-Log "[$($state.Alias)] starting ssh ($($state.Forwards -join ', '))"
    try {
        $state.Process = Start-Process -FilePath $ssh -ArgumentList $sshArgs `
            -WindowStyle Hidden -PassThru -RedirectStandardError $errFile
        Start-Sleep -Milliseconds 800
        if ($state.Process.HasExited) {
            Write-Log "[$($state.Alias)] ssh exited immediately (code $($state.Process.ExitCode)), see $errFile"
            $state.Process = $null
            $state.Failures++
        } else {
            $state.Failures = 0
        }
    } catch {
        Write-Log "[$($state.Alias)] failed to start ssh: $($_.Exception.Message)"
        $state.Process = $null
        $state.Failures++
    }

    if (-not $state.Process) {
        $delay = [Math]::Min($RetryMinSeconds * [Math]::Pow(2, [Math]::Min($state.Failures - 1, 4)), $RetryMaxSeconds)
        $state.NextTry = (Get-Date).AddSeconds($delay)
    }
}

function Stop-Host($state) {
    if ($state.Process -and -not $state.Process.HasExited) {
        try { $state.Process.Kill() } catch { }
    }
    $state.Process = $null
    $state.Failures = 0
    $state.NextTry = [datetime]::MinValue
}

# Keep the log small: one rotation at 1 MB.
if ((Test-Path $logPath) -and ((Get-Item $logPath).Length -gt 1MB)) {
    Move-Item -Force -Path $logPath -Destination "$logPath.1"
}

try {
    $hosts = @(Read-TunnelConfig $ConfigPath)
} catch {
    Write-Log "fatal: $($_.Exception.Message)"
    throw
}

$configStamp = (Get-Item -LiteralPath $ConfigPath).LastWriteTimeUtc
Write-Log "supervisor started (config=$ConfigPath, hosts=$($hosts.Count), ssh=$ssh)"

while ($true) {
    try {
        $stamp = (Get-Item -LiteralPath $ConfigPath).LastWriteTimeUtc
        if ($stamp -ne $configStamp) {
            Write-Log 'config changed, restarting all hosts'
            foreach ($h in $hosts) { Stop-Host $h }
            $hosts = @(Read-TunnelConfig $ConfigPath)
            $configStamp = $stamp
            Write-Log "config reloaded (hosts=$($hosts.Count))"
        }
    } catch {
        Write-Log "config reload failed, keeping previous config: $($_.Exception.Message)"
    }

    foreach ($h in $hosts) {
        if ($h.Process) {
            if (-not $h.Process.HasExited) { continue }
            Write-Log "[$($h.Alias)] ssh exited (code $($h.Process.ExitCode))"
            $h.Process = $null
            $h.Failures++
            $delay = [Math]::Min($RetryMinSeconds * [Math]::Pow(2, [Math]::Min($h.Failures - 1, 4)), $RetryMaxSeconds)
            $h.NextTry = (Get-Date).AddSeconds($delay)
            continue
        }
        if ((Get-Date) -lt $h.NextTry) { continue }
        Start-Host $h
    }

    Start-Sleep -Seconds 3
}
