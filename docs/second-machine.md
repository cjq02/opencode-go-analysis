# 第二台机器接入指南

目标：两台机器共享 `cjq.tencent` 上的同一个 MySQL 库 `opencode_usage`，
各自通过本地 SSH 隧道连 `127.0.0.1:3306`，都可读可写。

## 前置条件

- 能免密 SSH 到 `cjq.tencent`（`~/.ssh/config` 已配置 Host / 私钥）：
  ```bash
  ssh -o BatchMode=yes cjq.tencent true && echo ok
  ```
- 已安装 Go 1.25+、make；可选安装 `mysql` 客户端用于手工排查。
- 拿到共享库的 `MYSQL_DSN`。**不要在聊天/issue 里传**，从第一台机器的 `.env`
  安全拷过来（如 `scp`），或由管理员通过安全渠道给你。

## 步骤

### 1. 拉取代码

```bash
git clone git@github.com:cjq02/opencode-go-analysis.git
cd opencode-go-analysis
```

### 2. 配置 `.env`

```bash
cp .env.example .env
```

编辑 `.env`，填入：

```dotenv
# 需要在本机抓取时才填
OPENCODE_COOKIE=

# 两台机器用同一份 DSN（账号 ocg，仅授权 opencode_usage 库）
MYSQL_DSN=ocg:<密码>@tcp(127.0.0.1:3306)/opencode_usage?charset=utf8mb4
```

```bash
chmod 600 .env
```

注意：`.env` 已被 gitignore，**不要提交**；不要把 root 账号写进来，用 `ocg`。

### 3. 建立常驻隧道

```bash
make tunnel-install            # 安装并启动 systemd user 服务
loginctl enable-linger "$USER" # 未登录也保持运行（已开启可跳过）
make tunnel-status             # 看到 active (running)
```

确认端口已监听：

```bash
ss -ltn | grep ':3306'         # 应出现 127.0.0.1:3306
```

### 4. 验证能读共享库

```bash
make stats                     # 生成统计 Markdown 到 export/
# 或
go run ./cmd/site -out /tmp/ocg-index.html
```

**不需要导入数据**：第一台机器已完成全量迁移，第二台直接读写同一个库。

### 5. 可选：本机也抓取 / 起 Web

```bash
go run ./cmd/usage             # 增量抓取，写入同一个库（按 id/时间水位幂等）
go run ./cmd/server -addr :18080
```

两台同时抓取不会产生重复数据，但数据源有限流，避免两边同时高频跑。

## Windows 10（原生 / WSL2）

Win10 自带 OpenSSH 客户端，SSH 隧道可用；区别在于没有 systemd，常驻方式不同。
先确认客户端和免密登录：

```powershell
ssh -V
ssh -o BatchMode=yes cjq.tencent true
```

