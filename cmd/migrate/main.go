// opencode-migrate 把历史 SQLite (usage.db) 一次性导入 MySQL。
// SQLite 只作为迁移源读取，运行期不再使用。
package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"os"
	"time"

	_ "modernc.org/sqlite"

	"opencode-go-analysis/internal/envfile"
	"opencode-go-analysis/internal/model"
	"opencode-go-analysis/internal/store"
)

func main() {
	var (
		sqlitePath string
		dsn        string
		batch      int
	)
	flag.StringVar(&sqlitePath, "sqlite", "usage.db", "源 SQLite 数据库路径")
	flag.StringVar(&dsn, "dsn", "", "目标 MySQL DSN（也可用环境变量 MYSQL_DSN）")
	flag.IntVar(&batch, "batch", 1000, "每批写入条数")
	flag.Parse()

	_ = envfile.Load(".env")
	if dsn == "" {
		dsn = store.EnvDSN()
	}
	if batch <= 0 {
		batch = 1000
	}

	ctx := context.Background()

	src, err := sql.Open("sqlite", sqlitePath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "打开 SQLite 失败: %v\n", err)
		os.Exit(1)
	}
	defer src.Close()
	if err := src.PingContext(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "连接 SQLite 失败: %v\n", err)
		os.Exit(1)
	}

	dst, err := store.Open(dsn)
	if err != nil {
		fmt.Fprintf(os.Stderr, "连接 MySQL 失败: %v\n", err)
		os.Exit(1)
	}
	defer dst.Close()

	rows, err := src.QueryContext(ctx, `
SELECT id, workspace_id, time_created, model,
       COALESCE(provider, ''), COALESCE(session_id, ''),
       input_tokens, output_tokens, reasoning_tokens,
       cache_read_tokens, cache_write_5m, cache_write_1h, cost_raw
FROM usage_records ORDER BY time_created ASC`)
	if err != nil {
		fmt.Fprintf(os.Stderr, "读取 SQLite 失败: %v\n", err)
		os.Exit(1)
	}
	defer rows.Close()

	var (
		buf   []model.UsageRecord
		total int
	)
	flush := func() bool {
		if len(buf) == 0 {
			return true
		}
		if err := dst.BulkUpsert(ctx, buf); err != nil {
			fmt.Fprintf(os.Stderr, "写入 MySQL 失败: %v\n", err)
			return false
		}
		total += len(buf)
		fmt.Fprintf(os.Stderr, "\r已迁移 %d 条", total)
		buf = buf[:0]
		return true
	}

	for rows.Next() {
		var r model.UsageRecord
		if err := rows.Scan(&r.ID, &r.WorkspaceID, &r.TimeCreated, &r.Model,
			&r.Provider, &r.SessionID, &r.InputTokens, &r.OutputTokens, &r.ReasoningTokens,
			&r.CacheReadTokens, &r.CacheWrite5m, &r.CacheWrite1h, &r.Cost); err != nil {
			fmt.Fprintf(os.Stderr, "\n扫描行失败: %v\n", err)
			os.Exit(1)
		}
		buf = append(buf, r)
		if len(buf) >= batch && !flush() {
			os.Exit(1)
		}
	}
	if err := rows.Err(); err != nil {
		fmt.Fprintf(os.Stderr, "\n读取 SQLite 失败: %v\n", err)
		os.Exit(1)
	}
	if !flush() {
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "\n用量记录迁移完成: %d 条\n", total)

	// fetch_meta 也一并带过去（断点续传用）。
	metaRows, err := src.QueryContext(ctx, `SELECT workspace_id, last_page FROM fetch_meta`)
	if err == nil {
		defer metaRows.Close()
		for metaRows.Next() {
			var ws string
			var page int64
			if err := metaRows.Scan(&ws, &page); err != nil {
				continue
			}
			if err := dst.SetLastPage(ctx, ws, int(page)); err != nil {
				fmt.Fprintf(os.Stderr, "写入 fetch_meta 失败: %v\n", err)
			}
		}
	}

	done := time.Now()
	fmt.Printf("迁移完成: %d 条记录 -> MySQL (%s)\n", total, done.Format("2006-01-02 15:04:05"))
}
