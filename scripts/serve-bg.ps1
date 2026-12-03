# Restart the local dashboard on :18080 in the background, with no console window.
#
#   powershell -NoProfile -ExecutionPolicy Bypass -File scripts\serve-bg.ps1
#
# Stops any existing `go run ./cmd/server` instance, frees the port, then
# starts a fresh build detached. Logs go to $TEMP\opencode-serve.{out,err}.

param([int]$Port = 18080)

$ErrorActionPreference = 'Stop'
$repo = Split-Path $PSScriptRoot -Parent
Set-Location $repo

$out = Join-Path $env:TEMP 'opencode-serve.out'
$err = Join-Path $env:TEMP 'opencode-serve.err'

# `go run` leaves both a go.exe and a temporary server.exe; stop both.
Get-CimInstance Win32_Process -Filter "Name='server.exe' OR Name='go.exe'" |
    Where-Object { $_.CommandLine -match 'cmd[/\\]server' -or $_.CommandLine -match 'go-build' } |
    ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }

# Also free the port if the old instance came from scripts/serve.ps1 (foreground).
Get-NetTCPConnection -LocalPort $Port -State Listen -ErrorAction SilentlyContinue |
    Select-Object -ExpandProperty OwningProcess -Unique |
    Where-Object { $_ -and $_ -ne $PID } |
    ForEach-Object { Stop-Process -Id $_ -Force -ErrorAction SilentlyContinue }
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