私钥放到 `%USERPROFILE%\.ssh\`，`config` 里配好 `Host cjq.tencent`（与 Linux 相同）。

### 方式 1：WSL2（推荐，复用本文所有步骤）

在 WSL 的 Ubuntu 里进入仓库，按上文执行 `make tunnel-install`、
`loginctl enable-linger "$USER"` 即可。先在 `/etc/wsl.conf` 开启 systemd：

```ini
[boot]
systemd=true
```

然后在 PowerShell 执行 `wsl --shutdown`，重新进入 WSL 生效。

前置门槛（缺一不可）：Windows 10 **2004/20H2（build 19041+）**、管理员权限、
BIOS 里开启虚拟化。像 1909（build 18363）这类旧版本，WSL2 支持很差且已停止
维护，建议直接用方式 4。

### 方式 2：原生 Windows，手动（先验证）

```powershell
ssh -N -L 3306:127.0.0.1:3306 cjq.tencent
# 另开一个 PowerShell 窗口
Test-NetConnection 127.0.0.1 -Port 3306
```

关掉窗口隧道就断，仅用于验证。

### 方式 3：原生 Windows，常驻服务（WinSW）

仓库提供模板 `deploy/ocg-mysql-tunnel.xml`，先把里面的 `YOUR_USER` 换成你的
Windows 用户名（用于显式指定 `~/.ssh/config` 和 `known_hosts`）：

```powershell
# 从 WinSW 官方 releases 下载 WinSW-x64.exe，
# 重命名为 ocg-mysql-tunnel.exe，与 ocg-mysql-tunnel.xml 放同一目录
.\ocg-mysql-tunnel.exe install
.\ocg-mysql-tunnel.exe start
.\ocg-mysql-tunnel.exe status
```

模板以 LocalSystem 运行，所以用 `-F ...\.ssh\config` 指定用户配置、用
`-o UserKnownHostsFile=...` 指定 known_hosts。若私钥带 passphrase，服务无法交互，
需为这台机器单独生成一把无 passphrase 的 key：

```powershell
ssh-keygen -t ed25519 -f $env:USERPROFILE\.ssh\ocg_tunnel -N '""'
# 把 ocg_tunnel.pub 追加到服务器 ~/.ssh/authorized_keys
```

没有管理员权限时，改用下面的方式 4（任务计划程序），效果等价。

### 方式 4：原生 Windows，任务计划程序（无需管理员，推荐）

仓库提供 `deploy/ssh-tunnels.ps1`，一个管理器管所有项目的转发：同一台主机只开
一条 SSH 连接，但可以挂多个 `-L`（本项目 3306、lol-mate-stats 13306 等），
ssh 断开后自动退避重连，复用 `~/.ssh/config` 和默认私钥（不需要
`-F` / `UserKnownHostsFile`，也不需要管理员）。

转发清单放在**机器本地**的 `%LOCALAPPDATA%\ssh-tunnels\tunnels.json`（不进仓库），
模板见 `deploy/ssh-tunnels.example.json`：

```jsonc
{
  "hosts": [
    {
      "alias": "cjq.tencent",
      "forwards": [
        "127.0.0.1:3306:127.0.0.1:3306",   // opencode-go-analysis
        "127.0.0.1:13306:127.0.0.1:3306"   // lol-mate-stats
      ]
    }
  ]
}
```

新增项目只需在 `forwards` 里加一行（本地端口不能重复），保存后管理器会自动
重启该主机，**不用重新注册任务**。

注册登录时任务（普通 PowerShell 即可，无需“以管理员身份运行”）：

```powershell
$repo = "$env:USERPROFILE\opencode-go-analysis"   # 换成实际克隆路径
$name = 'ssh-tunnels'
$ps1  = Join-Path $repo 'deploy\ssh-tunnels.ps1'
$cfg  = Join-Path $env:LOCALAPPDATA 'ssh-tunnels\tunnels.json'

New-Item -ItemType Directory -Force -Path (Split-Path $cfg) | Out-Null
if (-not (Test-Path $cfg)) { Copy-Item (Join-Path $repo 'deploy\ssh-tunnels.example.json') $cfg }

$ps51 = "$env:SystemRoot\System32\WindowsPowerShell\v1.0\powershell.exe"
$vbs  = Join-Path $repo 'scripts\run-hidden.vbs'
$action = New-ScheduledTaskAction -Execute "$env:SystemRoot\System32\wscript.exe" `
  -Argument ('//B //Nologo "{0}" "{1}" -NoLogo -NoProfile -NonInteractive -ExecutionPolicy Bypass -File "{2}"' -f $vbs, $ps51, $ps1) `
  -WorkingDirectory $repo
$trigger  = New-ScheduledTaskTrigger -AtLogOn -User "$env:USERNAME"
$settings = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries `
  -StartWhenAvailable -MultipleInstances IgnoreNew -ExecutionTimeLimit ([TimeSpan]::Zero) `
  -RestartCount 3 -RestartInterval (New-TimeSpan -Minutes 1)
$principal = New-ScheduledTaskPrincipal -UserId "$env:USERNAME" -LogonType Interactive -RunLevel Limited

