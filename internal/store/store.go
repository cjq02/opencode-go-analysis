// Package store 用量记录的 MySQL 持久化
package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"time"

	_ "github.com/go-sql-driver/mysql"

	"opencode-go-analysis/internal/model"
)

// defaultDSN 本地隧道（ssh -L 3306:127.0.0.1:3306 cjq.tencent）的默认连接串。
const defaultDSN = "root:@tcp(127.0.0.1:3306)/opencode_usage?charset=utf8mb4"

// EnvDSN 返回环境变量 MYSQL_DSN；未设置时回退到本地默认 DSN。
// 调用方应先 envfile.Load(".env")，保证 .env 里的值已生效。
func EnvDSN() string {
	if v := os.Getenv("MYSQL_DSN"); v != "" {
		return v
	}
	return defaultDSN
}

// 所有时间分桶都用 DATETIME 字面量 + INTERVAL 计算，避免依赖 MySQL
// 会话时区（FROM_UNIXTIME 会受 time_zone 影响，换机器结果可能漂移）。
const (
	// beijingMonthExpr / beijingDayExpr 把毫秒时间戳按北京时间（UTC+8）转成
	// YYYY-MM / YYYY-MM-DD，避免 UTC 日期在凌晨把昨天的记录算进今天。
	beijingMonthExpr = `DATE_FORMAT(DATE_ADD('1970-01-01 00:00:00', INTERVAL ((time_created + 28800000) DIV 1000) SECOND), '%Y-%m')`
	beijingDayExpr   = `DATE_FORMAT(DATE_ADD('1970-01-01 00:00:00', INTERVAL ((time_created + 28800000) DIV 1000) SECOND), '%Y-%m-%d')`
)

// schemaStatements 逐条执行（避免依赖 multiStatements / 跨库兼容）。
var schemaStatements = []string{
	`CREATE TABLE IF NOT EXISTS usage_records (
		id                VARCHAR(64)  NOT NULL,
		workspace_id      VARCHAR(64)  NOT NULL,
		time_created      BIGINT       NOT NULL,
		model             VARCHAR(128) NOT NULL,
		provider          VARCHAR(64)  NOT NULL DEFAULT '',
		session_id        VARCHAR(128) NOT NULL DEFAULT '',
		input_tokens      BIGINT       NOT NULL DEFAULT 0,
		output_tokens     BIGINT       NOT NULL DEFAULT 0,
		reasoning_tokens  BIGINT       NOT NULL DEFAULT 0,
		cache_read_tokens BIGINT       NOT NULL DEFAULT 0,
		cache_write_5m    BIGINT       NOT NULL DEFAULT 0,
		cache_write_1h    BIGINT       NOT NULL DEFAULT 0,
		cost_raw          BIGINT       NOT NULL DEFAULT 0,
		created_at        BIGINT       NOT NULL,
		PRIMARY KEY (id),
		KEY idx_usage_workspace_time (workspace_id, time_created)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`,
	`CREATE TABLE IF NOT EXISTS fetch_meta (
		workspace_id VARCHAR(64) NOT NULL,
		last_page    INT         NOT NULL DEFAULT 0,
		updated_at   BIGINT      NOT NULL,
		PRIMARY KEY (workspace_id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`,
}

// Store 封装 MySQL 访问
type Store struct {
	db *sql.DB
}

// Open 用 DSN 连接 MySQL 并确保表结构存在。
// DSN 示例: user:pass@tcp(127.0.0.1:3306)/opencode_usage?charset=utf8mb4
func Open(dsn string) (*Store, error) {
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return nil, fmt.Errorf("解析 DSN: %w", err)
	}
	// 两台机器并发读写，连接池留足余量；SQLite 时代的单连接限制不再需要。
	db.SetMaxOpenConns(10)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(3 * time.Minute)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("连接 MySQL: %w", err)
	}
	for _, stmt := range schemaStatements {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			db.Close()
			return nil, fmt.Errorf("初始化表结构: %w", err)
		}
	}
	return &Store{db: db}, nil
}

