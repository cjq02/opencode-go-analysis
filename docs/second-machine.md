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