Register-ScheduledTask -TaskName $name -Action $action -Trigger $trigger `
  -Settings $settings -Principal $principal -Force
Start-ScheduledTask -TaskName $name
```

验证与排错：

```powershell
Get-ScheduledTask -TaskName ssh-tunnels | Select-Object State        # Running
Test-NetConnection 127.0.0.1 -Port 3306                             # TcpTestSucceeded : True
Test-NetConnection 127.0.0.1 -Port 13306                            # 同上
Get-Content "$env:LOCALAPPDATA\ssh-tunnels\tunnel.log" -Tail 20
Get-Content "$env:LOCALAPPDATA\ssh-tunnels\err\cjq.tencent.err.log" -Tail 20
```

卸载：

```powershell
Stop-ScheduledTask -TaskName ssh-tunnels
Unregister-ScheduledTask -TaskName ssh-tunnels -Confirm:$false
# Stop-ScheduledTask 不会杀掉子进程，残留的 ssh.exe 要手工结束：
Get-CimInstance Win32_Process -Filter "Name='ssh.exe'" | ForEach-Object { Stop-Process -Id $_.ProcessId -Force }
```

注意：

- 任务在“登录时”启动，注销/关机后隧道随之停止；这是非管理员方案能做到的上限。
  需要开机即启、不依赖登录时，再用方式 3（WinSW，需管理员）。两种方式不要同时启用。
- 某个本地端口已被占用时：如果占用者是同主机别名的残留 `ssh.exe`（注销后常见），
  管理器会把它接管掉（日志 `taking over stale ssh`）；如果是其它进程，则记一条
  `local port ... already in use` 并每 60 秒重试，不会反复刷日志。

### Windows 注意

- 若本机 3306 被占用，把 `-L` 本地端口改成如 `33306`，同步修改 `.env`：
  `MYSQL_DSN=...@tcp(127.0.0.1:33306)/opencode_usage?charset=utf8mb4`。
- 原生 Windows 没有 `make`，直接跑 `go run ./cmd/stats -view month`、
  `go run ./cmd/site` 等；或用 `go build -o bin\usage.exe ./cmd/usage` 生成 exe。
- 起本地站点用 `scripts\serve.ps1`（会先释放 18080 再启动，等价于 Linux 上
  `make serve`）：

  ```powershell
  powershell -NoProfile -ExecutionPolicy Bypass -File scripts\serve.ps1
  ```

  VS Code 任务 `serve: 本地服务 :18080` 已按平台分流，Windows 上自动走这个脚本。
- `.env` 与 Linux 相同，用 `icacls` 收紧权限（清掉继承后只留自己）：

  ```powershell
  icacls .env /inheritance:r
  icacls .env /grant:r "$($env:USERNAME):(F)"
  icacls .env          # 期望只剩 <机器名>\<用户名>:(F)
  ```

  写成 `"$env:USERNAME:RW"` 在部分机器上会报“参数无效”(87)，用上面的写法更稳。

## 两台常开机器：一台抓取、一台只读

公司电脑和家里主机都可能一直开着时，**只让一台写库**，避免同一个 cookie 同时打
opencode.ai 的限流：

| 机器 | 是否常驻 | 角色 |
|---|---|---|
| 家里常开主机 | `autostart\install.cmd` | 唯一抓取端，`.env` 不设 `OPENCODE_READONLY` |
| 公司电脑 | **不装自启** | 按需 `scripts\remote-site.ps1` 看家里；临时本地起服务时设 `OPENCODE_READONLY=1` |

只读模式的标志：页面标题旁显示「只读」，顶部「增量抓取」按钮禁用，`POST /api/fetch`
返回 403；启动日志是 `只读模式（OPENCODE_READONLY）：不抓取用量，仅读共享库`。
切回抓取端只需删掉/注释该行并重启（`scripts\serve-bg.ps1`），不用重装任务。

### 远程看家里的面板（SSH 反向隧道，不暴露公网）