// Close 关闭数据库
func (s *Store) Close() error { return s.db.Close() }

// Upsert 插入或更新一条记录（按 id 幂等）
func (s *Store) Upsert(ctx context.Context, r model.UsageRecord) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO usage_records (
	id, workspace_id, time_created, model, provider, session_id,
	input_tokens, output_tokens, reasoning_tokens,
	cache_read_tokens, cache_write_5m, cache_write_1h, cost_raw, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON DUPLICATE KEY UPDATE
	workspace_id    = VALUES(workspace_id),
	time_created    = VALUES(time_created),
	model           = VALUES(model),
	provider        = VALUES(provider),
	session_id      = VALUES(session_id),
	input_tokens    = VALUES(input_tokens),
	output_tokens   = VALUES(output_tokens),
	reasoning_tokens= VALUES(reasoning_tokens),
	cache_read_tokens = VALUES(cache_read_tokens),
	cache_write_5m  = VALUES(cache_write_5m),
	cache_write_1h  = VALUES(cache_write_1h),
	cost_raw        = VALUES(cost_raw)`,
		r.ID, r.WorkspaceID, r.TimeCreated, r.Model, r.Provider, r.SessionID,
		r.InputTokens, r.OutputTokens, r.ReasoningTokens,
		r.CacheReadTokens, r.CacheWrite5m, r.CacheWrite1h, r.Cost,
		time.Now().UnixMilli(),
	)
	return err
}

// bulkChunk 每条多行 INSERT 的行数。经 SSH 隧道写入时，逐行 Exec 的往返
// 延迟会把批量导入拖到不可用；合并成多行 VALUES 后往返次数降为 n/bulkChunk。
const bulkChunk = 500

// bulkUpsertCols 与 BulkUpsert 的列数保持一致。
const bulkUpsertCols = 14

// BulkUpsert 批量写入（单事务、多行 INSERT）
func (s *Store) BulkUpsert(ctx context.Context, records []model.UsageRecord) error {
	if len(records) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	now := time.Now().UnixMilli()
	var sb strings.Builder
	args := make([]any, 0, bulkChunk*bulkUpsertCols)

	for start := 0; start < len(records); start += bulkChunk {
		end := start + bulkChunk
		if end > len(records) {
			end = len(records)
		}
		sb.Reset()
		args = args[:0]
		sb.WriteString(`INSERT INTO usage_records (
	id, workspace_id, time_created, model, provider, session_id,
	input_tokens, output_tokens, reasoning_tokens,
	cache_read_tokens, cache_write_5m, cache_write_1h, cost_raw, created_at
) VALUES `)
		for i := start; i < end; i++ {
			if i > start {
				sb.WriteByte(',')
			}
			sb.WriteString("(?,?,?,?,?,?,?,?,?,?,?,?,?,?)")
			r := records[i]
			args = append(args,
				r.ID, r.WorkspaceID, r.TimeCreated, r.Model, r.Provider, r.SessionID,
				r.InputTokens, r.OutputTokens, r.ReasoningTokens,
				r.CacheReadTokens, r.CacheWrite5m, r.CacheWrite1h, r.Cost, now)
		}
		sb.WriteString(`
ON DUPLICATE KEY UPDATE
	model = VALUES(model), cost_raw = VALUES(cost_raw)`)
		if _, err := tx.ExecContext(ctx, sb.String(), args...); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Count 统计某 workspace 的记录数
func (s *Store) Count(ctx context.Context, workspaceID string) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM usage_records WHERE workspace_id = ?`, workspaceID).Scan(&n)
	return n, err
}

