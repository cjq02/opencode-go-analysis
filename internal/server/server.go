package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log"
	"math/rand/v2"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"opencode-go-analysis/internal/api"
	"opencode-go-analysis/internal/envfile"
	"opencode-go-analysis/internal/format"
	"opencode-go-analysis/internal/model"
	"opencode-go-analysis/internal/quota"
	"opencode-go-analysis/internal/store"
	"opencode-go-analysis/internal/subscription"
	"opencode-go-analysis/web"
)

// TABLE_OFFSET 表格高度偏移常量：表格高度 = 100vh - TABLE_OFFSET
const TABLE_OFFSET = "280px"

// 页面展示用的时间布局：纯日期用于标签/文件名，到时分用于满额预估标题。
const (
	dateLayout     = "2006-01-02"
	dateTimeLayout = "2006-01-02 15:04"
)

// DefaultFetchInterval 是服务运行期间的增量抓取周期（-fetch-interval 覆盖，0 关闭）。
// 目的仅防 30 天保留期缺口：本进程不在线的时间段不抓取。
const DefaultFetchInterval = 5 * time.Minute

// quotaRefreshEvery 是额度的独立刷新周期：quota 抓的是文档 HTML（按天变化），
// 不能跟随用量抓取的高频周期。
const quotaRefreshEvery = 24 * time.Hour

// beijingTZ 是统计口径使用的北京时间（UTC+8），与 SQL 里的 +28800000ms 保持一致。
var beijingTZ = time.FixedZone("CST", 8*3600)

// beijingDay 返回给定时刻在北京时间下的 YYYY-MM-DD。
func beijingDay(t time.Time) string { return t.In(beijingTZ).Format("2006-01-02") }

// scheduledFetchTimeout 限制单次定时抓取的总时长（首次全量可能较久）。
const scheduledFetchTimeout = 30 * time.Minute

// fetchBackoffCap 是鉴权失败（cookie 过期）时的最大退避间隔，避免每周期重撞上游。
const fetchBackoffCap = 30 * time.Minute

// errNoCookie 表示未配置 OPENCODE_COOKIE（属配置问题，不是上游故障）。
var errNoCookie = errors.New("OPENCODE_COOKIE not set")

// FetchInfo 是最近一次增量抓取的结果，用于页面展示与排障。
type FetchInfo struct {
	At     time.Time
	Added  int64
	Total  int64
	Err    string
	Source string // "scheduled" 或 "manual"，页面据此区分错误文案
}

// Server 封装本地动态服务的全部状态与路由
type Server struct {
	st               *store.Store
	tmpl             *template.Template
	ws               string
	dailyMonDefault  string
	peakStartDefault string
	fetchMu          sync.Mutex
	fetchEvery       time.Duration // 定时抓取周期；0 表示关闭
	readOnly         bool          // 只读模式：不抓取用量（不写库），仅读共享库
	fetchInfoMu      sync.RWMutex
	fetchInfo        FetchInfo
	events           *sseHub
	// nextFetchAt 是下次定时抓取的 Unix 毫秒时间戳；0 表示未启用定时抓取。
	nextFetchAt atomic.Int64
}

// noNextFetch 是“未启用定时抓取”的哨兵值（与“已到点/正在抓取”的 0 区分）。
const noNextFetch int64 = -1

// setNextFetchAt 记录下次定时抓取时刻；零值表示清空（未启用）。
func (s *Server) setNextFetchAt(t time.Time) {
	if t.IsZero() {
		s.nextFetchAt.Store(0)
		return
	}
	s.nextFetchAt.Store(t.UnixMilli())
}

// nextFetchInMs 返回距下次定时抓取的剩余毫秒数：
// 未启用（只读 / fetch-interval=0）返回 noNextFetch；已到点或正在抓取返回 0。
func (s *Server) nextFetchInMs() int64 {
	ms := s.nextFetchAt.Load()
	if ms == 0 {
		return noNextFetch
	}
	d := time.Until(time.UnixMilli(ms))
	if d < 0 {
		return 0
	}
	return d.Milliseconds()
}

// New 创建 Server，连接 MySQL 并解析模板。
// fetchEvery 为服务运行期间的增量抓取周期，0 表示不启动定时抓取。
// readOnly 为真时完全不抓取（启动/定时/手动均禁用），只读共享库。
func New(dsn, ws, dailyMon, peakStart string, fetchEvery time.Duration, readOnly bool) (*Server, error) {
	if dailyMon == "" {
		dailyMon = time.Now().In(beijingTZ).Format("2006-01")
	}
	st, err := store.Open(dsn)
	if err != nil {
		return nil, err
	}
	// 额度与订阅不再在此预取：由 Run 启动的首轮抓取统一负责，
	// 避免启动时与定时任务重复打上游（见 startFetchLoop）。
	tmpl := template.Must(template.New("site").Funcs(template.FuncMap{
		"thousands":  format.Thousands,
		"thousandsF": format.ThousandsF,
		"per100MIn":  format.Per100MIn,
		"compact":    format.CompactTokens,
		"remainDays": format.RemainDays,
		"resetIn":    format.ResetIn,
		"add":        func(a, b int64) int64 { return a + b },
		"sub":        func(a, b float64) float64 { return a - b },
		"cachePct": func(inp, rd, w5, w1 int64) float64 {
			c := rd + w5 + w1
			sum := inp + c
			if sum == 0 {
				return 0
			}
			return float64(c) / float64(sum) * 100
		},
		"peakPct": func(total, peak int64) float64 {
			if total == 0 {
				return 0
			}
			return float64(peak) / float64(total) * 100
		},
		"offPct": func(total, off int64) float64 {
			if total == 0 {
				return 0
			}
			return float64(off) / float64(total) * 100
		},
	}).Parse(web.IndexHTML))
	return &Server{st: st, tmpl: tmpl, ws: ws, dailyMonDefault: dailyMon, peakStartDefault: peakStart, fetchEvery: fetchEvery, readOnly: readOnly, events: newSSEHub()}, nil
}

// Close 关闭数据库
func (s *Server) Close() error { return s.st.Close() }

// Handler 返回已注册路由的 http.Handler
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleRoot)
	mux.HandleFunc("/favicon.svg", s.handleFavicon)
	mux.HandleFunc("/favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/favicon.svg", http.StatusMovedPermanently)
	})
	mux.HandleFunc("/api/meta", s.handleMeta)
	mux.HandleFunc("/api/month", s.handleMonth)
	mux.HandleFunc("/api/model", s.handleModel)
	mux.HandleFunc("/api/fetch", s.handleFetch)
	mux.HandleFunc("/api/quota", s.handleQuota)
	mux.HandleFunc("/api/quota/refresh", s.handleQuotaRefresh)
	mux.HandleFunc("/api/subscription", s.handleSubscription)
	mux.HandleFunc("/api/subscription/refresh", s.handleSubscriptionRefresh)
	mux.HandleFunc("/api/events", s.handleEvents)
	return mux
}

// Run 启动监听，并在服务运行期间按周期做增量抓取（进程退出即停止）。
func (s *Server) Run(addr string) error {
	s.startFetchLoop()
	log.Printf("listening on %s", addr)
	return http.ListenAndServe(addr, s.Handler())
}

// startFetchLoop 只在服务运行期间定时抓取：
// 启动先抓一次（补齐上次退出后的新增、填充额度与订阅），之后按 fetchEvery 周期执行。
// 用墙钟判断是否到点（不是 time.Sleep 一睡到底），因此：
//   - 系统睡眠跨过截止时间后，醒来最多一个 poll 就补抓一次，且只补一次；
//   - 时钟被 NTP 回拨时立即重排，不会长时间不抓。
//
// fetchEvery<=0 时只保留启动那一次。
func (s *Server) startFetchLoop() {
	if s.readOnly {
		log.Printf("只读模式（OPENCODE_READONLY）：不抓取用量，仅读共享库")
		go s.readOnlyMetaLoop()
		return
	}
	if s.fetchEvery <= 0 {
		log.Printf("定时抓取已关闭（-fetch-interval=0），仅在启动时抓取一次")
	} else {
		log.Printf("定时抓取已启用：每 %s 一次（仅在本服务运行期间生效）", s.fetchEvery)
	}
	poll := pollFor(s.fetchEvery)
	go func() {
		nextAt := time.Now() // 启动后立即抓一次
		if s.fetchEvery > 0 {
			s.setNextFetchAt(nextAt) // 仅周期模式对外暴露“下次刷新”
		}
		lastWall := time.Now()
		fails := 0
		for {
			now := time.Now()
			// 墙钟回拨（NTP/手动改时间）：立即重排，避免按旧截止时间空等。
			if now.UnixNano() < lastWall.UnixNano() {
				nextAt = now
				if s.fetchEvery > 0 {
					s.setNextFetchAt(nextAt)
				}
			}
			lastWall = now
			if now.UnixNano() < nextAt.UnixNano() {
				// 到点前最多睡一个 poll；临近 nextAt 时按剩余时间精准醒来，
				// 避免倒计时归零后还要多等最多 30s 才真正开始抓取。
				wait := time.Until(nextAt)
				if wait > poll {
					wait = poll
				}
				if wait > 0 {
					time.Sleep(wait)
				}
				continue
			}

			err := s.scheduledFetch()
			if s.fetchEvery <= 0 {
				if err != nil {
					log.Printf("启动抓取失败: %v", err)
				}
				s.publishLive()
				return
			}
			switch {
			case err == nil:
				fails = 0
				nextAt = time.Now().Add(jitter(s.fetchEvery))
			case isAuthError(err):
				// cookie 过期等鉴权问题：指数退避，别每周期重撞。
				fails++
				nextAt = time.Now().Add(fetchBackoff(s.fetchEvery, fails))
				log.Printf("定时抓取失败（鉴权，连续 %d 次），%s 后重试: %v", fails, time.Until(nextAt).Round(time.Second), err)
			default:
				// 网络/超时等瞬时错误（如睡眠醒来 Wi-Fi 未就绪）：保持正常节奏。
				fails = 0
				nextAt = time.Now().Add(jitter(s.fetchEvery))
				log.Printf("定时抓取失败（瞬时错误），%s 后按原节奏重试: %v", s.fetchEvery, err)
			}
			// 先写入下一次时刻再广播，保证 SSE 里的 nextInMs 是下一轮而不是 0。
			s.setNextFetchAt(nextAt)
			s.publishLive()
		}
	}()
}

