@echo off
rem Double-click to (re)install the logon scheduled tasks for the dashboard.
rem Use inbox powershell.exe (5.1): the Store build of pwsh cannot elevate.
powershell.exe -NoProfile -ExecutionPolicy Bypass -File "%~dp0install.ps1" -SwitchNow
pause