// All 查询某 workspace 全部记录（按时间升序）
func (s *Store) All(ctx context.Context, workspaceID string) ([]model.UsageRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, workspace_id, time_created, model, provider, session_id,
	input_tokens, output_tokens, reasoning_tokens,
	cache_read_tokens, cache_write_5m, cache_write_1h, cost_raw
FROM usage_records WHERE workspace_id = ? ORDER BY time_created ASC`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var records []model.UsageRecord
	for rows.Next() {
		var r model.UsageRecord
		if err := rows.Scan(&r.ID, &r.WorkspaceID, &r.TimeCreated, &r.Model, &r.Provider,
			&r.SessionID, &r.InputTokens, &r.OutputTokens, &r.ReasoningTokens,
			&r.CacheReadTokens, &r.CacheWrite5m, &r.CacheWrite1h, &r.Cost); err != nil {
			return nil, err
		}
		records = append(records, r)
	}
	return records, rows.Err()
}

// AllIDs 查询某 workspace 已入库的全部记录 id（用于增量去重判断）
func (s *Store) AllIDs(ctx context.Context, workspaceID string) (map[string]struct{}, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id FROM usage_records WHERE workspace_id = ?`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make(map[string]struct{})
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids[id] = struct{}{}
	}
	return ids, rows.Err()
}

// LatestTimeCreated 返回某 workspace 已入库记录的最大 time_created（毫秒）；
// 无记录时返回 0。新版 console API 记录 id 与旧 id 不同源，增量抓取
// 改为以时间戳为水位，避免历史数据被重复写入。
func (s *Store) LatestTimeCreated(ctx context.Context, workspaceID string) (int64, error) {
	var ts sql.NullInt64
	err := s.db.QueryRowContext(ctx,
		`SELECT MAX(time_created) FROM usage_records WHERE workspace_id = ?`, workspaceID).Scan(&ts)
	if err != nil {
		return 0, err
	}
	if !ts.Valid {
		return 0, nil
	}
	return ts.Int64, nil
}

