# Restart the local dashboard on :18080 in the background, with no console window.
#
#   powershell -NoProfile -ExecutionPolicy Bypass -File scripts\serve-bg.ps1
#
# If the autostart scheduled task exists (autostart\install.cmd), restart the
# service through that task: the launcher rebuilds bin\opencode-server.exe
# (-H=windowsgui), waits for the MySQL tunnel, and logs to logs\server.log.
# Without the task, falls back to stopping any old instance and starting a
# fresh `go run ./cmd/server` detached (logs in $TEMP\opencode-serve.{out,err}).

param([int]$Port = 18080)

$ErrorActionPreference = 'Stop'
$repo = Split-Path $PSScriptRoot -Parent
Set-Location $repo
$taskName = 'OpencodeGoAnalysisAutostart'
$taskLog = Join-Path $repo 'logs\server.log'

$out = Join-Path $env:TEMP 'opencode-serve.out'
$err = Join-Path $env:TEMP 'opencode-serve.err'

function Stop-OldInstance {
    # `go run` leaves both a go.exe and a temporary server.exe; stop both.
    # The scheduled task runs bin\opencode-server.exe (and its launcher may
    # still have a `go build` running).
    Get-CimInstance Win32_Process -Filter "Name='server.exe' OR Name='go.exe' OR Name='opencode-server.exe'" |
        Where-Object { $_.Name -eq 'opencode-server.exe' -or $_.CommandLine -match 'cmd[/\\]server' -or $_.CommandLine -match 'go-build' } |
        ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }

    # Also free the port if the old instance came from scripts/serve.ps1 (foreground).
    Get-NetTCPConnection -LocalPort $Port -State Listen -ErrorAction SilentlyContinue |
        Select-Object -ExpandProperty OwningProcess -Unique |
        Where-Object { $_ -and $_ -ne $PID } |
        ForEach-Object { Stop-Process -Id $_ -Force -ErrorAction SilentlyContinue }
}

$task = Get-ScheduledTask -TaskName $taskName -ErrorAction SilentlyContinue
if ($task) {
    if ($task.State -eq 'Running') { Stop-ScheduledTask -TaskName $taskName -ErrorAction SilentlyContinue }
    Stop-OldInstance
    Start-Sleep -Seconds 1

    Start-ScheduledTask -TaskName $taskName
    $deadline = (Get-Date).AddSeconds(150)
    do {
        Start-Sleep -Seconds 2
        $up = Get-NetTCPConnection -LocalPort $Port -State Listen -ErrorAction SilentlyContinue
    } until ($up -or (Get-Date) -gt $deadline)

    if (-not $up) {
        $buildLog = Join-Path $repo 'logs\build.log'
        if (Test-Path -LiteralPath $buildLog) { Get-Content -LiteralPath $buildLog -Tail 20 | Write-Host }
        if (Test-Path -LiteralPath $taskLog) { Get-Content -LiteralPath $taskLog -Tail 20 | Write-Host }
        $i = Get-ScheduledTaskInfo -TaskName $taskName
        throw "server did not listen on :$Port (task lastResult=$($i.LastTaskResult))"
    }
    "started via scheduled task $taskName, listening on :$Port"
    if (Test-Path -LiteralPath $taskLog) { Get-Content -LiteralPath $taskLog -Tail 5 }
    return
}

Stop-OldInstance
Start-Sleep -Seconds 1

# -WindowStyle Hidden is essential: without it Start-Process opens an empty
# console window for go.exe, and closing that window kills the server.
$proc = Start-Process go -ArgumentList 'run', './cmd/server', '-addr', ":$Port" `
    -WorkingDirectory $repo `
    -RedirectStandardOutput $out `
    -RedirectStandardError $err `
    -WindowStyle Hidden -PassThru

$deadline = (Get-Date).AddSeconds(120)
do {
    Start-Sleep -Seconds 2
    $up = Get-NetTCPConnection -LocalPort $Port -State Listen -ErrorAction SilentlyContinue
} until ($up -or (Get-Date) -gt $deadline)

if (-not $up) {
    Get-Content $err -Tail 20
    throw "server did not listen on :$Port"
}

"started pid=$($proc.Id), listening on :$Port"
Get-Content $err -Tail 5
