// opencode-server 入口：仅解析参数并启动 internal/server
package main

import (
	"flag"
	"log"
	"os"
	"strings"
	"time"

	"opencode-go-analysis/internal/envfile"
	"opencode-go-analysis/internal/server"
	"opencode-go-analysis/internal/store"
)

// envReadOnly 让 .env 可以按机器声明只读模式（统一写法：OPENCODE_READONLY=1）。
const envReadOnly = "OPENCODE_READONLY"

// isTruthy 接受 1/true/yes/on（大小写不敏感），其余（含空）为 false。
func isTruthy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func main() {
	var (
		dsn        string
		addr       string
		ws         string
		peakStart  string
		dailyMon   string
		fetchEvery time.Duration
		readOnly   bool
	)
	flag.StringVar(&dsn, "dsn", "", "MySQL DSN（也可用环境变量 MYSQL_DSN）")
	flag.StringVar(&addr, "addr", ":18080", "监听地址")
	flag.StringVar(&ws, "workspace", "wrk_01KQE6ZT476376EYCQDQ0AMC28", "workspace id")
	flag.StringVar(&peakStart, "peak-start", "2026-08-17", "deepseek 峰谷起始日")
	flag.StringVar(&dailyMon, "daily-month", "", "每日表月份(默认当月 YYYY-MM)")
	flag.DurationVar(&fetchEvery, "fetch-interval", server.DefaultFetchInterval, "服务运行期间的增量抓取周期（0 关闭定时抓取）")
	flag.BoolVar(&readOnly, "read-only", false, "只读模式：不抓取用量（不写库），/api/fetch 禁用；也可用环境变量 OPENCODE_READONLY=1")
	flag.Parse()

	_ = envfile.Load(".env")
	if dsn == "" {
		dsn = store.EnvDSN()
	}
	if !readOnly {
		readOnly = isTruthy(os.Getenv(envReadOnly))
	}

	srv, err := server.New(dsn, ws, dailyMon, peakStart, fetchEvery, readOnly)
	if err != nil {
		log.Fatalf("open db: %v", err)
	}
	defer srv.Close()
	log.Fatal(srv.Run(addr))
}
