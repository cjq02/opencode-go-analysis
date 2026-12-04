# AGENTS.md

## 提交规则

- 每次改完代码后，直接提交并 push 到远端，无需再次询问。

## 重启服务

- 改完代码后，如果改动需要在运行中的服务上验证（如 `internal/server`、`cmd/server`、`web/index.html`），
  **由你负责重启正在运行的本地服务**，不要只提示用户去重启。
  - `go run` 在启动时编译，内嵌资源（`web/index.html`）也在编译期打包，都必须重启才生效。
  - 只改文档、测试或与运行无关的脚本时，不需要重启。
- 重启步骤：
  1. 找到实例：`go run` 会派生一个 `server.exe`，两者都要看到。
     ```powershell
     Get-CimInstance Win32_Process -Filter "Name='server.exe' OR Name='go.exe'" |
         Select-Object ProcessId, ParentProcessId, Name, CommandLine
     ```
  2. 停掉旧进程（`Stop-Process -Force`），确认端口已释放。
  3. 用 `scripts\serve-bg.ps1` 在后台无窗口启动（脚本内含停旧进程、释放端口、日志重定向）。
     直接在当前 PowerShell 会话里调用脚本，**不要再起一个 `powershell.exe` 进程**——
     多出来的那个进程就是用户看到的空窗口：
     ```powershell
     & .\scripts\serve-bg.ps1 -Port 18080
     ```
     **启动命令必须带 `-WindowStyle Hidden`**（脚本里已带）：否则 `Start-Process` 会给 `go.exe` 开一个
     空的控制台窗口，用户关掉它就会连带杀掉服务。启动后 `go.exe` / `server.exe` 的
     `MainWindowHandle` 都应为 0，桌面上不应出现任何新窗口。
  4. 验证：端口在监听，且日志出现 `listening on :18080` 与 `定时抓取已启用：每 ... 一次`。
- 如果旧实例是 VS Code 任务终端拉起的，重启后那个任务会显示进程退出，属正常：
  用户下次运行该任务时，`scripts\serve.ps1` 会先释放端口再接管，不会冲突。
- 端口被占但 `netstat` 看不到监听者时，先查 WSL（本项目 `.wslconfig` 用了 `networkingMode=mirrored`）：
  ```powershell
  wsl -d Ubuntu-24.04 -e sh -c "ss -ltnp | grep :18080"
  ```
