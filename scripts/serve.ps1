# Start the local site on :18080 (Windows PowerShell, no make / no WSL needed).
#
#   powershell -NoProfile -ExecutionPolicy Bypass -File scripts\serve.ps1
#
# Frees the port first (a previous `go run ./cmd/server` or a stale build
# process still holding it), then starts the server in the foreground so VS
# Code's task keeps it alive and Ctrl+C stops it.

param([int]$Port = 18080)

$ErrorActionPreference = 'SilentlyContinue'

$repo = Split-Path $PSScriptRoot -Parent
Set-Location $repo

function Stop-PortListeners([int]$LocalPort) {
    $pids = Get-NetTCPConnection -LocalPort $LocalPort -State Listen |
        Select-Object -ExpandProperty OwningProcess -Unique
    foreach ($id in $pids) {
        if ($id -and $id -ne $PID) {
            Write-Host "stopping pid $id (was listening on $LocalPort)"
            Stop-Process -Id $id -Force
        }
    }
}

Stop-PortListeners $Port
# `go run` builds a temporary server.exe; kill leftovers from a previous run too.
Get-Process -Name 'server' -ErrorAction SilentlyContinue | ForEach-Object {
    Write-Host "stopping leftover $($_.ProcessName) (pid $($_.Id))"
    Stop-Process -Id $_.Id -Force
}
Start-Sleep -Seconds 1

Write-Host "starting go run ./cmd/server -addr :$Port"
go run ./cmd/server -addr ":$Port"
exit $LASTEXITCODE
