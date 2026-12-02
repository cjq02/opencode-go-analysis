package quota

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// 文档页只保留 5h/周/月占月限额的百分比说明；
// 每模型月限额已迁到 Console 的 Go 页面（2026-11 实测）。
const docsURL = "https://opencode.ai/docs/console/go/"

// modelsURL 的 SSR 表格里每行带 data-model 与 Go/Go Plus 的月限额。
const modelsURL = "https://opencode.ai/console/go"

// Quota 来自文档的额度（USD）。
// 新版文档（/docs/console/go/）不再给出全局 5h/周/月 $ 金额，
// 而是「每模型各有月限额；5h = 月限额 20%、周 = 50%、月 = 100%」。
// FiveHour/Weekly/Monthly 为典型单模型口径（$60 × 百分比）供展示与汇总回退，
// 真正参与满额估算的是 PerModel + FiveHourPct/WeeklyPct。
type Quota struct {
	FiveHour float64 `json:"fiveHour"`
	Weekly   float64 `json:"weekly"`
	Monthly  float64 `json:"monthly"`
	// FiveHourPct/WeeklyPct 为 5h/周窗口占月限额的百分比（新版文档 20/50）
	FiveHourPct float64   `json:"fiveHourPct"`
	WeeklyPct   float64   `json:"weeklyPct"`
	Source      string    `json:"source"`
	FetchedAt   time.Time `json:"fetchedAt"`
	// PerModel 按模型归一化 key -> 月度使用额度 USD（来自“Monthly limit”列）
	PerModel map[string]float64 `json:"perModel"`
}

var Default = Quota{
	FiveHour: 12, Weekly: 30, Monthly: 60,
	FiveHourPct: 20, WeeklyPct: 50,
	Source: "hardcoded", PerModel: defaultPerModelQuotas,
}

// defaultPerModelQuotas 文档 Go 套餐表「Monthly limit」列的硬编码兜底
// （2026-11-24 与 https://opencode.ai/console/go 一致），避免抓取失败时
// GetPerModel 回退到 $60 导致“额度都变成 60”。
var defaultPerModelQuotas = map[string]float64{
	// 2026-11-24 与 https://opencode.ai/console/go 实测一致
	"omen-alpha":                 100,
	"glm-5.3-flash":              60,
	"glm-5.3":                    200,
	"glm-5.2":                    60,
	"kimi-k3":                    15,
	"kimi-k3.1-pro":              15,
	"kimi-k2.7-code":             60,
	"kimi-k2.6":                  60,
	"longcat-2.5":                60,
	"longcat-2.0":                60,
	"mimo-v2.6-flash":            60,
	"mimo-v2.6-pro":              15,
	"mimo-v2.5":                  60,
	"mimo-v2.5-pro":              15,
	"minimax-m3":                 60,
	"minimax-m3.1-flash":         20,
	"minimax-m2.7":               60,
	"muse-spark-1.3-contributor": 60,
	"muse-spark-1.2-contributor": 60,
	"qwen4-max":                  15,
	"qwen3.8-max":                15,
	"qwen3.8-flash":              30,
	"qwen3.7-plus":               60,
	"deepseek-v4-pro":            15,
	"deepseek-v4-flash":          30,
	// 限时 4x 提升后为 $100（2026-11 实测）
	"deepseek-v4.1-flash":          100,
	"hy4-flash":                    100,
	"deepseek-v4-flash-vision-exp": 15,
	"step-5-preview":               15,
	"gemini-4-argon":               30,
	"hy4-preview":                  30,
	"hy4":                          60,
	"hy3":                          60,
	"space-bunny":                  30,
	"grok-4.7":                     15,
	"grok-4.6":                     15,
	"gpt-6-luna":                   15,
	"gpt-5.6-luna":                 15,
	"claude-haiku-5-5":             15,
	// 文档显示名归一化产物（点保留），与上面的官方 ID 双写兜底
	"claude-haiku-5.5": 15,
}

// Fetch 爬取文档解析额度，失败返回 error，调用方可回退 Default。
// 百分比取自文档页，每模型月限额取自 Console 的 Go 页面。
func Fetch(ctx context.Context) (Quota, error) {
	docsHTML, err := fetchURL(ctx, docsURL)
	if err != nil {
		return Quota{}, err
	}
	q, err := Parse(docsHTML)
	if err != nil {
		return Quota{}, err
	}
	if modelsHTML, err := fetchURL(ctx, modelsURL); err == nil {
		if pm := parseConsoleModels(modelsHTML); len(pm) > 0 {
			q.PerModel = pm
		}
	}
	if len(q.PerModel) == 0 {
		return Quota{}, fmt.Errorf("parse quota failed: no per-model limits")
	}
	return q, nil
}

