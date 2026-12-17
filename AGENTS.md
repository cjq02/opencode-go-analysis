# AGENTS.md

## 改完代码后的顺序（2026-12-17 定）

**固定顺序：先拉代码 → 再提交代码 → 最后重启服务。不要先重启再提交。**

1. `git pull --ff-only`（先同步远端；被拒/分叉就停下报告，不 merge / rebase / force push）。
2. 按改动范围验证：`gofmt -l .`、`go vet ./...`、`go build` 等。
3. `git add` 相关文件 → `git commit` → `git push` 当前分支。
4. **最后再重启服务**：`& .\scripts\serve-bg.ps1 -Port 18080`（走 `OpencodeGoAnalysisAutostart` 重编译并托管）；只改文档、测试或与运行无关的脚本可跳过。

## 提交规则

- 按上面顺序先 pull，每次改完代码后，直接提交并 push 到远端，无需再次询问。

## 重启服务

- 改完代码后，按上面顺序先 pull、commit、push；如果改动需要在运行中的服务上验证（如 `internal/server`、`cmd/server`、`web/index.html`），
  **提交推送后再由你负责重启正在运行的本地服务**，不要只提示用户去重启。
  - 启动时会编译，内嵌资源（`web/index.html`）也在编译期打包，都必须重启才生效。
  - 只改文档、测试或与运行无关的脚本时，不需要重启。
- 本机（Windows）自启走计划任务（详见 README「Windows 开机自启」）；**任务动作一律 `wscript.exe //B //Nologo scripts\run-hidden.vbs powershell.exe ...`，不要直接 Execute `powershell.exe`**：`-WindowStyle Hidden` 在 Task Scheduler 交互会话里仍会每 5 分钟闪一次 PowerShell 窗（2026-12-17 杀进程修复）：
  - `OpencodeGoAnalysisAutostart`（登录 + 解锁触发，隐藏的 inbox PowerShell 5.1 经 `scripts\run-hidden.vbs` 跑 `autostart\launch-18080.ps1`）
    每次启动都会重新 `go build -ldflags "-H=windowsgui" -o bin\opencode-server.exe ./cmd/server`，等隧道端口后前台托管。
    日志在 `logs\server.log`（stderr，每次启动轮转 `.1`）、`logs\server.log.out`、`logs\build.log`。
  - `OpencodeGoAnalysisWatchdog` 每 5 分钟健康检查 `http://127.0.0.1:18080/api/meta`，挂了经自启任务拉起。
  - 安装/卸载：双击 `autostart\install.cmd` / `autostart\uninstall.cmd`（非管理员可直接注册，被拒才弹 UAC）。
  - 多机分工：抓取机**不要**设 `OPENCODE_READONLY` 并装自启；只读看板机可以不装自启，按需
    `scripts\remote-site.ps1` 看家里的实例。临时在本地起服务时设 `OPENCODE_READONLY=1`
    （跳过用量抓取、禁用 `/api/fetch`，但仍刷新额度/订阅/月明细）。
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