家里主机本来就有到 `cjq.tencent` 的隧道，在它的 `%LOCALAPPDATA%\ssh-tunnels\tunnels.json`
给该主机加一条反向转发：

```jsonc
{
  "hosts": [
    {
      "alias": "cjq.tencent",
      "forwards": [
        "127.0.0.1:3306:127.0.0.1:3306"
      ],
      "extraArgs": ["-R", "127.0.0.1:18080:127.0.0.1:18080"]
    }
  ]
}
```

保存即生效（管理器按修改时间自动重启该 ssh）。反向端口只绑 `cjq.tencent` 的 `127.0.0.1`，
公网访问不到；`ExitOnForwardFailure=yes` 下如果家里看板还没起来，ssh 会退出并按退避重试，
等 18080 起来后自动接上。

`cjq.tencent` 的 `sshd` 需要开启客户端保活，否则机器睡眠/网络中断留下的死会话会一直占着
反向端口 `18080`（以及 `18765`），导致家里 ssh 反复启动约 16 秒后退出、hostbook 报
`MISSING` / `UNMONITORED`。在 `/etc/ssh/sshd_config` 加：

```
ClientAliveInterval 30
ClientAliveCountMax 3
```

然后 `sshd -t && kill -HUP $(cat /run/sshd.pid)`（或 `systemctl reload sshd`）。

公司电脑（本机 18080 已被自己的只读看板占用，所以用 18082）：

```powershell
# 起隧道并打开浏览器；-Stop 关闭
powershell -NoProfile -ExecutionPolicy Bypass -File scripts\remote-site.ps1
```

等价手工命令：

```powershell
ssh -N -L 127.0.0.1:18082:127.0.0.1:18080 cjq.tencent
# 另一个窗口打开 http://127.0.0.1:18082
```

## 排错

- **3306 被占用**：`ss -ltnp | grep 3306`，停掉旧进程，或改用其他本地端口
  （同时修改 systemd 单元里的 `-L` 和 `.env` 里的 DSN 端口）。
- **Access denied**：`.env` 账号/密码不对，或 `ocg` 未授权；确认 DSN 与第一台一致。
- **隧道起不来**：`journalctl --user -u ocg-mysql-tunnel -f`，多为
  `cjq.tencent` 主机指纹/私钥问题。
- **Windows 隧道起不来**：看 `%LOCALAPPDATA%\ssh-tunnels\tunnel.log` 和
  `%LOCALAPPDATA%\ssh-tunnels\err\<host>.err.log`；`local port ... already in use`
  说明有残留 `ssh.exe`，`Get-CimInstance Win32_Process -Filter "Name='ssh.exe'"`
  查出来杀掉再等 60 秒。若日志里 ssh 每隔约 16 秒就 `starting` / `exited`，且 err 日志为空，
  多半是 `cjq.tencent` 上有旧 sshd 会话占着反向端口 `18080`：在远端
  `ss -ltnp | grep 18080` 确认是 `sshd` 后杀掉旧会话，并按上文给远端 sshd 配好
  `ClientAliveInterval` / `ClientAliveCountMax`。
- **Windows 改了 tunnels.json 没生效**：管理器按文件修改时间自动重载，
  确认改的是 `%LOCALAPPDATA%\ssh-tunnels\tunnels.json` 而不是仓库里的示例文件。
- **未登录就断**：执行 `loginctl enable-linger "$USER"`。

## 安全

- 不要提交或外传 `.env`、`MYSQL_DSN`、root 密码。
- `ocg` 仅对 `opencode_usage.*` 有 `SELECT, INSERT, UPDATE, CREATE, INDEX`。
- 轮换密码：在服务器上执行
  ```sql
  ALTER USER 'ocg'@'localhost' IDENTIFIED BY '<新密码>';
  ALTER USER 'ocg'@'127.0.0.1' IDENTIFIED BY '<新密码>';
  ```
  然后同步更新两台机器的 `.env`。