// Query 按月x模型分组统计
func (s *Store) Query(ctx context.Context, workspaceID string) ([]struct {
	Month, Model    string
	Count           int64
	CostUSD         float64
	InputTokens     int64
	OutputTokens    int64
	ReasoningTokens int64
	CacheRead       int64
	CacheWrite5m    int64
	CacheWrite1h    int64
}, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT `+beijingMonthExpr+` AS month,
       model,
       COUNT(*),
       SUM(cost_raw)/1e8,
       SUM(input_tokens + cache_read_tokens + cache_write_5m + cache_write_1h),
       SUM(output_tokens),
       SUM(reasoning_tokens),
       SUM(cache_read_tokens),
       SUM(cache_write_5m),
       SUM(cache_write_1h)
FROM usage_records WHERE workspace_id = ?
GROUP BY month, model ORDER BY month DESC, 3 DESC`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []struct {
		Month, Model    string
		Count           int64
		CostUSD         float64
		InputTokens     int64
		OutputTokens    int64
		ReasoningTokens int64
		CacheRead       int64
		CacheWrite5m    int64
		CacheWrite1h    int64
	}
	for rows.Next() {
		var r struct {
			Month, Model    string
			Count           int64
			CostUSD         float64
			InputTokens     int64
			OutputTokens    int64
			ReasoningTokens int64
			CacheRead       int64
			CacheWrite5m    int64
			CacheWrite1h    int64
		}
		if err := rows.Scan(&r.Month, &r.Model, &r.Count, &r.CostUSD,
			&r.InputTokens, &r.OutputTokens, &r.ReasoningTokens,
			&r.CacheRead, &r.CacheWrite5m, &r.CacheWrite1h); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// CycleModelStats 按订阅周期窗口（sinceMs 毫秒）分组统计 per-model
func (s *Store) CycleModelStats(ctx context.Context, workspaceID string, sinceMs int64) ([]struct {
	Model           string
	Count           int64
	CostUSD         float64
	InputTokens     int64
	OutputTokens    int64
	ReasoningTokens int64
	CacheRead       int64
	CacheWrite5m    int64
	CacheWrite1h    int64
}, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT model,
       COUNT(*),
       SUM(cost_raw)/1e8,
       SUM(input_tokens + cache_read_tokens + cache_write_5m + cache_write_1h),
       SUM(output_tokens),
       SUM(reasoning_tokens),
       SUM(cache_read_tokens),
       SUM(cache_write_5m),
       SUM(cache_write_1h)
FROM usage_records WHERE workspace_id = ? AND time_created >= ?
GROUP BY model ORDER BY 2 DESC`, workspaceID, sinceMs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []struct {
		Model           string
		Count           int64
		CostUSD         float64
		InputTokens     int64
		OutputTokens    int64
		ReasoningTokens int64
		CacheRead       int64
		CacheWrite5m    int64
		CacheWrite1h    int64
	}
	for rows.Next() {
		var r struct {
			Model           string
			Count           int64
			CostUSD         float64
			InputTokens     int64
			OutputTokens    int64
			ReasoningTokens int64
			CacheRead       int64
			CacheWrite5m    int64
			CacheWrite1h    int64
		}
		if err := rows.Scan(&r.Model, &r.Count, &r.CostUSD, &r.InputTokens, &r.OutputTokens, &r.ReasoningTokens, &r.CacheRead, &r.CacheWrite5m, &r.CacheWrite1h); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// CycleDeepseekSplit 按订阅周期窗口拆分 deepseek 各模型的峰/谷用量。
// 峰时定义同 DeepseekPeak：北京时间周一至周五 09-12 / 14-18。
// 返回每行一个 (model, isPeak) 组合，非 deepseek 模型 isPeak 恒为 0。
func (s *Store) CycleDeepseekSplit(ctx context.Context, workspaceID string, sinceMs int64) ([]struct {
	Model       string
	IsPeak      int64
	Count       int64
	CostUSD     float64
	InputTokens int64
}, error) {
	const tzShift = 28800000 // +8h(ms)，换算北京时间
	beijingDT := `DATE_ADD('1970-01-01 00:00:00', INTERVAL ((time_created + ?) DIV 1000) SECOND)`
	rows, err := s.db.QueryContext(ctx, `
SELECT model,
  (DAYOFWEEK(`+beijingDT+`) BETWEEN 2 AND 6
    AND HOUR(`+beijingDT+`) IN (9,10,11,14,15,16,17)) AS is_peak,
  COUNT(*),
  SUM(cost_raw)/1e8,
  SUM(input_tokens + cache_read_tokens + cache_write_5m + cache_write_1h)
FROM usage_records WHERE workspace_id = ? AND time_created >= ? AND model LIKE 'deepseek%'
GROUP BY model, is_peak`, tzShift, tzShift, workspaceID, sinceMs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []struct {
		Model       string
		IsPeak      int64
		Count       int64
		CostUSD     float64
		InputTokens int64
	}
	for rows.Next() {
		var r struct {
			Model       string
			IsPeak      int64
			Count       int64
			CostUSD     float64
			InputTokens int64
		}
		if err := rows.Scan(&r.Model, &r.IsPeak, &r.Count, &r.CostUSD, &r.InputTokens); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// QueryRow 执行单值聚合查询（agg 为 MIN/MAX 等），写入 dest
func (s *Store) QueryRow(ctx context.Context, workspaceID, agg string, dest *int64) error {
	return s.db.QueryRowContext(ctx,
		`SELECT `+agg+`(time_created) FROM usage_records WHERE workspace_id = ?`, workspaceID).Scan(dest)
}

// CountAll 统计某 workspace 的记录数（写入 dest）
func (s *Store) CountAll(ctx context.Context, workspaceID string, dest *int64) error {
	return s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM usage_records WHERE workspace_id = ?`, workspaceID).Scan(dest)
}

// MonthStats 按月分组统计
func (s *Store) MonthStats(ctx context.Context, workspaceID string) ([]struct {
	Month           string
	Count           int64
	CostUSD         float64
	InputTokens     int64
	OutputTokens    int64
	ReasoningTokens int64
}, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT `+beijingMonthExpr+` AS month,
       COUNT(*),
       SUM(cost_raw)/1e8,
       SUM(input_tokens + cache_read_tokens + cache_write_5m + cache_write_1h),
       SUM(output_tokens),
       SUM(reasoning_tokens)
FROM usage_records WHERE workspace_id = ?
GROUP BY month ORDER BY month DESC`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []struct {
		Month           string
		Count           int64
		CostUSD         float64
		InputTokens     int64
		OutputTokens    int64
		ReasoningTokens int64
	}
	for rows.Next() {
		var r struct {
			Month           string
			Count           int64
			CostUSD         float64
			InputTokens     int64
			OutputTokens    int64
			ReasoningTokens int64
		}
		if err := rows.Scan(&r.Month, &r.Count, &r.CostUSD,
			&r.InputTokens, &r.OutputTokens, &r.ReasoningTokens); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ModelStats 按模型分组统计（调用次数降序）
func (s *Store) ModelStats(ctx context.Context, workspaceID string) ([]struct {
	Model           string
	Count           int64
	CostUSD         float64
	InputTokens     int64
	OutputTokens    int64
	ReasoningTokens int64
}, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT model,
       COUNT(*),
       SUM(cost_raw)/1e8,
       SUM(input_tokens + cache_read_tokens + cache_write_5m + cache_write_1h),
       SUM(output_tokens),
       SUM(reasoning_tokens)
FROM usage_records WHERE workspace_id = ?
GROUP BY model ORDER BY 2 DESC`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []struct {
		Model           string
		Count           int64
		CostUSD         float64
		InputTokens     int64
		OutputTokens    int64
		ReasoningTokens int64
	}
	for rows.Next() {
		var r struct {
			Model           string
			Count           int64
			CostUSD         float64
			InputTokens     int64
			OutputTokens    int64
			ReasoningTokens int64
		}
		if err := rows.Scan(&r.Model, &r.Count, &r.CostUSD,
			&r.InputTokens, &r.OutputTokens, &r.ReasoningTokens); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// CacheStats 按月统计缓存读写 tokens
func (s *Store) CacheStats(ctx context.Context, workspaceID string) ([]struct {
	Month        string
	Count        int64
	InputTokens  int64
	CacheRead    int64
	CacheWrite5m int64
	CacheWrite1h int64
}, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT `+beijingMonthExpr+` AS month,
       COUNT(*),
       SUM(input_tokens),
       SUM(cache_read_tokens),
       SUM(cache_write_5m),
       SUM(cache_write_1h)
FROM usage_records WHERE workspace_id = ?
GROUP BY month ORDER BY month DESC`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []struct {
		Month        string
		Count        int64
		InputTokens  int64
		CacheRead    int64
		CacheWrite5m int64
		CacheWrite1h int64
	}
	for rows.Next() {
		var r struct {
			Month        string
			Count        int64
			InputTokens  int64
			CacheRead    int64
			CacheWrite5m int64
			CacheWrite1h int64
		}
		if err := rows.Scan(&r.Month, &r.Count, &r.InputTokens,
			&r.CacheRead, &r.CacheWrite5m, &r.CacheWrite1h); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// DailyModelRow 每天x模型分组统计行，IsSubtotal 为 true 时表示某日小计行
// （Model 为空，各项为当日汇总）。
type DailyModelRow struct {
	Day, Model      string
	Count           int64
	CostUSD         float64
	InputTokens     int64
	OutputTokens    int64
	ReasoningTokens int64
	CacheRead       int64
	CacheWrite5m    int64
	CacheWrite1h    int64
	IsSubtotal      bool
	// UsedPercent 当日该模型成本 / 该模型月额度 × 100（小计行为当日各模型占比之和，
	// 与满额预估页“已用百分比”同口径）。由 server 侧按额度回填，store 不负责计算。
	UsedPercent float64
}

// DailyModelStats 按指定月份(YYYY-MM，北京时间)的每天x模型分组统计
func (s *Store) DailyModelStats(ctx context.Context, workspaceID, monthPrefix string) ([]DailyModelRow, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT `+beijingDayExpr+` AS day,
       model,
       COUNT(*),
       SUM(cost_raw)/1e8,
       SUM(input_tokens + cache_read_tokens + cache_write_5m + cache_write_1h),
       SUM(output_tokens),
       SUM(reasoning_tokens),
       SUM(cache_read_tokens),
       SUM(cache_write_5m),
       SUM(cache_write_1h)
FROM usage_records WHERE workspace_id = ? AND `+beijingDayExpr+` LIKE CONCAT(?, '%')
GROUP BY day, model ORDER BY day DESC, 3 DESC`, workspaceID, monthPrefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DailyModelRow
	for rows.Next() {
		var r DailyModelRow
		if err := rows.Scan(&r.Day, &r.Model, &r.Count, &r.CostUSD,
			&r.InputTokens, &r.OutputTokens, &r.ReasoningTokens,
			&r.CacheRead, &r.CacheWrite5m, &r.CacheWrite1h); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// DayModelCosts 统计某天（北京时间 YYYY-MM-DD，与 DailyModelStats 同口径）各模型成本（美元）。
// 用于与「每日」页签同一口径计算当日已用百分比（按模型额度加权）。
func (s *Store) DayModelCosts(ctx context.Context, workspaceID, day string) ([]struct {
	Model   string
	CostUSD float64
}, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT model, SUM(cost_raw)/1e8 FROM usage_records
WHERE workspace_id = ? AND `+beijingDayExpr+` = ?
GROUP BY model`, workspaceID, day)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []struct {
		Model   string
		CostUSD float64
	}
	for rows.Next() {
		var r struct {
			Model   string
			CostUSD float64
		}
		if err := rows.Scan(&r.Model, &r.CostUSD); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// WithDailySubtotals 在每天x模型行之间插入每日小计行（IsSubtotal=true，紧随当日各模型行之后）。
// 输入须按 day 聚合（如 DailyModelStats 的 day DESC 输出），空输入返回空。
func WithDailySubtotals(rows []DailyModelRow) []DailyModelRow {
	if len(rows) == 0 {
		return rows
	}
	out := make([]DailyModelRow, 0, len(rows)+len(rows)/3+1)
	var curDay string
	var sCnt, sIn, sOut, sReason, sCacheR, sCacheW5, sCacheW1 int64
	var sCost, sPct float64
	flush := func() {
		if curDay == "" {
			return
		}
		out = append(out, DailyModelRow{
			Day: curDay, Count: sCnt, CostUSD: sCost,
			InputTokens: sIn, OutputTokens: sOut, ReasoningTokens: sReason,
			CacheRead: sCacheR, CacheWrite5m: sCacheW5, CacheWrite1h: sCacheW1,
			IsSubtotal: true, UsedPercent: sPct,
		})
	}
	for _, r := range rows {
		if r.IsSubtotal {
			continue
		}
		if r.Day != curDay {
			flush()
			curDay = r.Day
			sCnt, sCost, sIn, sOut, sReason, sCacheR, sCacheW5, sCacheW1, sPct = 0, 0, 0, 0, 0, 0, 0, 0, 0
		}
		sCnt += r.Count
		sCost += r.CostUSD
		sIn += r.InputTokens
		sOut += r.OutputTokens
		sReason += r.ReasoningTokens
		sCacheR += r.CacheRead
		sCacheW5 += r.CacheWrite5m
		sCacheW1 += r.CacheWrite1h
		sPct += r.UsedPercent
		out = append(out, r)
	}
	flush()
	return out
}

// DeepseekPeak 统计 deepseek 模型自 startDay(北京时间 YYYY-MM-DD) 起，
// 每天按峰时段与谷时段拆分。
// 峰时定义（文档 https://opencode.ai/docs/zh-cn/go/）：周一至周五 01:00-04:00 / 06:00-10:00 UTC，
// 即北京时间 09:00-12:00 / 14:00-18:00；周末全天为谷时。
func (s *Store) DeepseekPeak(ctx context.Context, workspaceID, startDay string) ([]struct {
	Day                   string
	Total                 int64
	PeakCalls             int64
	PeakCost              float64
	PeakInput, PeakOutput int64
	OffCalls              int64
	OffCost               float64
	OffInput, OffOutput   int64
}, error) {
	const tzShift = 28800000 // +8h(ms)，换算北京时间
	beijingDT := `DATE_ADD('1970-01-01 00:00:00', INTERVAL ((time_created + ?) DIV 1000) SECOND)`
	rows, err := s.db.QueryContext(ctx, `
WITH t AS (
  SELECT
    DATE_FORMAT(`+beijingDT+`, '%Y-%m-%d') AS day,
    (DAYOFWEEK(`+beijingDT+`) BETWEEN 2 AND 6
      AND HOUR(`+beijingDT+`) IN (9,10,11,14,15,16,17)) AS is_peak,
    cost_raw,
    input_tokens + cache_read_tokens + cache_write_5m + cache_write_1h AS input_all,
    output_tokens
  FROM usage_records
  WHERE workspace_id = ? AND model LIKE 'deepseek%'
    AND DATE_FORMAT(`+beijingDT+`, '%Y-%m-%d') >= ?
)
SELECT day,
  COUNT(*),
  SUM(CASE WHEN is_peak THEN 1 ELSE 0 END),
  SUM(CASE WHEN is_peak THEN cost_raw ELSE 0 END)/1e8,
  SUM(CASE WHEN is_peak THEN input_all ELSE 0 END),
  SUM(CASE WHEN is_peak THEN output_tokens ELSE 0 END),
  SUM(CASE WHEN is_peak THEN 0 ELSE 1 END),
  SUM(CASE WHEN is_peak THEN 0 ELSE cost_raw END)/1e8,
  SUM(CASE WHEN is_peak THEN 0 ELSE input_all END),
  SUM(CASE WHEN is_peak THEN 0 ELSE output_tokens END)
FROM t GROUP BY day ORDER BY day DESC`, tzShift, tzShift, tzShift, workspaceID, tzShift, startDay)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []struct {
		Day                   string
		Total                 int64
		PeakCalls             int64
		PeakCost              float64
		PeakInput, PeakOutput int64
		OffCalls              int64
		OffCost               float64
		OffInput, OffOutput   int64
	}
	for rows.Next() {
		var r struct {
			Day                   string
			Total                 int64
			PeakCalls             int64
			PeakCost              float64
			PeakInput, PeakOutput int64
			OffCalls              int64
			OffCost               float64
			OffInput, OffOutput   int64
		}
		if err := rows.Scan(&r.Day, &r.Total, &r.PeakCalls, &r.PeakCost,
			&r.PeakInput, &r.PeakOutput, &r.OffCalls, &r.OffCost,
			&r.OffInput, &r.OffOutput); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetLastPage 读取上次抓到的页数（断点续传）
func (s *Store) GetLastPage(ctx context.Context, workspaceID string) (int, error) {
	var page int
	err := s.db.QueryRowContext(ctx,
		`SELECT last_page FROM fetch_meta WHERE workspace_id = ?`, workspaceID).Scan(&page)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	return page, err
}

// SetLastPage 记录已抓页数
func (s *Store) SetLastPage(ctx context.Context, workspaceID string, page int) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO fetch_meta (workspace_id, last_page, updated_at) VALUES (?, ?, ?)
ON DUPLICATE KEY UPDATE last_page = VALUES(last_page), updated_at = VALUES(updated_at)`,
		workspaceID, page, time.Now().UnixMilli())
	return err
}
