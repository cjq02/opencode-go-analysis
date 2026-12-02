package server

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opencode-go-analysis/internal/quota"
)

// 未取到额度的模型必须在“周期额度”行上留下标记，不能悄悄显示 $60。
func TestQuotaEstimateCycleMarksFallback(t *testing.T) {
	orig := currentQuota
	defer func() { currentQuota = orig }()
	currentQuota = quota.Quota{
		FiveHour: 12, Weekly: 30, Monthly: 60, FiveHourPct: 20, WeeklyPct: 50,
		PerModel: map[string]float64{"known": 100},
	}
	rows := []struct {
		Model           string
		Count           int64
		CostUSD         float64
		InputTokens     int64
		OutputTokens    int64
		ReasoningTokens int64
		CacheRead       int64
		CacheWrite5m    int64
		CacheWrite1h    int64
	}{
		{Model: "known", Count: 1, CostUSD: 2, InputTokens: 1_000_000},
		{Model: "unknown", Count: 1, CostUSD: 2, InputTokens: 1_000_000},
	}
	_, got := quotaEstimateCycle(rows, "test cycle")
	flags := map[string]bool{}
	for _, r := range got {
		flags[r.Model] = r.QuotaFallback
	}
	if flags["known"] {
		t.Error("命中额度表的模型不应标记兜底")
	}
	if !flags["unknown"] {
		t.Errorf("未取到额度的模型应标记兜底，rows=%+v", got)
	}
}

func TestQuotaAlertText(t *testing.T) {
	now := time.Date(2026, 12, 2, 16, 0, 0, 0, time.UTC)
	cases := []struct {
		name      string
		fallback  int
		fetchedAt time.Time
		lastErr   error
		errAt     time.Time
		want      string
	}{
		{"正常", 0, now.Add(-time.Hour), nil, time.Time{}, ""},
		{"从未成功", 0, time.Time{}, nil, time.Time{}, "尚未成功获取"},
		{"上次失败", 0, now.Add(-2 * time.Hour), errors.New("parse quota failed: no per-model limits"), now.Add(-time.Minute), "刷新失败"},
		{"模型兜底", 3, now.Add(-time.Hour), nil, time.Time{}, "3 个模型未取到额度"},
		{"超过刷新周期", 0, now.Add(-25 * time.Hour), nil, time.Time{}, "超过 24h 未更新"},
	}
	for _, c := range cases {
		got := quotaAlertText(c.fallback, c.fetchedAt, c.lastErr, c.errAt, now)
		if c.want == "" && got != "" {
			t.Errorf("%s: got %q, want empty", c.name, got)
		}
		if c.want != "" && !strings.Contains(got, c.want) {
			t.Errorf("%s: got %q, want containing %q", c.name, got, c.want)
		}
	}
}
