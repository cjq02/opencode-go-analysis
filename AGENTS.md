# AGENTS.md

## 提交规则

- 每次改完代码后，直接提交并 push 到远端，无需再次询问。

## 重启服务

- 改完代码后，如果改动需要在运行中的服务上验证（如 `internal/server`、`cmd/server`、`web/index.html`），
  必须重启正在运行的本地服务，否则跑的还是旧代码。
  - `go run` 在启动时编译，内嵌资源（`web/index.html`）也在编译期打包，都必须重启才生效。
  - 只改文档、测试或与运行无关的脚本时，不需要重启。
- 重启前先确认当前实例：`go run` 会派生一个 `server.exe`，两者都要看到。
  ```powershell
  Get-CimInstance Win32_Process -Filter "Name='server.exe' OR Name='go.exe'" |
      Select-Object ProcessId, ParentProcessId, Name, CommandLine
  ```
- 重启方式：停掉旧的 `go.exe` / `server.exe` 后，重新运行 `scripts\serve.ps1`；
  如果实例是别人（或 VS Code 任务）拉起的，优先提示在对应终端 `Ctrl+C` 后重跑，不要留两个实例抢同一个端口。
- 端口被占但 `netstat` 看不到监听者时，先查 WSL（本项目 `.wslconfig` 用了 `networkingMode=mirrored`）：
  ```powershell
  wsl -d Ubuntu-24.04 -e sh -c "ss -ltnp | grep :18080"
  ```