// pollFor 是调度器检查“是否到点”的粒度：最多 30s，也不超过周期的 1/4。
// 睡眠跨过截止时间后，最多一个 poll 就能发现并补抓。
func pollFor(interval time.Duration) time.Duration {
	const maxPoll = 30 * time.Second
	p := interval / 4
	if interval <= 0 {
		return maxPoll
	}
	if p > maxPoll {
		p = maxPoll
	}
	if p < time.Second {
		p = time.Second
	}
	return p
}

// isAuthError 判断是否为鉴权类错误（cookie 过期/未配置），这类错误才值得长退避。
func isAuthError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errNoCookie) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "unauthorized") || strings.Contains(msg, "cookie expired")
}

// scheduledFetch 执行一次定时抓取。与手动抓取共用 fetchMu，重叠时跳过本轮。
func (s *Server) scheduledFetch() error {
	if !s.fetchMu.TryLock() {
		log.Printf("定时抓取跳过本轮：已有抓取在进行中")
		return nil
	}
	defer s.fetchMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), scheduledFetchTimeout)
	defer cancel()

	start := time.Now()
	added, total, err := s.runFetch(ctx, "scheduled")
	if err != nil {
		return err
	}
	log.Printf("定时抓取完成：新增 %d 条，共 %d 条，耗时 %s", added, total, time.Since(start).Round(time.Second))
	return nil
}

// fetchBackoff 对鉴权类连续失败做指数退避，封顶 fetchBackoffCap。
func fetchBackoff(every time.Duration, fails int) time.Duration {
	d := every
	for i := 1; i < fails && d < fetchBackoffCap; i++ {
		d *= 2
	}
	if d > fetchBackoffCap {
		d = fetchBackoffCap
	}
	return d
}

// jitter 在周期上叠加 0~10% 抖动，避免多实例或重连后同时打上游。
func jitter(d time.Duration) time.Duration {
	if d <= 0 {
		return d
	}
	return d + time.Duration(rand.Int64N(int64(d/10)+1))
}

func (s *Server) setFetchInfo(fi FetchInfo) {
	s.fetchInfoMu.Lock()
	s.fetchInfo = fi
	s.fetchInfoMu.Unlock()
}

func (s *Server) fetchInfoSnapshot() FetchInfo {
	s.fetchInfoMu.RLock()
	defer s.fetchInfoMu.RUnlock()
	return s.fetchInfo
}

// fetchStatusText 生成页面上的“上次增量抓取”提示；从未抓取时返回空串。
func (s *Server) fetchStatusText() string {
	fi := s.fetchInfoSnapshot()
	if fi.At.IsZero() {
		return ""
	}
	if fi.Err != "" {
		return fmt.Sprintf("上次增量抓取 %s 失败：%s", fi.At.Format("15:04"), fi.Err)
	}
	return fmt.Sprintf("上次增量抓取 %s：新增 %d 条", fi.At.Format("15:04"), fi.Added)
}

// handleFavicon 输出内嵌的站点图标（web/favicon.svg）。
func (s *Server) handleFavicon(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(web.FaviconSVG)
}

func (s *Server) handleRoot(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	dm := r.URL.Query().Get("month")
	if dm == "" {
		dm = s.dailyMonDefault
	}
	ps := r.URL.Query().Get("peak-start")
	if ps == "" {
		ps = s.peakStartDefault
	}
	data := s.buildData(r.Context(), dm, ps)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.tmpl.Execute(w, data); err != nil {
		log.Printf("render: %v", err)
	}
}

func (s *Server) handleMeta(w http.ResponseWriter, r *http.Request)  { s.serveJSON(w, r, "meta") }
func (s *Server) handleMonth(w http.ResponseWriter, r *http.Request) { s.serveJSON(w, r, "month") }
func (s *Server) handleModel(w http.ResponseWriter, r *http.Request) { s.serveJSON(w, r, "model") }

func (s *Server) serveJSON(w http.ResponseWriter, r *http.Request, kind string) {
	ctx := r.Context()
	w.Header().Set("Content-Type", "application/json")
	var v any
	switch kind {
	case "meta":
		var total int64
		_ = s.st.CountAll(ctx, s.ws, &total)
		v = map[string]any{"total": total, "total_fmt": format.Thousands(total)}
	case "month":
		rows, _ := s.st.MonthStats(ctx, s.ws)
		v = rows
	case "model":
		rows, _ := s.st.ModelStats(ctx, s.ws)
		v = rows
	default:
		v = map[string]string{"ok": "true"}
	}
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) handleFetch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.readOnly {
		http.Error(w, `{"error":"read-only mode: fetch disabled"}`, http.StatusForbidden)
		return
	}
	if !s.fetchMu.TryLock() {
		http.Error(w, `{"error":"fetch already running"}`, http.StatusTooManyRequests)
		return
	}
	defer s.fetchMu.Unlock()

	// 抓取期间页面可能因 SSE 事件整页刷新，r.Context() 随之取消会让 DB 读取
	// 报 "context canceled" 并留下半截数据；用独立上下文跑完整轮。
	ctx, cancel := context.WithTimeout(context.Background(), scheduledFetchTimeout)
	defer cancel()
	added, total, err := s.runFetch(ctx, "manual")
	s.publishLive()
	if err != nil {
		log.Printf("增量抓取失败: %v", err)
		status := http.StatusBadGateway
		if errors.Is(err, errNoCookie) {
			status = http.StatusInternalServerError
		}
		http.Error(w, fmt.Sprintf(`{"error":%q}`, err.Error()), status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"added": added, "total": total})
}

// readOnlyMetaLoop 只刷新额度/订阅/月明细（页面渲染需要），不抓取用量记录。
// 否则只读机器上的满额预估与订阅区间会一直是空的。
func (s *Server) readOnlyMetaLoop() {
	for {
		ctx, cancel := context.WithTimeout(context.Background(), scheduledFetchTimeout)
		if err := s.refreshMeta(ctx); err != nil && !errors.Is(err, errNoCookie) {
			log.Printf("只读模式元数据刷新失败: %v", err)
		}
		cancel()
		if s.fetchEvery <= 0 {
			return
		}
		time.Sleep(s.fetchEvery)
	}
}

// refreshMeta 刷新额度（按独立周期）、订阅与月明细，返回 errNoCookie 表示缺少 cookie。
// 用量抓取之外的三项都集中在这里，只读模式复用同一套逻辑。
func (s *Server) refreshMeta(ctx context.Context) error {
	_ = envfile.Load(".env")
	// 额度抓的是文档 HTML，不需要 cookie，先按独立周期刷新。
	if q, qerr := fetchQuotaIfStale(ctx); qerr != nil {
		log.Printf("quota fetch failed, keep current: %v", qerr)
	} else if q != nil {
		log.Printf("quota refreshed on fetch: 5h $%.0f / weekly $%.0f / monthly $%.0f", q.FiveHour, q.Weekly, q.Monthly)
	}
	cookie := os.Getenv("OPENCODE_COOKIE")
	if cookie == "" {
		return errNoCookie
	}
	if sub, err := subscription.Fetch(ctx, cookie, s.ws); err == nil {
		subMu.Lock()
		currentSub = &sub
		subMu.Unlock()
		log.Printf("subscription refreshed on fetch: month $%.2f/$%.2f (%.1f%%)", sub.Monthly.UsedUSD, sub.Monthly.LimitUSD, sub.Monthly.UsedPercent)
	} else {
		log.Printf("subscription fetch on incremental failed, keep current: %v", err)
	}
	if bd, err := subscription.FetchBreakdown(ctx, cookie, s.ws, "monthly"); err == nil {
		monthlyBDMu.Lock()
		currentMonthlyBD = &bd
		monthlyBDMu.Unlock()
		log.Printf("subscription breakdown refreshed: monthly $%.2f rows %d", float64(bd.Usage)/1e8, len(bd.Rows))
	} else {
		log.Printf("subscription breakdown refresh failed: %v", err)
	}
	return nil
}

