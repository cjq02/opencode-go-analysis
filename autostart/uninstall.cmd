@echo off
rem Double-click to remove the dashboard's scheduled tasks.
powershell.exe -NoProfile -ExecutionPolicy Bypass -File "%~dp0uninstall.ps1"
pause
