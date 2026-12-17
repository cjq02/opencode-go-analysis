# opencode-go-analysis

抓取 [opencode.ai](https://opencode.ai) workspace 用量历史（日期 / 模型 / 输入 / 输出 / 成本），
保存到 MySQL 并可选导出 CSV。多台机器通过各自 `ssh -L` 隧道共享同一个库。

## 项目结构

```
.
├── cmd/
│   ├── usage/                # 抓取入口（写库）
│   └── migrate/              # 历史 SQLite -> MySQL 一次性导入
├── internal/
│   ├── api/                  # opencode.ai server function API client
│   │   ├── client.go         # seroval 请求编码、HTTP 调用、全局限速
│   │   └── usage.go          # usage.list 分页抓取、seroval 流响应解析
│   ├── export/               # CSV 导出
│   ├── model/                # 数据模型
│   ├── envfile/              # 极简 .env 解析（零第三方依赖）
│   └── store/                # MySQL 持久化（go-sql-driver/mysql）
├── .env.example              # 环境变量示例（复制为 .env 使用）
├── go.mod / go.sum
└── README.md
```

## 原理

`https://opencode.ai/workspace/<id>/usage` 是 SolidStart 应用，数据通过
server function `usage.list`（POST `https://opencode.ai/_server`）获取：

- 鉴权：浏览器登录后的会话 cookie（`auth=Fe26.2**...`），从 DevTools 复制
- 请求体：seroval JSON 格式（非普通 JSON），每页 50 条
- 响应：seroval JS 流（`;0x<hex长度>;<代码>`），正则解析各字段

### 已知坑

1. **限流**：服务端对请求频率敏感（约 60 秒窗口 30 次请求），过密会返回空数组
   （与"数据末尾"难以区分）。已内置：
   - 全局限速 2s/请求（约 0.5 req/s）
   - 空页视为疑似限流，等待 60s 重试，连续 3 次仍空才判定为数据末尾
2. **成本单位**：`cost_raw` 为整数，`cost_raw / 1e8` 才是美元（与页面换算一致）

## 快速开始（MySQL）

两台机器共享同一个 MySQL，各自起一条 SSH 隧道，程序只连本地 `127.0.0.1:3306`：

```bash
# 1. 配 cookie 与 DSN：复制 .env.example 为 .env
cp .env.example .env
#    OPENCODE_COOKIE: 浏览器 DevTools -> Application -> Cookies -> https://opencode.ai
#    MYSQL_DSN: user:pass@tcp(127.0.0.1:3306)/opencode_usage?charset=utf8mb4

# 2. 在 MySQL 上建库（有权限的账号执行一次）
mysql -h 127.0.0.1 -u user -p -e "CREATE DATABASE IF NOT EXISTS opencode_usage CHARACTER SET utf8mb4"

# 3. 安装并常驻隧道（systemd user 服务，断线 5s 自动重连）
make tunnel-install
#    查看状态: make tunnel-status

# 4. 首次：把历史 SQLite 全量导入 MySQL（仅迁移用）
go run ./cmd/migrate -sqlite usage.db

# 5. 抓取（首次全量约 30 分钟，之后为增量）
go run ./cmd/usage

# 常用参数
go run ./cmd/usage -workspace wrk_xxx -dsn 'user:pass@tcp(127.0.0.1:3306)/opencode_usage?charset=utf8mb4' -csv usage.csv

# 构建
make build
```

### 常驻隧道（两台机器各做一次）

`deploy/ocg-mysql-tunnel.service` 是 systemd user 单元，等价 autossh：
`Restart=always` + `ServerAliveInterval`，断线或端口占用会自动重试，无需额外装 autossh。

```bash
make tunnel-install            # 安装 + 开机自启 + 立即启动
loginctl enable-linger "$USER" # 未登录也保持运行（已开启可跳过）
make tunnel-status             # 查看状态
```

另一台机器：确认本机 `~/.ssh/config` 里有 `cjq.tencent`，执行 `make tunnel-install`，
`.env` 使用同一份 `MYSQL_DSN` 即可（都是连本地 `127.0.0.1:3306`）。
完整步骤见 [docs/second-machine.md](docs/second-machine.md)。

Windows（无 systemd / 无管理员）用 `deploy/ssh-tunnels.ps1`：一份
`%LOCALAPPDATA%\ssh-tunnels\tunnels.json`（模板 `deploy/ssh-tunnels.example.json`）
列出所有项目的 `-L` 转发，一个「登录时」计划任务即可常驻多端口，新增项目不用重装。

## 增量更新（8/15 再跑会怎样）

分页是**最新在前**（page 0 = 最新记录），因此不能按"已抓页数"断点续传
（新数据插入后页号会整体偏移，从旧页号继续会漏掉新数据）。

改为按记录 id 增量：
- 每次从 page 0 开始抓，逐条对比已入库的 `usage_records.id`
- 只有"该页全部是已入库记录"时继续，**连续 3 页无新数据即停止**
- 新记录按 id 幂等 upsert，重复抓取不产生脏数据
- 每页立即入库，中断不丢已抓数据

实测：46,025 条存量时再跑一次，8 秒完成，只抓当日新增的 18 条。

## 定时抓取（服务运行期间）

`cmd/server` 默认每 5 分钟做一次增量抓取，**仅在服务运行期间生效**（进程退出即停止）：

- 启动时先抓一次，补齐上次退出后的新增，并填充额度/订阅
- 额度 `quota` 抓的是文档 HTML（按天变化），按 24 小时独立刷新，不跟随高频周期
- 按墙钟判断是否到点：系统睡眠/时钟跳变跨过截止时间后，醒来最多 30 秒内补抓**一次**，不会补抓多轮
- 仅鉴权失败（cookie 过期/未配置）指数退避，最长 30 分钟；网络/超时等瞬时错误保持原节奏（如醒来 Wi-Fi 未就绪）
- 与页面「增量抓取」按钮共用单飞锁，重叠时跳过本轮；按钮触发的抓取用独立上下文，页面刷新不会中断它
- 「增量抓取」按钮旁显示上次抓取时间与结果，失败会显示原因
- 抓取完成后通过 SSE（`/api/events`）推给已打开的页面：短暂停留显示「新增 N 条，正在刷新…」后
  调用 `location.reload()` 整页刷新，所有表格、满额预估与图表都重新渲染；抓取失败只显示原因，不刷新
- 「增量抓取」旁的倒计时：调度器在到点前按剩余时间精准醒来（`pollFor` 只用于睡眠/时钟回拨）；SSE 的 `state`/`fetch`
  事件都带下一次 `nextInMs`，前端收到后刷新倒计时（失败退避也会更新）。兜底：倒计时归零超过 60 秒仍无更新自动
  `location.reload()`；标签页切回前台或 bfcache `pageshow` 时若已过刷新点也直接重载，避免停在「刷新中…」

```bash
go run ./cmd/server -addr :18080 -fetch-interval 30s
go run ./cmd/server -addr :18080 -fetch-interval 0   # 关闭周期抓取，仅启动时抓一次
```

注意：进程不在线的时间段不会抓取，长期不启动服务仍可能超出 30 天保留期。

## Windows 开机自启（计划任务）

Windows 上双击 `autostart\install.cmd` 注册两个当前用户计划任务（幂等，重跑即更新；注册被拒时自动请求 UAC 提权）：

- `OpencodeGoAnalysisAutostart`：登录延迟 20s + 工作站解锁时触发；动作用 `wscript.exe //B //Nologo scripts\run-hidden.vbs` 隐藏运行 inbox Windows PowerShell 5.1（不要直接 Execute `powershell.exe`，Task Scheduler 交互会话会闪窗）
  `autostart\launch-18080.ps1 -LogFile "logs\server.log"`。启动器每次 `go build -trimpath -ldflags "-H=windowsgui" -o bin\opencode-server.exe ./cmd/server`
  重新编译无控制台 exe，读取 `.env` 的 `MYSQL_DSN` 并等待隧道端口（本机 3306 在 WSL 里，10s 未就绪会先 `wsl.exe -d Ubuntu-24.04 -e true` 唤醒），
  再把上次日志轮转为 `.1`，前台托管 exe（任务状态保持 Running，失败自动重启 3 次）。
- `OpencodeGoAnalysisWatchdog`：登录后 60s + 每 5 分钟检查 `http://127.0.0.1:18080/api/meta`；服务挂了先确保隧道/WSL 可用，
  再通过停/启自启任务拉起（不直接拉 exe，保留任务的重启跟踪）；日志 `autostart\watchdog.log`（>1MB 轮转）。

日志：`logs\server.log`（stderr，每次启动轮转到 `.1`）、`logs\server.log.out`（stdout）、`logs\build.log`（构建输出，失败时看这里）；
安装/卸载日志 `autostart\install.log` / `uninstall.log`。卸载双击 `autostart\uninstall.cmd`。

`scripts\serve-bg.ps1` 在计划任务存在时改为通过该任务重启并等待 18080 监听（否则回退 `go run`）；
`scripts\serve.ps1` 会先停该任务再前台运行。只改代码或 `.env` 时照常 `serve-bg.ps1` 重启即可生效；
改了启动脚本或任务参数需重跑 `autostart\install.cmd`。

### 两台机器：一台抓取、一台远程查看

- 家里常开主机作为唯一抓取端：`.env` **不要**设 `OPENCODE_READONLY`，`autostart\install.cmd` 常驻。
- 公司电脑**不需要常驻服务，也不用装自启**：按需运行 `scripts\remote-site.ps1` 经反向隧道看家里的实例即可。
  如果临时要在本机起服务（例如家里隧道不通时看历史），把 `.env` 设成 `OPENCODE_READONLY=1`
  再 `scripts\serve-bg.ps1`：跳过用量抓取（不写库），但仍刷新额度/订阅/月明细；页面标题显示「只读」，
  「增量抓取」按钮禁用，`/api/fetch` 返回 403。
- 两台写同一个 MySQL；只让一台抓取可避免同时打 opencode.ai 的限流（数据按 id 幂等，重复抓也不会脏）。
- 远程看家里的面板（不暴露公网）：家里主机的 `%LOCALAPPDATA%\ssh-tunnels\tunnels.json` 给 `cjq.tencent` 加
  ```jsonc
  "extraArgs": ["-R", "127.0.0.1:18080:127.0.0.1:18080"]
  ```
  （反向绑定在 cjq.tencent 的 `127.0.0.1`，保存后管理器自动重启该主机）。公司电脑运行
  ```powershell
  powershell -NoProfile -ExecutionPolicy Bypass -File scripts\remote-site.ps1
  ```
  会在本地 18082 起 `ssh -L 127.0.0.1:18082:127.0.0.1:18080 cjq.tencent` 并打开浏览器；`-Stop` 关闭隧道。
  本机 18080 已被自己的只读看板占用，所以用 18082。详细步骤见 [docs/second-machine.md](docs/second-machine.md)。

## 数据

### 本次抓取结果（2026-08-01）

| 指标 | 值 |
|---|---|
| 总记录数 | 46,025（每次 LLM 调用一条） |
| 时间范围 | 2026-04-30 ~ 2026-08-01 |
| 模型数 | 22 种（deepseek-v4-flash、glm-5.2、qwen3.7-plus、minimax-m3 等） |
| 总成本 | $171.12 |

### MySQL 表 `usage_records`

| 列 | 说明 |
|---|---|
| id | 用量记录 id (`usg_...`) |
| workspace_id | workspace id |
| time_created | 时间戳（毫秒） |
| model / provider | 模型名 / 提供商 |
| session_id | 会话 id |
| input_tokens / output_tokens | 输入 / 输出 token |
| reasoning_tokens | 推理 token |
| cache_read_tokens / cache_write_5m / cache_write_1h | 缓存读取 / 5 分钟写入 / 1 小时写入 |
| cost_raw | 原始成本（1e-8 美元） |

输入总量 = `input_tokens + cache_read_tokens + cache_write_5m + cache_write_1h`（与页面一致）

### 查询示例

```sql
-- 按天汇总成本与用量（UTC）
SELECT DATE_FORMAT(DATE_ADD('1970-01-01 00:00:00', INTERVAL (time_created DIV 1000) SECOND), '%Y-%m-%d') AS day,
       SUM(cost_raw)/1e8 AS cost_usd,
       SUM(input_tokens) AS input,
       SUM(output_tokens) AS output
FROM usage_records
GROUP BY day ORDER BY day;

-- 按模型统计
SELECT model, COUNT(*) AS calls, SUM(cost_raw)/1e8 AS cost_usd,
       SUM(input_tokens) AS input, SUM(output_tokens) AS output
FROM usage_records
GROUP BY model ORDER BY cost_usd DESC;

-- 最贵的单次调用
SELECT * FROM usage_records ORDER BY cost_raw DESC LIMIT 10;

-- 按会话汇总
SELECT session_id, COUNT(*), SUM(cost_raw)/1e8 AS cost_usd
FROM usage_records WHERE session_id != ''
GROUP BY session_id ORDER BY cost_usd DESC LIMIT 10;
```

## CSV 导出

`-csv usage.csv` 在抓取完成后从数据库导出：

```csv
date,model,input_tokens,output_tokens,cost_usd,session_id
2026-04-30 21:23:08,kimi-k2.5,13325,182,0.0074,
2026-04-30 21:31:02,minimax-m2.5,15873,111,0.0049,
```

## 许可

仅供个人研究使用。使用前请确保你有权访问对应 workspace 的数据。