// runFetch 执行一次增量抓取，并顺带刷新订阅与（按独立周期的）额度。
// 手动抓取与定时抓取共用；调用方必须持有 fetchMu 保证串行。
func (s *Server) runFetch(ctx context.Context, source string) (added, total int64, err error) {
	start := time.Now()
	defer func() {
		fi := FetchInfo{At: start, Added: added, Total: total, Source: source}
		if err != nil {
			fi.Err = err.Error()
		}
		s.setFetchInfo(fi)
	}()

	if err := s.refreshMeta(ctx); err != nil {
		return 0, 0, err
	}
	known, err := s.st.AllIDs(ctx, s.ws)
	if err != nil {
		return 0, 0, fmt.Errorf("read db failed: %w", err)
	}
	before := int64(len(known))
	// 新版 console API 记录 id 与旧 id 不同源，按时间戳水位做增量：
	// 记录按 createdAt 倒序返回，遇到不晚于水位的记录即可停止。
	watermark, err := s.st.LatestTimeCreated(ctx, s.ws)
	if err != nil {
		return 0, 0, fmt.Errorf("read db failed: %w", err)
	}
	// 数据源是 /console/api/request-logs，只保留 RetentionDays 天；
	// 水位掉出窗口就补不回来，必须显式告警而不是静默漏数。
	if msg := api.CheckRetentionGap(watermark); msg != "" {
		log.Print(msg)
	}
	// refreshMeta 已确认 cookie 存在（缺失时提前返回 errNoCookie）。
	cookie := os.Getenv("OPENCODE_COOKIE")
	client := api.New(cookie, s.ws)
	err = client.FetchUsagePages(ctx, s.ws, func(page int, recs []model.UsageRecord) (stop bool) {
		// 即使 stop=true（已追平历史）也必须写入 fresh —— 半页新记录不能丢。
		fresh, stop := api.SplitFreshPage(watermark, known, recs)
		if len(fresh) > 0 {
			if err := s.st.BulkUpsert(ctx, fresh); err != nil {
				log.Printf("bulk upsert failed (page %d, %d recs): %v", page, len(fresh), err)
			}
		}
		return stop
	})
	if err != nil {
		return 0, 0, err
	}
	_ = s.st.CountAll(ctx, s.ws, &total)
	added = total - before
	if added < 0 {
		added = 0
	}
	return added, total, nil
}

// fetchQuotaIfStale 在额度超过 quotaRefreshEvery 未刷新时抓一次；返回 nil 表示本轮跳过。
func fetchQuotaIfStale(ctx context.Context) (*quota.Quota, error) {
	quotaMu.RLock()
	stale := quotaFetchedAt.IsZero() || time.Since(quotaFetchedAt) >= quotaRefreshEvery
	quotaMu.RUnlock()
	if !stale {
		return nil, nil
	}
	q, err := quota.Fetch(ctx)
	if err != nil {
		quotaMu.Lock()
		quotaFetchErr = err
		quotaFetchErrAt = time.Now()
		quotaMu.Unlock()
		return nil, err
	}
	quotaMu.Lock()
	currentQuota = q
	quotaFetchedAt = time.Now()
	quotaFetchErr = nil
	quotaFetchErrAt = time.Time{}
	quotaMu.Unlock()
	return &q, nil
}

// setQuotaFetchError 记录手动刷新额度的失败，供页面“周期额度”标识使用。
func setQuotaFetchError(err error) {
	quotaMu.Lock()
	quotaFetchErr = err
	quotaFetchErrAt = time.Now()
	quotaMu.Unlock()
}

// quotaAlertText 返回“周期额度”的健康提示；空串表示正常。
// 失败/兜底必须显式可见，否则解析失效时页面只是悄悄显示 $60，用户无法及时发现。
func quotaAlertText(fallback int, fetchedAt time.Time, lastErr error, lastErrAt time.Time, now time.Time) string {
	switch {
	case lastErr != nil:
		msg := lastErr.Error()
		if r := []rune(msg); len(r) > 80 {
			msg = string(r[:80]) + "…"
		}
		return fmt.Sprintf("⚠ 额度刷新失败（%s）：%s；显示上次成功值", lastErrAt.Format("15:04"), msg)
	case fetchedAt.IsZero():
		return "⚠ 额度尚未成功获取，当前为内置兜底值"
	case fallback > 0:
		return fmt.Sprintf("⚠ %d 个模型未取到额度，显示 $60 兜底值", fallback)
	case now.Sub(fetchedAt) >= quotaRefreshEvery:
		return fmt.Sprintf("⚠ 额度已超过 24h 未更新（上次 %s）", fetchedAt.Format("15:04"))
	default:
		return ""
	}
}

// 额度默认来自 https://opencode.ai/docs/zh-cn/go/#使用限制，启动时与每次抓取时按周期刷新
var currentQuota = quota.Default
var quotaMu sync.RWMutex
var quotaFetchedAt time.Time // 上次额度抓取成功时间（零值表示从未抓取）
var quotaFetchErr error      // 最近一次额度抓取失败原因；成功时清空
var quotaFetchErrAt time.Time

var currentSub *subscription.Info
var subMu sync.RWMutex

var currentMonthlyBD *subscription.Breakdown
var monthlyBDMu sync.RWMutex

type QuotaRow struct {
	Model             string
	Count             int64
	CostUSD           float64
	InputTokens       int64
	Per100M           float64 // $ per 100M input tokens
	QuotaUSD          float64 // 当月按模型额度（来自文档“使用额度”列）
	QuotaFallback     bool    // 未从额度表取到该模型，QuotaUSD 是通用兜底值
	MaxTokens5h       int64
	MaxTokensWeekly   int64
	MaxTokensMonthly  int64
	UsedPercent       float64 // 已用 / 月满额 *100
	RemainingTokens   int64
	RemainingUSD      float64
	TokensPer1USD     int64 // $1 可使用 tokens
	TokensPer100Calls int64 // 每百次消耗 tokens = Input / Count *100
}

type QuotaSummary struct {
	TotalCount        int64
	TotalCost         float64
	TotalQuotaUSD     float64
	RemainingUSD      float64
	TotalInput        int64
	TotalMaxMonthly   int64
	RemainingTokens   int64
	UsedPercent       float64
	TokensPer100Calls int64
	// 周期时间进度：剩余天数与剩余占比（仅在有订阅周期时有意义）
	RemainingDays    float64
	RemainingDaysPct float64
	// 已用天数与已用占比（剩余天数取反，便于和已用占比上下对比）
	UsedDays    float64
	UsedDaysPct float64
	// 日均可用百分比：剩余额度/剩余天数/总额度×100；当天已用百分比：今日成本/月额度
	DailyAvailablePct float64
	TodayUsedPct      float64
	TodayCost         float64
	// 日均可用额度（USD）：按当天已用额度推算，保证与当天已用百分比同一基准
	DailyAvailableUSD float64
	// 进度条宽度：按两者较大值等比缩放，便于上下两条直接对比
	DailyAvailableBarPct float64
	TodayUsedBarPct      float64
}

