@echo off
rem 一个 Windows Terminal 窗口，4 个 PowerShell 页签，分别在各项目目录启动 OpenCode
rem 每个页签用 --continue 直接进入该项目最新的 session（没有历史 session 时自动新建）
rem cjq_keeper 目录暂未找到，已跳过
start "" wt.exe -w new ^
  -d "D:\me\git\lol-mate-stats" pwsh.exe -NoExit -Command opencode --continue ^
  ; -d "D:\me\git\opencode-go-analysis" pwsh.exe -NoExit -Command opencode --continue ^
  ; -d "D:\me\git\clash-proc-monitor" pwsh.exe -NoExit -Command opencode --continue ^
  ; -d "D:\me\git\fit-note" pwsh.exe -NoExit -Command opencode --continue
