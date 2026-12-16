# AGENTS.md

## 提交规则

- 每次改完代码后，直接提交并 push 到远端，无需再次询问。

## 重启服务

- 改完代码后，如果改动需要在运行中的服务上验证（如 `internal/server`、`cmd/server`、`web/index.html`），
  **由你负责重启正在运行的本地服务**，不要只提示用户去重启。
  - 启动时会编译，内嵌资源（`web/index.html`）也在编译期打包，都必须重启才生效。
  - 只改文档、测试或与运行无关的脚本时，不需要重启。
- 本机（Windows）自启走计划任务（详见 README「Windows 开机自启」）：
  - `OpencodeGoAnalysisAutostart`（登录 + 解锁触发，隐藏的 inbox PowerShell 5.1 跑 `autostart\launch-18080.ps1`）
    每次启动都会重新 `go build -ldflags "-H=windowsgui" -o bin\opencode-server.exe ./cmd/server`，等隧道端口后前台托管。
    日志在 `logs\server.log`（stderr，每次启动轮转 `.1`）、`logs\server.log.out`、`logs\build.log`。
  - `OpencodeGoAnalysisWatchdog` 每 5 分钟健康检查 `http://127.0.0.1:18080/api/meta`，挂了经自启任务拉起。
  - 安装/卸载：双击 `autostart\install.cmd` / `autostart\uninstall.cmd`（非管理员可直接注册，被拒才弹 UAC）。
  - 多机分工：抓取机**不要**设 `OPENCODE_READONLY`；只读看板机在 `.env` 设 `OPENCODE_READONLY=1`
    （跳过用量抓取、禁用 `/api/fetch`，但仍刷新额度/订阅/月明细）。远程看家里的实例用
    `scripts\remote-site.ps1`（经 cjq.tencent 反向隧道，本地 18082）。
- 重启步骤：
  1. 直接在当前 PowerShell 会话里调用脚本，**不要再起一个 `powershell.exe` 进程**——
     多出来的那个进程就是用户看到的空窗口：
     ```powershell
     & .\scripts\serve-bg.ps1 -Port 18080
     ```
     存在计划任务时脚本会停掉旧实例并 `Start-ScheduledTask`（走上面的启动器，重新编译），等待端口监听并打印
     `logs\server.log` 末尾；没有计划任务时才回退到隐藏窗口的 `go run ./cmd/server`（日志在 `$TEMP\opencode-serve.{out,err}`）。
     直接调用脚本，**不要手工再起一份 `go run` 或 `opencode-server.exe`**：会抢 18080，还会和任务的重启逻辑打架。
  2. 人工排查进程：
     ```powershell
     Get-CimInstance Win32_Process -Filter "Name='opencode-server.exe' OR Name='powershell.exe' OR Name='go.exe'" |
         Where-Object { $_.CommandLine -match '18080|cmd[/\\]server|opencode-go-analysis' } |
         Select-Object ProcessId, ParentProcessId, Name, MainWindowHandle, CommandLine
     ```
     期望是隐藏的 `powershell.exe`（launcher）→ `opencode-server.exe`（无窗口，`MainWindowHandle` 为 0）→ 18080 监听。
  3. 验证：端口在监听，且 `logs\server.log` 出现 `listening on :18080` 与 `定时抓取已启用：每 ... 一次`。
- 如果旧实例是 VS Code 任务终端拉起的，重启后那个任务会显示进程退出，属正常：
  用户下次运行该任务时，`scripts\serve.ps1` 会先释放端口（并停掉自启任务）再接管，不会冲突。
- 端口被占但 `netstat` 看不到监听者时，先查 WSL（本项目 `.wslconfig` 用了 `networkingMode=mirrored`）：
  ```powershell
  wsl -d Ubuntu-24.04 -e sh -c "ss -ltnp | grep :18080"
  ```