// buildData 组装模板数据（表格降序，图表升序）
func (s *Server) buildData(ctx context.Context, dailyMon, peakStart string) map[string]any {
	var total int64
	_ = s.st.CountAll(ctx, s.ws, &total)
	minTS, maxTS := s.aggTS(ctx, "MIN"), s.aggTS(ctx, "MAX")
	rangeStr := fmt.Sprintf("%s ~ %s", time.UnixMilli(minTS).Format("2006-01-02"), time.UnixMilli(maxTS).Format("2006-01-02"))
	// 数据截至 = 最新一条记录的时间，比“生成时间”（渲染时刻）更能反映数据新鲜度。
	dataUntil := time.UnixMilli(maxTS).Format("2006-01-02 15:04")
	if maxTS <= 0 {
		dataUntil = "—"
	}
	monthRows, _ := s.st.MonthStats(ctx, s.ws)
	modelRows, _ := s.st.ModelStats(ctx, s.ws)
	monthModelRows, _ := s.st.Query(ctx, s.ws)
	cacheRows, _ := s.st.CacheStats(ctx, s.ws)
	dailyRows, _ := s.st.DailyModelStats(ctx, s.ws, dailyMon)
	peakRows, _ := s.st.DeepseekPeak(ctx, s.ws, peakStart)
	monthLabels, monthCosts, monthCounts := labelsCosts(monthRows)
	modelLabels, modelCosts := modelLabelsCosts(modelRows)
	cacheLabels, cacheInput, cacheRead, cacheWrite := cacheChartData(cacheRows)
	dailyLabels, dailyCosts := dailyChartData(dailyRows)
	peakLabels, peakCosts, offCosts := peakChartData(peakRows)
	quotaMu.RLock()
	qForTpl := currentQuota
	quotaFetchedAtSnapshot := quotaFetchedAt
	quotaErrSnapshot := quotaFetchErr
	quotaErrAtSnapshot := quotaFetchErrAt
	quotaMu.RUnlock()
	if qForTpl.FiveHour == 0 {
		qForTpl = quota.Default
	}
	// 当日使用百分比：当日成本 / 该模型月额度 × 100，与满额预估页“已用百分比”同口径。
	// 小计行由 WithDailySubtotals 累加各模型占比得到（等价于按额度加权汇总）。
	for i := range dailyRows {
		if dailyRows[i].IsSubtotal {
			continue
		}
		if q := qForTpl.GetPerModel(dailyRows[i].Model); q > 0 {
			dailyRows[i].UsedPercent = dailyRows[i].CostUSD / q * 100
		}
	}
	dailyTableRows := store.WithDailySubtotals(dailyRows)
	subMu.RLock()
	subForTpl := currentSub
	subMu.RUnlock()
	var quotaMonth string
	var quotaRows []QuotaRow
	var quotaCycleLabel string
	var subCycleStart, subCycleEnd string
	var quotaCycleSpan string
	monthlyBDMu.RLock()
	bdForTpl := currentMonthlyBD
	monthlyBDMu.RUnlock()
	// 周期窗口：优先官方订阅周期，订阅未拉取时回退 trailing 30d。
	// 这里刻意不挂 Access() 门控 —— 峰谷拆分只依赖本地 DB 的时间窗
	//（北京时间周一至周五 09-12 / 14-18），与订阅状态无关。
	// 挂在门控内的后果是 /go/status 一旦返回 access:null，整块就退回
	// 不拆分的 calendar-month 路径，满额预估里的 DeepSeek 峰/谷两行整体消失。
	monthlyStart, endMs := cycleWindow(subForTpl)
	subCycleStart = time.UnixMilli(monthlyStart).Format(dateLayout)
	subCycleEnd = time.UnixMilli(endMs).Format(dateLayout)
	quotaCycleLabel = fmt.Sprintf("%s ~ %s 订阅周期", subCycleStart, subCycleEnd)
	// 标题用的周期区间带上时分（订阅周期按官方 startsAt/endsAt 精确到秒）。
	quotaCycleSpan = fmt.Sprintf("%s ~ %s",
		time.UnixMilli(monthlyStart).Format(dateTimeLayout),
		time.UnixMilli(endMs).Format(dateTimeLayout))
	if cycleRows, err := s.st.CycleModelStats(ctx, s.ws, monthlyStart); err == nil && len(cycleRows) > 0 {
		// 同一模型不同 ID 先归一（如 deepseek-flash → deepseek-v4.1-flash），
		// 否则峰谷拆分时查不到对应项会漏拆，且明细表会出现两行。
		cycleRows = mergeCycleRowsByCanonical(cycleRows)
		// DeepSeek 按峰/谷拆分为两行（文档峰时：周一至周五 北京时间 09-12 / 14-18）
		expandedCycleRows := cycleRows
		if splitRows, err := s.st.CycleDeepseekSplit(ctx, s.ws, monthlyStart); err == nil && len(splitRows) > 0 {
			expandedCycleRows = expandCycleRowsWithPeak(cycleRows, mergeSplitRowsByCanonical(splitRows))
		}
		if bdForTpl != nil && len(bdForTpl.Rows) > 0 {
			quotaMonth, quotaRows = quotaEstimateFromBreakdown(bdForTpl, expandedCycleRows, quotaCycleLabel)
		} else {
			quotaMonth, quotaRows = quotaEstimateCycle(expandedCycleRows, quotaCycleLabel)
		}
	} else {
		quotaMonth, quotaRows = quotaEstimate(monthRows, monthModelRows)
		quotaCycleLabel = ""
		quotaCycleSpan = ""
	}
	qLabels, q5h, qWeekly, qMonthly := quotaChartData(quotaRows)
	quotaSummary := buildQuotaSummary(quotaRows, qForTpl)
	fallbackCount := 0
	for _, r := range quotaRows {
		if r.QuotaFallback {
			fallbackCount++
		}
	}
	quotaAlert := quotaAlertText(fallbackCount, quotaFetchedAtSnapshot, quotaErrSnapshot, quotaErrAtSnapshot, time.Now())
	if subForTpl != nil && subForTpl.Access() {
		// 已用占比以官方 Go 套餐月用量为准（与 /console/wrk_.../go 页一致）：
		// usedMicroCents/limitMicroCents，均为 1e-8 美元。
		var totalInput int64
		for _, r := range quotaRows {
			totalInput += r.InputTokens
		}
		quotaSummary.TotalInput = totalInput
		quotaSummary.TotalQuotaUSD = subForTpl.Monthly.LimitUSD
		quotaSummary.TotalCost = subForTpl.Monthly.UsedUSD
		quotaSummary.UsedPercent = subForTpl.Monthly.UsedPercent
		quotaSummary.RemainingUSD = subForTpl.Monthly.LimitUSD - subForTpl.Monthly.UsedUSD
		if subForTpl.Monthly.UsedUSD > 0 && totalInput > 0 {
			quotaSummary.TotalMaxMonthly = int64(float64(totalInput) / subForTpl.Monthly.UsedUSD * subForTpl.Monthly.LimitUSD)
		}
		quotaSummary.RemainingTokens = quotaSummary.TotalMaxMonthly - totalInput
		if quotaSummary.TotalCount > 0 {
			quotaSummary.TokensPer100Calls = quotaSummary.TotalInput * 100 / quotaSummary.TotalCount
		}
	} else if bdForTpl != nil && len(bdForTpl.Rows) > 0 {
		// 无订阅状态时回退到官方 30d 明细成本 / 月额度
		var totalInput int64
		for _, r := range quotaRows {
			totalInput += r.InputTokens
		}
		quotaSummary.TotalInput = totalInput
		quotaSummary.TotalQuotaUSD = qForTpl.Monthly
		officialCost := float64(bdForTpl.Usage) / 1e8
		quotaSummary.TotalCost = officialCost
		if quotaSummary.TotalQuotaUSD > 0 {
			quotaSummary.UsedPercent = officialCost / quotaSummary.TotalQuotaUSD * 100
		}
		quotaSummary.RemainingUSD = quotaSummary.TotalQuotaUSD - officialCost
		if officialCost > 0 && totalInput > 0 {
			quotaSummary.TotalMaxMonthly = int64(float64(totalInput) / officialCost * quotaSummary.TotalQuotaUSD)
		}
		quotaSummary.RemainingTokens = quotaSummary.TotalMaxMonthly - totalInput
		if quotaSummary.TotalCount > 0 {
			quotaSummary.TokensPer100Calls = quotaSummary.TotalInput * 100 / quotaSummary.TotalCount
		}
	}
	shareTop3, shareCheapest := buildShareData(quotaRows)
	// 剩余天数比例：订阅周期结束时间 vs 现在（无有效周期则为 0）
	if subForTpl != nil && !subForTpl.PeriodStart.IsZero() && !subForTpl.PeriodEnd.IsZero() {
		total := subForTpl.PeriodEnd.Sub(subForTpl.PeriodStart).Seconds()
		remain := time.Until(subForTpl.PeriodEnd).Seconds()
		if total > 0 {
			if remain < 0 {
				remain = 0
			}
			quotaSummary.RemainingDays = remain / 86400
			quotaSummary.RemainingDaysPct = remain / total * 100
			quotaSummary.UsedDays = total/86400 - quotaSummary.RemainingDays
			quotaSummary.UsedDaysPct = 100 - quotaSummary.RemainingDaysPct
			if quotaSummary.UsedDays < 0 {
				quotaSummary.UsedDays = 0
			}
			if quotaSummary.UsedDaysPct < 0 {
				quotaSummary.UsedDaysPct = 0
			}
		}
	}
	// 日均可用百分比：剩余额度 / 剩余天数 / 总额度 × 100
	// （即每天平均可消耗掉总剩余额度的百分之几；周期结束后不再有意义）。
	if quotaSummary.RemainingDays > 0 && quotaSummary.TotalQuotaUSD > 0 {
		quotaSummary.DailyAvailablePct = quotaSummary.RemainingUSD / quotaSummary.RemainingDays / quotaSummary.TotalQuotaUSD * 100
	}
	// 当天已用百分比：与「每日」页签同口径 —— Σ(各模型今日成本 / 该模型月额度 × 100)。
	// 不能直接用今日总成本 / 总月额度：各模型月额度不同，会与每日页签对不上。
	if dayRows, err := s.st.DayModelCosts(ctx, s.ws, beijingDay(time.Now())); err == nil {
		for _, r := range dayRows {
			quotaSummary.TodayCost += r.CostUSD
			if q := qForTpl.GetPerModel(r.Model); q > 0 {
				quotaSummary.TodayUsedPct += r.CostUSD / q * 100
			}
		}
	}
	// 日均可用额度：用当天已用额度反推同一基准（今日成本 / 当天已用百分比），
	// 再乘以日均可用百分比，避免两个“额度”基准不一致。
	if quotaSummary.TodayUsedPct > 0 {
		quotaSummary.DailyAvailableUSD = quotaSummary.TodayCost * quotaSummary.DailyAvailablePct / quotaSummary.TodayUsedPct
	} else if quotaSummary.RemainingDays > 0 {
		quotaSummary.DailyAvailableUSD = quotaSummary.RemainingUSD / quotaSummary.RemainingDays
	}
	// 两条进度条按较大值等比缩放，避免个位数百分比都缩成细线，方便上下直接对比。
	maxPct := quotaSummary.DailyAvailablePct
	if quotaSummary.TodayUsedPct > maxPct {
		maxPct = quotaSummary.TodayUsedPct
	}
	if maxPct > 0 {
		quotaSummary.DailyAvailableBarPct = quotaSummary.DailyAvailablePct / maxPct * 100
		quotaSummary.TodayUsedBarPct = quotaSummary.TodayUsedPct / maxPct * 100
	}
	return map[string]any{
		"GeneratedAt":      time.Now().Format("2006-01-02 15:04:05"),
		"ReadOnly":         s.readOnly,
		"DataUntil":        dataUntil,
		"FetchStatusText":  s.fetchStatusText(),
		"NextFetchInMs":    s.nextFetchInMs(),
		"Range":            rangeStr,
		"Total":            format.Thousands(total),
		"PeakStart":        peakStart,
		"DailyMonth":       dailyMon,
		"AvailableMonths":  s.availableMonths(ctx),
		"TableOffset":      TABLE_OFFSET,
		"MonthRows":        monthRows,
		"ModelRows":        modelRows,
		"MonthModelRows":   monthModelRows,
		"CacheRows":        cacheRows,
		"DailyRows":        dailyTableRows,
		"PeakRows":         peakRows,
		"Quota":            qForTpl,
		"QuotaAlert":       quotaAlert,
		"QuotaMonth":       quotaMonth,
		"QuotaRows":        quotaRows,
		"QuotaSummary":     quotaSummary,
		"ShareTop3":        shareTop3,
		"ShareCheapest":    shareCheapest,
		"QuotaCycleLabel":  quotaCycleLabel,
		"QuotaCycleSpan":   quotaCycleSpan,
		"Subscription":     subForTpl,
		"SubCycleStart":    subCycleStart,
		"SubCycleEnd":      subCycleEnd,
		"MonthlyBD":        bdForTpl,
		"MonthLabelsJSON":  mustJSON(monthLabels),
		"MonthCostsJSON":   mustJSON(monthCosts),
		"MonthCountsJSON":  mustJSON(monthCounts),
		"ModelLabelsJSON":  mustJSON(modelLabels),
		"ModelCostsJSON":   mustJSON(modelCosts),
		"CacheLabelsJSON":  mustJSON(cacheLabels),
		"CacheInputJSON":   mustJSON(cacheInput),
		"CacheReadJSON":    mustJSON(cacheRead),
		"CacheWriteJSON":   mustJSON(cacheWrite),
		"DailyLabelsJSON":  mustJSON(dailyLabels),
		"DailyCostsJSON":   mustJSON(dailyCosts),
		"PeakLabelsJSON":   mustJSON(peakLabels),
		"PeakCostsJSON":    mustJSON(peakCosts),
		"OffCostsJSON":     mustJSON(offCosts),
		"QuotaLabelsJSON":  mustJSON(qLabels),
		"Quota5hJSON":      mustJSON(q5h),
		"QuotaWeeklyJSON":  mustJSON(qWeekly),
		"QuotaMonthlyJSON": mustJSON(qMonthly),
		// 浏览器收到 SSE 抓取完成事件后，用这份数据就地更新图表，无需整页刷新。
		"ChartDataJSON": mustJSON(map[string]any{
			"mLabels": monthLabels, "mCosts": monthCosts, "mCounts": monthCounts,
			"modLabels": modelLabels, "modCosts": modelCosts,
			"cLabels": cacheLabels, "cIn": cacheInput, "cRd": cacheRead, "cWr": cacheWrite,
			"dLabels": dailyLabels, "dCosts": dailyCosts,
			"pLabels": peakLabels, "pCosts": peakCosts, "oCosts": offCosts,
			"qLabels": qLabels, "q5h": q5h, "qWeekly": qWeekly, "qMonthly": qMonthly,
			"q5hLabel":      fmt.Sprintf("5h $%.0f", qForTpl.FiveHour),
			"qWeeklyLabel":  fmt.Sprintf("周 $%.0f", qForTpl.Weekly),
			"qMonthlyLabel": fmt.Sprintf("月 $%.0f", qForTpl.Monthly),
		}),
	}
}