func fetchURL(ctx context.Context, u string) (string, error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", u, nil)
	req.Header.Set("User-Agent", "opencode-go-analysis/1.0")
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("%s: status %d", u, resp.StatusCode)
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

var (
	re5h      = regexp.MustCompile(`5\s*小时限制[^0-9]*([0-9]+(?:\.[0-9]+)?)\s*美元`)
	reWeekly  = regexp.MustCompile(`每周限制[^0-9]*([0-9]+(?:\.[0-9]+)?)\s*美元`)
	reMonthly = regexp.MustCompile(`每月限制[^0-9]*([0-9]+(?:\.[0-9]+)?)\s*美元`)
	// 旧版中文列表格式：<li><strong>5 小时限制</strong> — $12 的使用额度</li>
	// 必须要求 </strong> 避免误匹配表头 <th>每月限制</th> 到首个价格 $0.20
	re5hNew      = regexp.MustCompile(`5\s*小时限制\s*</strong>[^$0-9]{0,20}\$([0-9]+(?:\.[0-9]+)?)`)
	reWeeklyNew  = regexp.MustCompile(`每周限制\s*</strong>[^$0-9]{0,20}\$([0-9]+(?:\.[0-9]+)?)`)
	reMonthlyNew = regexp.MustCompile(`每月限制\s*</strong>[^$0-9]{0,20}\$([0-9]+(?:\.[0-9]+)?)`)
	// 新版英文文档：无全局 $ 金额，只有占月限额的百分比。
	// 2026-10 版："5-hour — 20% of the monthly limit; weekly — 50%; ..."
	// 2026-11 版："The 5-hour limit is 20% of your monthly allowance.
	//  The weekly limit is 50% of your monthly allowance."
	re5hPct        = regexp.MustCompile(`5-hour\s*[—–-]\s*(\d+)\s*%`)
	reWeeklyPct    = regexp.MustCompile(`weekly\s*[—–-]\s*(\d+)\s*%`)
	re5hPctNew     = regexp.MustCompile(`5-hour limit is\s*(\d+)\s*%`)
	reWeeklyPctNew = regexp.MustCompile(`weekly limit is\s*(\d+)\s*%`)
)

func findQuota(reNew, reOld *regexp.Regexp, html string) string {
	if m := reNew.FindStringSubmatch(html); m != nil {
		return m[1]
	}
	if m := reOld.FindStringSubmatch(html); m != nil {
		return m[1]
	}
	return ""
}

// Parse 解析文档额度。新版文档只有「每模型月限额 + 5h/周百分比」，
// 旧版中文文档还有全局 $12/$30/$60 —— 两者兼容：
//   - 全局 $ 金额可选：旧格式直接取；新格式由 Monthly × 百分比派生
//   - 百分比可选：未解析到时按文档默认 20/50
//   - 只要 per-model 表有结果即成功；两者皆空才报错
func Parse(html string) (Quota, error) {
	perModel := parsePerModelQuotas(html)
	// 全局 $ 金额（旧版中文文档）
	s5 := findQuota(re5hNew, re5h, html)
	sW := findQuota(reWeeklyNew, reWeekly, html)
	sM := findQuota(reMonthlyNew, reMonthly, html)
	// 5h/周占月限额百分比（新版英文文档；旧版无此文案时用默认）
	pct5, pctW := 20.0, 50.0
	if m := findQuota(re5hPctNew, re5hPct, html); m != "" {
		fmt.Sscan(m, &pct5)
	}
	if m := findQuota(reWeeklyPctNew, reWeeklyPct, html); m != "" {
		fmt.Sscan(m, &pctW)
	}
	q := Quota{
		FiveHourPct: pct5,
		WeeklyPct:   pctW,
		Monthly:     60, // 典型单模型月限额（Go 套餐多数模型 $60），仅作展示/汇总回退
		Source:      docsURL,
		FetchedAt:   time.Now(),
	}
	// 旧格式解析到的全局金额优先（语义即全局口径）；新格式按 $60 × 百分比派生
	if s5 != "" && sW != "" && sM != "" {
		fmt.Sscan(s5, &q.FiveHour)
		fmt.Sscan(sW, &q.Weekly)
		fmt.Sscan(sM, &q.Monthly)
	} else {
		q.FiveHour = q.Monthly * pct5 / 100
		q.Weekly = q.Monthly * pctW / 100
	}
	// 文档页已不再含每模型限额表，per-model 由 Fetch 从 Console 页合并；
	// 这里为空时保持为空，由调用方决定是否回退。
	q.PerModel = perModel
	return q, nil
}

func parsePerModelQuotas(html string) map[string]float64 {
	// 先按行切分再逐行匹配：单元格里的 .*? 绝不能跨 </tr>，
	// 否则遇到异形行（如 V4.1 的 <del>/<strong> 行）会跨行抓到别行的值毒化结果。
	reTR := regexp.MustCompile(`(?s)<tr>(.*?)</tr>`)
	// 限时加成行：末列形如 <del>$15</del> <strong>$60</strong>（如 DeepSeek V4.1 Flash 4x），
	// 取 <strong> 中的当前生效值，优先于常规解析。
	// 中间价格列用 [^<]*（纯文本），杜绝跨单元格/跨行。
	reRowStrong := regexp.MustCompile(`\A\s*<td[^>]*>(.*?)</td>(?:\s*<td[^>]*>[^<]*</td>){4}\s*<td[^>]*>.*?<strong>\$([0-9]+(?:\.[0-9]+)?)</strong>.*?</td>`)
	// 常规行：末列兼容 <td><strong>$60</strong></td> 新版格式。
	reRow := regexp.MustCompile(`\A\s*<td[^>]*>(.*?)</td>(?:\s*<td[^>]*>[^<]*</td>){4}\s*<td[^>]*>(?:<[^>]+>)*\$([0-9]+(?:\.[0-9]+)?)(?:<[^>]+>)*\s*</td>`)
	out := map[string]float64{}
	collect := func(m []string) {
		rawModel := stripTags(m[1])
		val := m[2]
		var usd float64
		fmt.Sscan(val, &usd)
		key := normalizeModel(rawModel)
		if key == "" {
			return
		}
		// 同一模型多行（如 Off-Peak/Peak）取首值；加成行的生效值已优先写入，不被覆盖
		if _, exists := out[key]; !exists {
			out[key] = usd
		}
		// digit.digit ↔ digit-digit 变体一并登记（如 claude-haiku-5.5 ↔ claude-haiku-5-5），
		// 使 DB 里的官方模型 ID 无需依赖 GetPerModel 运行时兜底也能命中。
		if alt := digitSepVariant(key); alt != key {
			if _, exists := out[alt]; !exists {
				out[alt] = usd
			}
		}
	}
	for _, m := range reTR.FindAllStringSubmatch(html, -1) {
		tr := m[1]
		if mm := reRowStrong.FindStringSubmatch(tr); mm != nil {
			collect(mm)
			continue
		}
		if mm := reRow.FindStringSubmatch(tr); mm != nil {
			collect(mm)
		}
	}
	return out
}

var (
	// Console Go 页每行：<tr ... data-model="deepseek-v4.1-flash" data-layer="model-row">
	reConsoleRow = regexp.MustCompile(`(?s)<tr[^>]*data-model="([^"]+)"[^>]*data-layer="model-row".*?</tr>`)
	// usage 单元格内有 Go / Go Plus 两列；优先用 sr-only 可访问文本取值。
	reConsoleUsageCell = regexp.MustCompile(`(?s)<td[^>]*data-allowance-type="usage"[^>]*>(.*?)</td>`)
	// 形如 `<span class="sr-only">Go: $100; Go Plus: $200</span>`。
	reConsoleGoSR = regexp.MustCompile(`Go:\s*\$([0-9]+(?:\.[0-9]+)?)`)
	reConsoleUSD  = regexp.MustCompile(`\$([0-9]+(?:\.[0-9]+)?)`)
)

// parseConsoleModels 解析 https://opencode.ai/console/go 的 SSR 表格，
// 返回 data-model（官方模型 ID）-> Go 套餐月限额 USD。
//
// 2026-12 起金额被包在多层 span 里（current-value > span > span > $100），
// 旧正则要求 $ 紧跟 current-value，导致全部模型解析失败并回退到 $60。
// 现在优先取 usage 单元格的 sr-only 文本（Go: $100; Go Plus: $200），
// 回退时截取 Go 列可见文本再取首个 $ 金额，兼容旧版扁平结构。
func parseConsoleModels(html string) map[string]float64 {
	out := map[string]float64{}
	for _, m := range reConsoleRow.FindAllStringSubmatch(html, -1) {
		key := normalizeModel(m[1])
		if key == "" {
			continue
		}
		um := reConsoleUsageCell.FindStringSubmatch(m[0])
		if um == nil {
			continue
		}
		usd := parseConsoleGoUSD(um[1])
		if usd <= 0 { // 免费模型的 ∞ 不是金额，跳过（走 GetPerModel 回退）
			continue
		}
		if _, exists := out[key]; !exists {
			out[key] = usd
		}
		if alt := digitSepVariant(key); alt != key {
			if _, exists := out[alt]; !exists {
				out[alt] = usd
			}
		}
	}
	return out
}

// parseConsoleGoUSD 从 usage 单元格取 Go 套餐金额，不误取 Go Plus 的值。
func parseConsoleGoUSD(cell string) float64 {
	if mm := reConsoleGoSR.FindStringSubmatch(cell); mm != nil {
		var usd float64
		if _, err := fmt.Sscan(mm[1], &usd); err == nil && usd > 0 {
			return usd
		}
	}
	// 回退：只取 Go 列可见文本（Go Plus 起点之前），去标签后匹配首个 $ 金额。
	if idx := strings.Index(cell, `data-plan="go-plus"`); idx >= 0 {
		cell = cell[:idx]
	}
	if mm := reConsoleUSD.FindStringSubmatch(stripTags(cell)); mm != nil {
		var usd float64
		if _, err := fmt.Sscan(mm[1], &usd); err == nil {
			return usd
		}
	}
	return 0
}

func stripTags(s string) string {
	re := regexp.MustCompile(`<[^>]+>`)
	return strings.TrimSpace(re.ReplaceAllString(s, ""))
}

func normalizeModel(s string) string {
	// 去掉括号及内容（兼容半角/全角），如 "DeepSeek V4 Flash （Off-Peak）" -> "DeepSeek V4 Flash"
	if idx := strings.IndexAny(s, "(（"); idx >= 0 {
		s = s[:idx]
	}
	s = strings.TrimSpace(s)
	s = strings.ToLower(s)
	s = strings.ReplaceAll(s, " ", "-")
	s = strings.ReplaceAll(s, "_", "-")
	// 合并多余 -
	reDash := regexp.MustCompile(`-+`)
	s = reDash.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	return s
}

// DeepSeek 文档定价（https://opencode.ai/docs/zh-cn/go/，每 1M tokens 美元）。
// 峰时：周一至周五 01:00-04:00 / 06:00-10:00 UTC（即北京时间 09:00-12:00 / 14:00-18:00），
// 其余时段（含周末）为谷时；峰价约为谷价 2 倍。
type DeepSeekPrice struct {
	Input     float64
	Output    float64
	CacheRead float64
	QuotaUSD  float64
}

var DeepSeekDocs = map[string]DeepSeekPrice{
	"deepseek-v4.1-flash (Off-Peak)":          {Input: 0.15, Output: 0.60, CacheRead: 0.003, QuotaUSD: 100},
	"deepseek-v4.1-flash (Peak)":              {Input: 0.30, Output: 1.20, CacheRead: 0.006, QuotaUSD: 100},
	"deepseek-v4-flash (Off-Peak)":            {Input: 0.22, Output: 0.66, CacheRead: 0.007, QuotaUSD: 30},
	"deepseek-v4-flash (Peak)":                {Input: 0.44, Output: 1.32, CacheRead: 0.014, QuotaUSD: 30},
	"deepseek-v4-flash-vision-exp (Off-Peak)": {Input: 0.22, Output: 0.66, CacheRead: 0.007, QuotaUSD: 15},
	"deepseek-v4-flash-vision-exp (Peak)":     {Input: 0.44, Output: 1.32, CacheRead: 0.014, QuotaUSD: 15},
	"deepseek-v4-pro (Off-Peak)":              {Input: 0.66, Output: 1.98, CacheRead: 0.022, QuotaUSD: 15},
	"deepseek-v4-pro (Peak)":                  {Input: 1.32, Output: 3.96, CacheRead: 0.044, QuotaUSD: 15},
}

// deepSeekRefMix 文档「Estimated requests」给出的典型单请求结构：
// 输入（未命中）/ 缓存读取 / 输出 tokens。峰/谷沿用同一结构，
// 这样按文档单价换算满额 tokens 时能体现「峰价约为谷价 2 倍」，
// 而不会被各时段实际缓存命中率差异抵消。
var deepSeekRefMix = map[string][3]float64{
	"deepseek-v4.1-flash": {410, 71300, 310},
	"deepseek-v4-pro":     {750, 82000, 290},
}

// DeepSeekEstimate 按文档单价与典型请求结构估算某峰/谷模型的
// 每亿输入 tokens 成本（含缓存）与满额可用输入 tokens。
// model 需带 "（Peak）"/"（Off-Peak）" 后缀；未收录的模型返回 ok=false。
func DeepSeekEstimate(model string, quotaUSD float64) (per100M float64, maxMonthly int64, ok bool) {
	lower := strings.ToLower(model)
	// 仅峰/谷拆分行（带 Peak/Off-Peak 后缀）适用；未拆分的普通行仍用实际成本口径。
	if !strings.Contains(lower, "peak") {
		return 0, 0, false
	}
	isPeak := !strings.Contains(lower, "off-peak")
	base := normalizeModel(model)
	mix, hasMix := deepSeekRefMix[base]
	if !hasMix {
		return 0, 0, false
	}
	suffix := " (Off-Peak)"
	if isPeak {
		suffix = " (Peak)"
	}
	p, hasPrice := DeepSeekDocs[base+suffix]
	if !hasPrice {
		return 0, 0, false
	}
	in, cached, out := mix[0], mix[1], mix[2]
	tokens := in + cached
	if tokens <= 0 {
		return 0, 0, false
	}
	// 文档单价为 $/1M tokens；换算成每亿输入 tokens（含缓存）成本。
	cost := (in*p.Input + cached*p.CacheRead + out*p.Output) / 1e6
	per100M = cost / tokens * 1e8
	if quotaUSD > 0 && per100M > 0 {
		maxMonthly = int64(quotaUSD / per100M * 1e8)
	}
	return per100M, maxMonthly, true
}

// PeakHoursNote 峰时段说明（北京时间）
const PeakHoursNote = "峰时：周一至周五 北京时间 09:00-12:00 / 14:00-18:00（UTC 01:00-04:00 / 06:00-10:00），其余为谷时"

var (
	reDigitDot  = regexp.MustCompile(`(\d)\.(\d)`)
	reDigitDash = regexp.MustCompile(`(\d)-(\d)`)
)

// digitSepVariant 在 digit.digit 与 digit-digit 之间互换。
// 官方模型 ID 有时代号用 - 代 .（claude-haiku-5-5），文档显示名则保留点
// （"Claude Haiku 5.5" → claude-haiku-5.5），需双向兜底。
func digitSepVariant(s string) string {
	if reDigitDot.MatchString(s) {
		return reDigitDot.ReplaceAllString(s, "$1-$2")
	}
	return reDigitDash.ReplaceAllString(s, "$1.$2")
}

// LookupPerModel 按与 GetPerModel 相同的顺序查找抓取到的额度表。
// ok=false 表示未取到该模型额度，调用方需要显式提示，不能静默回退。
func (q Quota) LookupPerModel(model string) (float64, bool) {
	key := normalizeModel(model)
	if v, ok := q.PerModel[key]; ok {
		return v, true
	}
	// 尝试去掉版本号后的匹配，如 deepseek-v4-flash
	if v, ok := q.PerModel[strings.ToLower(model)]; ok {
		return v, true
	}
	// digit.digit ↔ digit-digit 变体（claude-haiku-5-5 ↔ claude-haiku-5.5）
	if v, ok := q.PerModel[digitSepVariant(key)]; ok {
		return v, true
	}
	return 0, false
}

// GetPerModel 返回归一化后的按模型额度，未命中则回退 monthly 通用额度
func (q Quota) GetPerModel(model string) float64 {
	if v, ok := q.LookupPerModel(model); ok {
		return v
	}
	if q.Monthly != 0 {
		return q.Monthly
	}
	return Default.Monthly
}
