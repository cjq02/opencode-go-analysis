// opencode-server 入口：仅解析参数并启动 internal/server
package main

import (
	"flag"
	"log"

	"opencode-go-analysis/internal/envfile"
	"opencode-go-analysis/internal/server"
	"opencode-go-analysis/internal/store"
)

func main() {
	var (
		dsn       string
		addr      string
		ws        string
		peakStart string
		dailyMon  string
	)
	flag.StringVar(&dsn, "dsn", "", "MySQL DSN（也可用环境变量 MYSQL_DSN）")
	flag.StringVar(&addr, "addr", ":18080", "监听地址")
	flag.StringVar(&ws, "workspace", "wrk_01KQE6ZT476376EYCQDQ0AMC28", "workspace id")
	flag.StringVar(&peakStart, "peak-start", "2026-08-17", "deepseek 峰谷起始日")
	flag.StringVar(&dailyMon, "daily-month", "", "每日表月份(默认当月 YYYY-MM)")
	flag.Parse()

	_ = envfile.Load(".env")
	if dsn == "" {
		dsn = store.EnvDSN()
	}

	srv, err := server.New(dsn, ws, dailyMon, peakStart)
	if err != nil {
		log.Fatalf("open db: %v", err)
	}
	defer srv.Close()
	log.Fatal(srv.Run(addr))
}
