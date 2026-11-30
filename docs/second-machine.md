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

也可以用「任务计划程序」新建“登录时”任务，程序填
`C:\Windows\System32\OpenSSH\ssh.exe`，参数同上，并勾选失败后重启。

### Windows 注意

- 若本机 3306 被占用，把 `-L` 本地端口改成如 `33306`，同步修改 `.env`：
  `MYSQL_DSN=...@tcp(127.0.0.1:33306)/opencode_usage?charset=utf8mb4`。
- 原生 Windows 没有 `make`，直接跑 `go run ./cmd/stats -view month`、
  `go run ./cmd/site` 等；或用 `go build -o bin\usage.exe ./cmd/usage` 生成 exe。
- `.env` 与 Linux 相同，用 `icacls` 收紧权限：
  ```powershell
  icacls .env /inheritance:r /grant:r "$env:USERNAME:RW"
  ```

## 排错

- **3306 被占用**：`ss -ltnp | grep 3306`，停掉旧进程，或改用其他本地端口
  （同时修改 systemd 单元里的 `-L` 和 `.env` 里的 DSN 端口）。
- **Access denied**：`.env` 账号/密码不对，或 `ocg` 未授权；确认 DSN 与第一台一致。
- **隧道起不来**：`journalctl --user -u ocg-mysql-tunnel -f`，多为
  `cjq.tencent` 主机指纹/私钥问题。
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
