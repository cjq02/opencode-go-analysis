package server

import (
	"errors"
	"strings"
	"testing"
	"time"
)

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