func (s *Server) handleQuota(w http.ResponseWriter, r *http.Request) {
	quotaMu.RLock()
	q := currentQuota
	quotaMu.RUnlock()
	if q.Source == "" {
		q = quota.Default
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(q)
}

func (s *Server) handleQuotaRefresh(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	q, err := quota.Fetch(ctx)
	if err != nil {
		setQuotaFetchError(err)
		http.Error(w, fmt.Sprintf(`{"error":%q}`, err.Error()), http.StatusBadGateway)
		return
	}
	quotaMu.Lock()
	currentQuota = q
	quotaFetchedAt = time.Now()
	quotaFetchErr = nil
	quotaFetchErrAt = time.Time{}
	quotaMu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(q)
}

func (s *Server) handleSubscription(w http.ResponseWriter, r *http.Request) {
	subMu.RLock()
	sub := currentSub
	subMu.RUnlock()
	w.Header().Set("Content-Type", "application/json")
	if sub == nil {
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "not fetched"})
		return
	}
	_ = json.NewEncoder(w).Encode(sub)
}

func (s *Server) handleSubscriptionRefresh(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	_ = envfile.Load(".env")
	cookie := os.Getenv("OPENCODE_COOKIE")
	if cookie == "" {
		http.Error(w, `{"error":"OPENCODE_COOKIE not set"}`, http.StatusInternalServerError)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	sub, err := subscription.Fetch(ctx, cookie, s.ws)
	if err != nil {
		http.Error(w, fmt.Sprintf(`{"error":%q}`, err.Error()), http.StatusBadGateway)
		return
	}
	subMu.Lock()
	currentSub = &sub
	subMu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(sub)
}

func quotaEstimate(monthRows []struct {
	Month           string
	Count           int64
	CostUSD         float64
	InputTokens     int64
	OutputTokens    int64
	ReasoningTokens int64
}, monthModelRows []struct {
	Month           string
	Model           string
	Count           int64
	CostUSD         float64
	InputTokens     int64
	OutputTokens    int64
	ReasoningTokens int64
	CacheRead       int64
	CacheWrite5m    int64
	CacheWrite1h    int64
}) (string, []QuotaRow) {
	if len(monthRows) == 0 {
		return "", nil
	}
	latest := monthRows[0].Month
	// 同一模型不同 ID 先归一合并（如 deepseek-flash → deepseek-v4.1-flash）
	type mmRow = struct {
		Month           string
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
	mergedMonth := make([]mmRow, 0, len(monthModelRows))
	mmIdx := make(map[string]int, len(monthModelRows))
	for _, r := range monthModelRows {
		if r.Month != latest {
			continue
		}
		key := canonicalModel(r.Model)
		if i, ok := mmIdx[key]; ok {
			m := &mergedMonth[i]
			m.Count += r.Count
			m.CostUSD += r.CostUSD
			m.InputTokens += r.InputTokens
			m.OutputTokens += r.OutputTokens
			m.ReasoningTokens += r.ReasoningTokens
			m.CacheRead += r.CacheRead
			m.CacheWrite5m += r.CacheWrite5m
			m.CacheWrite1h += r.CacheWrite1h
			continue
		}
		mmIdx[key] = len(mergedMonth)
		r.Model = key
		mergedMonth = append(mergedMonth, r)
	}
	var out []QuotaRow
	for _, r := range mergedMonth {
		if r.InputTokens <= 0 || r.CostUSD <= 0 {
			continue
		}
		per100M := r.CostUSD / float64(r.InputTokens) * 1e8
		quotaMu.RLock()
		q := currentQuota
		quotaMu.RUnlock()
		if q.FiveHour == 0 {
			q = quota.Default
		}
		monthlyQuota, hasQuota := q.LookupPerModel(r.Model)
		if !hasQuota {
			monthlyQuota = q.GetPerModel(r.Model) // 通用兜底，页面会标出
		}
		// DeepSeek 峰/谷按文档单价 + 文档典型请求结构换算满额 tokens（口径同 quotaEstimateFromBreakdown）。
		docPer100M, docMaxMonthly, isDocPriced := quota.DeepSeekEstimate(r.Model, monthlyQuota)
		if isDocPriced {
			per100M = docPer100M
		}
		maxMonthly := int64(0)
		if isDocPriced {
			maxMonthly = docMaxMonthly
		} else if per100M > 0 {
			maxMonthly = int64(monthlyQuota / per100M * 1e8)
		}
		// 5h/周按该模型月额度的百分比（文档口径 20%/50%），而非全局固定 $12/$30
		max5h := int64(float64(maxMonthly) * q.FiveHourPct / 100)
		maxWeekly := int64(float64(maxMonthly) * q.WeeklyPct / 100)
		usedPct := 0.0
		if maxMonthly > 0 {
			usedPct = float64(r.InputTokens) / float64(maxMonthly) * 100
		}
		var tokensPer1USD int64
		if per100M > 0 {
			tokensPer1USD = int64(1e8 / per100M)
		}
		tokensPer100Calls := int64(0)
		if r.Count > 0 {
			tokensPer100Calls = r.InputTokens * 100 / r.Count
		}
		out = append(out, QuotaRow{
			Model:             r.Model,
			Count:             r.Count,
			CostUSD:           r.CostUSD,
			InputTokens:       r.InputTokens,
			Per100M:           per100M,
			QuotaUSD:          monthlyQuota,
			QuotaFallback:     !hasQuota,
			MaxTokens5h:       max5h,
			MaxTokensWeekly:   maxWeekly,
			MaxTokensMonthly:  maxMonthly,
			UsedPercent:       usedPct,
			RemainingTokens:   maxMonthly - r.InputTokens,
			RemainingUSD:      monthlyQuota - r.CostUSD,
			TokensPer1USD:     tokensPer1USD,
			TokensPer100Calls: tokensPer100Calls,
		})
	}
	return latest, out
}

// isDeepSeekModel 是否为 DeepSeek 系模型（需区分峰/谷定价）
func isDeepSeekModel(m string) bool {
	return strings.HasPrefix(strings.ToLower(m), "deepseek")
}

// modelAliases 将已知的同一模型不同 ID 归一到 canonical ID。
// 如订阅明细把 deepseek-flash 标为 "DeepSeek V4.1 Flash"，与 deepseek-v4.1-flash 实为同一模型。
var modelAliases = map[string]string{
	"deepseek-flash": "deepseek-v4.1-flash",
}

// normPeakSuffix 将半角峰谷后缀统一为全角，保证 dbMap 键与全角显示名一致。
func normPeakSuffix(s string) string {
	s = strings.ReplaceAll(s, " (Peak)", " （Peak）")
	return strings.ReplaceAll(s, " (Off-Peak)", " （Off-Peak）")
}

// splitPeakSuffix 拆分 DeepSeek 峰谷显示后缀 " （Peak）" / " （Off-Peak）"（兼容半角）。
func splitPeakSuffix(m string) (base, suffix string) {
	if i := strings.LastIndex(m, " ("); i >= 0 && strings.HasSuffix(m, ")") {
		return m[:i], m[i:]
	}
	if i := strings.LastIndex(m, " （"); i >= 0 && strings.HasSuffix(m, "）") {
		return m[:i], m[i:]
	}
	return m, ""
}

// canonicalModel 返回归一后的模型 ID（保留峰谷后缀，匹配大小写不敏感），
// 输出后缀统一为全角，保证与 expandCycleRowsWithPeak 的显示名同键。
func canonicalModel(m string) string {
	base, suffix := splitPeakSuffix(m)
	if alias, ok := modelAliases[strings.ToLower(strings.TrimSpace(base))]; ok {
		return normPeakSuffix(alias + suffix)
	}
	return normPeakSuffix(m)
}

// mergeCycleRowsByCanonical 将周期聚合按 canonicalModel() 归一并合并（各项求和，保持首次出现顺序）。
func mergeCycleRowsByCanonical(rows []struct {
	Model           string
	Count           int64
	CostUSD         float64
	InputTokens     int64
	OutputTokens    int64
	ReasoningTokens int64
	CacheRead       int64
	CacheWrite5m    int64
	CacheWrite1h    int64
}) []struct {
	Model           string
	Count           int64
	CostUSD         float64
	InputTokens     int64
	OutputTokens    int64
	ReasoningTokens int64
	CacheRead       int64
	CacheWrite5m    int64
	CacheWrite1h    int64
} {
	type row = struct {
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
	merged := make([]row, 0, len(rows))
	idx := make(map[string]int, len(rows))
	for _, r := range rows {
		key := canonicalModel(r.Model)
		if i, ok := idx[key]; ok {
			m := &merged[i]
			m.Count += r.Count
			m.CostUSD += r.CostUSD
			m.InputTokens += r.InputTokens
			m.OutputTokens += r.OutputTokens
			m.ReasoningTokens += r.ReasoningTokens
			m.CacheRead += r.CacheRead
			m.CacheWrite5m += r.CacheWrite5m
			m.CacheWrite1h += r.CacheWrite1h
			continue
		}
		idx[key] = len(merged)
		r.Model = key
		merged = append(merged, r)
	}
	return merged
}

// mergeSplitRowsByCanonical 将峰谷拆分行按 canonicalModel() 归一并合并（同一模型+峰谷项求和）。
func mergeSplitRowsByCanonical(rows []struct {
	Model       string
	IsPeak      int64
	Count       int64
	CostUSD     float64
	InputTokens int64
}) []struct {
	Model       string
	IsPeak      int64
	Count       int64
	CostUSD     float64
	InputTokens int64
} {
	type row = struct {
		Model       string
		IsPeak      int64
		Count       int64
		CostUSD     float64
		InputTokens int64
	}
	merged := make([]row, 0, len(rows))
	idx := make(map[string]int, len(rows))
	for _, r := range rows {
		key := canonicalModel(r.Model) + "\x00" + string(rune('0'+r.IsPeak))
		if i, ok := idx[key]; ok {
			m := &merged[i]
			m.Count += r.Count
			m.CostUSD += r.CostUSD
			m.InputTokens += r.InputTokens
			continue
		}
		idx[key] = len(merged)
		r.Model = canonicalModel(r.Model)
		merged = append(merged, r)
	}
	return merged
}

// expandCycleRowsWithPeak 将周期聚合中的 deepseek 行按峰/谷拆分为两行。
// 显示名沿用文档口径 "model （Peak）" / "model （Off-Peak）"，quota.GetPerModel 会去掉括号取同一额度。
func expandCycleRowsWithPeak(cycleRows []struct {
	Model           string
	Count           int64
	CostUSD         float64
	InputTokens     int64
	OutputTokens    int64
	ReasoningTokens int64
	CacheRead       int64
	CacheWrite5m    int64
	CacheWrite1h    int64
}, splitRows []struct {
	Model       string
	IsPeak      int64
	Count       int64
	CostUSD     float64
	InputTokens int64
}) []struct {
	Model           string
	Count           int64
	CostUSD         float64
	InputTokens     int64
	OutputTokens    int64
	ReasoningTokens int64
	CacheRead       int64
	CacheWrite5m    int64
	CacheWrite1h    int64
} {
	type splitKey struct {
		peakCount int64
		peakCost  float64
		peakInput int64
		offCount  int64
		offCost   float64
		offInput  int64
		hasPeak   bool
		hasOff    bool
	}
	byModel := map[string]*splitKey{}
	for _, s := range splitRows {
		k, ok := byModel[s.Model]
		if !ok {
			k = &splitKey{}
			byModel[s.Model] = k
		}
		if s.IsPeak == 1 {
			k.peakCount, k.peakCost, k.peakInput = s.Count, s.CostUSD, s.InputTokens
			k.hasPeak = true
		} else {
			k.offCount, k.offCost, k.offInput = s.Count, s.CostUSD, s.InputTokens
			k.hasOff = true
		}
	}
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
	for _, r := range cycleRows {
		if !isDeepSeekModel(r.Model) {
			out = append(out, r)
			continue
		}
		sp, ok := byModel[r.Model]
		if !ok || !(sp.hasPeak && sp.hasOff) {
			// 只有单边数据时仍保留原行，避免拆分后丢失总量
			out = append(out, r)
			continue
		}
		out = append(out, struct {
			Model           string
			Count           int64
			CostUSD         float64
			InputTokens     int64
			OutputTokens    int64
			ReasoningTokens int64
			CacheRead       int64
			CacheWrite5m    int64
			CacheWrite1h    int64
		}{Model: r.Model + " （Peak）", Count: sp.peakCount, CostUSD: sp.peakCost, InputTokens: sp.peakInput})
		out = append(out, struct {
			Model           string
			Count           int64
			CostUSD         float64
			InputTokens     int64
			OutputTokens    int64
			ReasoningTokens int64
			CacheRead       int64
			CacheWrite5m    int64
			CacheWrite1h    int64
		}{Model: r.Model + " （Off-Peak）", Count: sp.offCount, CostUSD: sp.offCost, InputTokens: sp.offInput})
	}
	return out
}

// cycleWindow 返回满额预估的周期窗口 [startMs, endMs]。
// 有订阅时用官方 access.startsAt/endsAt，否则回退 trailing 30d。
// 订阅缺失时的回退值必须可用 —— 峰谷拆分等纯 DB 派生口径靠它取数，
// 所以本函数不能只在 Access() 成立时才被调用。
func cycleWindow(sub *subscription.Info) (startMs, endMs int64) {
	now := time.Now().UnixMilli()
	start := now - int64(subscription.PeriodMonthly)*1000
	if sub == nil {
		return start, now
	}
	if !sub.PeriodStart.IsZero() {
		start = sub.PeriodStart.UnixMilli()
	}
	if !sub.PeriodEnd.IsZero() {
		return start, sub.PeriodEnd.UnixMilli()
	}
	return start, now
}

func quotaEstimateCycle(cycleRows []struct {
	Model           string
	Count           int64
	CostUSD         float64
	InputTokens     int64
	OutputTokens    int64
	ReasoningTokens int64
	CacheRead       int64
	CacheWrite5m    int64
	CacheWrite1h    int64
}, label string) (string, []QuotaRow) {
	cycleRows = mergeCycleRowsByCanonical(cycleRows)
	var out []QuotaRow
	for _, r := range cycleRows {
		if r.InputTokens <= 0 || r.CostUSD <= 0 {
			continue
		}
		per100M := r.CostUSD / float64(r.InputTokens) * 1e8
		quotaMu.RLock()
		q := currentQuota
		quotaMu.RUnlock()
		if q.FiveHour == 0 {
			q = quota.Default
		}
		monthlyQuota, hasQuota := q.LookupPerModel(r.Model)
		if !hasQuota {
			monthlyQuota = q.GetPerModel(r.Model) // 通用兜底，页面会标出
		}
		// DeepSeek 峰/谷按文档单价 + 文档典型请求结构换算满额 tokens（口径同 quotaEstimateFromBreakdown）。
		docPer100M, docMaxMonthly, isDocPriced := quota.DeepSeekEstimate(r.Model, monthlyQuota)
		if isDocPriced {
			per100M = docPer100M
		}
		maxMonthly := int64(0)
		if isDocPriced {
			maxMonthly = docMaxMonthly
		} else if per100M > 0 {
			maxMonthly = int64(monthlyQuota / per100M * 1e8)
		}
		// 5h/周按该模型月额度的百分比（文档口径 20%/50%），而非全局固定 $12/$30
		max5h := int64(float64(maxMonthly) * q.FiveHourPct / 100)
		maxWeekly := int64(float64(maxMonthly) * q.WeeklyPct / 100)
		usedPct := 0.0
		if maxMonthly > 0 {
			usedPct = float64(r.InputTokens) / float64(maxMonthly) * 100
		}
		var tokensPer1USD int64
		if per100M > 0 {
			tokensPer1USD = int64(1e8 / per100M)
		}
		tokensPer100Calls := int64(0)
		if r.Count > 0 {
			tokensPer100Calls = r.InputTokens * 100 / r.Count
		}
		out = append(out, QuotaRow{
			Model:             r.Model,
			Count:             r.Count,
			CostUSD:           r.CostUSD,
			InputTokens:       r.InputTokens,
			Per100M:           per100M,
			QuotaUSD:          monthlyQuota,
			QuotaFallback:     !hasQuota,
			MaxTokens5h:       max5h,
			MaxTokensWeekly:   maxWeekly,
			MaxTokensMonthly:  maxMonthly,
			UsedPercent:       usedPct,
			RemainingTokens:   maxMonthly - r.InputTokens,
			RemainingUSD:      monthlyQuota - r.CostUSD,
			TokensPer1USD:     tokensPer1USD,
			TokensPer100Calls: tokensPer100Calls,
		})
	}
	return label, out
}

func quotaEstimateFromBreakdown(bd *subscription.Breakdown, cycleRows []struct {
	Model           string
	Count           int64
	CostUSD         float64
	InputTokens     int64
	OutputTokens    int64
	ReasoningTokens int64
	CacheRead       int64
	CacheWrite5m    int64
	CacheWrite1h    int64
}, label string) (string, []QuotaRow) {
	if bd == nil || len(bd.Rows) == 0 {
		return quotaEstimateCycle(cycleRows, label)
	}
	// 防御性归一：调用方一般已在 buildData 归一，直接调用时也保证一致。
	cycleRows = mergeCycleRowsByCanonical(cycleRows)
	// 建 DB cycle 映射以取 InputTokens/Count（订阅侧已给出 cost/quotaCost）
	dbMap := map[string]struct {
		Count       int64
		InputTokens int64
		CostUSD     float64
	}{}
	for _, r := range cycleRows {
		dbMap[normPeakSuffix(r.Model)] = struct {
			Count       int64
			InputTokens int64
			CostUSD     float64
		}{r.Count, r.InputTokens, r.CostUSD}
	}
	// 5h/周/月窗口占月限额比例：新版文档口径 20%/50%/100%（每模型独立额度）。
	// 新版 console API 不再返回 token 限额，用比例换算即可。
	quotaMu.RLock()
	q := currentQuota
	quotaMu.RUnlock()
	if q.FiveHour == 0 {
		q = quota.Default
	}
	pct5h, pctWeekly := q.FiveHourPct, q.WeeklyPct
	if pct5h <= 0 {
		pct5h = 20
	}
	if pctWeekly <= 0 {
		pctWeekly = 50
	}
	buildRow := func(displayModel string, count int64, costUSD float64, inputTokens int64) (QuotaRow, bool) {
		if inputTokens <= 0 || costUSD <= 0 {
			return QuotaRow{}, false
		}
		per100M := costUSD / float64(inputTokens) * 1e8
		// 周期额度取文档的每模型每月配额（LookupPerModel 会去掉 " （Peak）" 后缀，峰/谷同额度）。
		monthlyQuotaUSD, hasQuota := q.LookupPerModel(displayModel)
		if !hasQuota {
			monthlyQuotaUSD = q.GetPerModel(displayModel) // 通用兜底，页面会标出
		}
		// DeepSeek 峰/谷按文档单价 + 文档典型请求结构换算满额 tokens：
		// 若沿用实际混合成本，峰时更高的缓存命中率会抵消 2 倍峰价，两行满额几乎相同。
		docPer100M, docMaxMonthly, isDocPriced := quota.DeepSeekEstimate(displayModel, monthlyQuotaUSD)
		if isDocPriced {
			per100M = docPer100M
		}
		var maxMonthly, maxWeekly, max5h int64
		if isDocPriced {
			maxMonthly = docMaxMonthly
		} else if per100M > 0 {
			maxMonthly = int64(monthlyQuotaUSD / per100M * 1e8)
		}
		if maxMonthly > 0 {
			maxWeekly = int64(float64(maxMonthly) * pctWeekly / 100)
			max5h = int64(float64(maxMonthly) * pct5h / 100)
		}
		usedPct := float64(costUSD) / monthlyQuotaUSD * 100
		var tokensPer1USD int64
		if per100M > 0 {
			tokensPer1USD = int64(1e8 / per100M)
		}
		var tokensPer100Calls int64
		if count > 0 {
			tokensPer100Calls = inputTokens * 100 / count
		}
		return QuotaRow{
			Model:             displayModel,
			Count:             count,
			CostUSD:           costUSD,
			InputTokens:       inputTokens,
			Per100M:           per100M,
			QuotaUSD:          monthlyQuotaUSD,
			QuotaFallback:     !hasQuota,
			MaxTokens5h:       max5h,
			MaxTokensWeekly:   maxWeekly,
			MaxTokensMonthly:  maxMonthly,
			UsedPercent:       usedPct,
			RemainingTokens:   maxMonthly - inputTokens,
			RemainingUSD:      monthlyQuotaUSD - costUSD,
			TokensPer1USD:     tokensPer1USD,
			TokensPer100Calls: tokensPer100Calls,
		}, true
	}
	var out []QuotaRow
	// 订阅明细可能对同一模型返回多行（如不同 multiplier 桶：
	// glm-5.3-flash 曾同时出现 mult=2.0 与 mult=1.0 两行）。
	// 先按 canonicalModel() 合并，否则满额预估表会出现两行完全相同的行
	//（两行取同一份 DB 数据计算），deepseek 甚至会翻倍拆出 4 行。
	merged := make([]subscription.ModelBreakdown, 0, len(bd.Rows))
	idxByModel := make(map[string]int, len(bd.Rows))
	for _, mb := range bd.Rows {
		mb.Model = canonicalModel(mb.Model)
		if i, ok := idxByModel[mb.Model]; ok {
			m := &merged[i]
			m.Cost += mb.Cost
			m.QuotaCost += mb.QuotaCost
			m.ContributionPercent += mb.ContributionPercent
			if mb.Multiplier > m.Multiplier {
				m.Multiplier = mb.Multiplier
			}
			continue
		}
		idxByModel[mb.Model] = len(merged)
		merged = append(merged, mb)
	}
	for _, mb := range merged {
		// DeepSeek 在 cycleRows 中已拆为 "（Peak）" / "（Off-Peak）" 两行，此处分别建行
		if isDeepSeekModel(mb.Model) {
			peakEntry, hasPeak := dbMap[mb.Model+" （Peak）"]
			offEntry, hasOff := dbMap[mb.Model+" （Off-Peak）"]
			if hasPeak || hasOff {
				if hasPeak {
					if row, ok := buildRow(mb.Model+" （Peak）", peakEntry.Count, peakEntry.CostUSD, peakEntry.InputTokens); ok {
						out = append(out, row)
					}
				}
				if hasOff {
					if row, ok := buildRow(mb.Model+" （Off-Peak）", offEntry.Count, offEntry.CostUSD, offEntry.InputTokens); ok {
						out = append(out, row)
					}
				}
				continue
			}
		}
		dbEntry, hasDB := dbMap[mb.Model]
		var inputTokens int64
		var count int64
		var costUSD float64
		if hasDB {
			inputTokens = dbEntry.InputTokens
			count = dbEntry.Count
			costUSD = dbEntry.CostUSD
		} else {
			// 无 DB 时用订阅 cost 估算（cost/1e8 为 USD，无法得 tokens，仅作展示）
			costUSD = float64(mb.Cost) / 1e8
		}
		if inputTokens == 0 {
			continue
		}
		if row, ok := buildRow(mb.Model, count, costUSD, inputTokens); ok {
			out = append(out, row)
		}
	}
	// 按已用占比降序，便于表格突出高消耗模型
	sort.Slice(out, func(i, j int) bool { return out[i].UsedPercent > out[j].UsedPercent })
	return label, out
}

func quotaChartData(rows []QuotaRow) ([]string, []int64, []int64, []int64) {
	var l []string
	var a, b, c []int64
	for _, r := range rows {
		l = append(l, r.Model)
		a = append(a, r.MaxTokens5h)
		b = append(b, r.MaxTokensWeekly)
		c = append(c, r.MaxTokensMonthly)
	}
	return l, a, b, c
}

func buildShareData(rows []QuotaRow) ([]QuotaRow, *QuotaRow) {
	if len(rows) == 0 {
		return nil, nil
	}
	// Top3 已用占比最高
	cp := append([]QuotaRow(nil), rows...)
	sort.Slice(cp, func(i, j int) bool { return cp[i].UsedPercent > cp[j].UsedPercent })
	top3 := cp
	if len(top3) > 3 {
		top3 = top3[:3]
	}
	// 最省：每亿成本最低
	cp2 := append([]QuotaRow(nil), rows...)
	sort.Slice(cp2, func(i, j int) bool { return cp2[i].Per100M < cp2[j].Per100M })
	var cheapest *QuotaRow
	if len(cp2) > 0 {
		cheapest = &cp2[0]
	}
	return top3, cheapest
}

func buildQuotaSummary(rows []QuotaRow, q quota.Quota) QuotaSummary {
	var s QuotaSummary
	if q.Monthly == 0 {
		q = quota.Default
	}
	s.TotalQuotaUSD = q.Monthly // 总额度固定 $60
	var weightedCost float64
	for _, r := range rows {
		s.TotalCount += r.Count
		s.TotalInput += r.InputTokens
		// 按权重换算到总额度：cost * 60 / perModelQuota（如 glm $1 / $15 *60 = $4）
		w := r.CostUSD
		if r.QuotaUSD > 0 {
			w = r.CostUSD * q.Monthly / r.QuotaUSD
		}
		weightedCost += w
	}
	s.TotalCost = weightedCost // 汇总为加权后等效成本
	if s.TotalCost > 0 && s.TotalInput > 0 {
		// 需结合加权成本反推等效 tokens？保持按加权成本换算
		// 等效单价 = 加权成本 / 总输入，则满额 tokens = 60 / 单价
		s.TotalMaxMonthly = int64(float64(s.TotalInput) / s.TotalCost * q.Monthly)
		s.UsedPercent = s.TotalCost / q.Monthly * 100
	} else {
		s.TotalMaxMonthly = 0
		s.UsedPercent = 0
	}
	s.RemainingUSD = s.TotalQuotaUSD - s.TotalCost
	s.RemainingTokens = s.TotalMaxMonthly - s.TotalInput
	if s.TotalCount > 0 {
		s.TokensPer100Calls = s.TotalInput * 100 / s.TotalCount
	}
	return s
}

func (s *Server) availableMonths(ctx context.Context) []string {
	rows, _ := s.st.MonthStats(ctx, s.ws)
	var out []string
	for _, r := range rows {
		out = append(out, r.Month)
	}
	return out
}

func (s *Server) aggTS(ctx context.Context, agg string) int64 {
	var ts int64
	_ = s.st.QueryRow(ctx, s.ws, agg, &ts)
	return ts
}

func mustJSON(v any) template.JS {
	b, _ := json.Marshal(v)
	return template.JS(b)
}

func labelsCosts(rows []struct {
	Month           string
	Count           int64
	CostUSD         float64
	InputTokens     int64
	OutputTokens    int64
	ReasoningTokens int64
}) ([]string, []float64, []int64) {
	var l []string
	var c []float64
	var n []int64
	for _, r := range rows {
		l = append(l, r.Month)
		c = append(c, r.CostUSD)
		n = append(n, r.Count)
	}
	for i, j := 0, len(l)-1; i < j; i, j = i+1, j-1 {
		l[i], l[j] = l[j], l[i]
		c[i], c[j] = c[j], c[i]
		n[i], n[j] = n[j], n[i]
	}
	return l, c, n
}

func modelLabelsCosts(rows []struct {
	Model           string
	Count           int64
	CostUSD         float64
	InputTokens     int64
	OutputTokens    int64
	ReasoningTokens int64
}) ([]string, []float64) {
	var l []string
	var c []float64
	for _, r := range rows {
		l = append(l, r.Model)
		c = append(c, r.CostUSD)
	}
	return l, c
}

func cacheChartData(rows []struct {
	Month        string
	Count        int64
	InputTokens  int64
	CacheRead    int64
	CacheWrite5m int64
	CacheWrite1h int64
}) ([]string, []int64, []int64, []int64) {
	var l []string
	var inp, rd, wr []int64
	for _, r := range rows {
		l = append(l, r.Month)
		inp = append(inp, r.InputTokens)
		rd = append(rd, r.CacheRead)
		wr = append(wr, r.CacheWrite5m+r.CacheWrite1h)
	}
	for i, j := 0, len(l)-1; i < j; i, j = i+1, j-1 {
		l[i], l[j] = l[j], l[i]
		inp[i], inp[j] = inp[j], inp[i]
		rd[i], rd[j] = rd[j], rd[i]
		wr[i], wr[j] = wr[j], wr[i]
	}
	return l, inp, rd, wr
}

func dailyChartData(rows []store.DailyModelRow) ([]string, []float64) {
	m := map[string]float64{}
	var order []string
	for _, r := range rows {
		if r.IsSubtotal {
			continue
		}
		if _, ok := m[r.Day]; !ok {
			order = append(order, r.Day)
		}
		m[r.Day] += r.CostUSD
	}
	var costs []float64
	for _, d := range order {
		costs = append(costs, m[d])
	}
	for i, j := 0, len(order)-1; i < j; i, j = i+1, j-1 {
		order[i], order[j] = order[j], order[i]
		costs[i], costs[j] = costs[j], costs[i]
	}
	return order, costs
}

func peakChartData(rows []struct {
	Day                   string
	Total                 int64
	PeakCalls             int64
	PeakCost              float64
	PeakInput, PeakOutput int64
	OffCalls              int64
	OffCost               float64
	OffInput, OffOutput   int64
}) ([]string, []float64, []float64) {
	var l []string
	var p, o []float64
	for _, r := range rows {
		l = append(l, r.Day)
		p = append(p, r.PeakCost)
		o = append(o, r.OffCost)
	}
	for i, j := 0, len(l)-1; i < j; i, j = i+1, j-1 {
		l[i], l[j] = l[j], l[i]
		p[i], p[j] = p[j], p[i]
		o[i], o[j] = o[j], o[i]
	}
	return l, p, o
}
