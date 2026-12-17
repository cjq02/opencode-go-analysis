package server

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestIsAuthError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"未配置 cookie", errNoCookie, true},
		{"包装后的未配置 cookie", fmt.Errorf("runFetch: %w", errNoCookie), true},
		{"上游 401/403", errors.New("unauthorized: cookie expired (console api 401 body)"), true},
		{"包装后的上游 401", fmt.Errorf("page 0: %w", errors.New("unauthorized: cookie expired")), true},
		{"网络错误", errors.New("request /console/api/request-logs: dial tcp: i/o timeout"), false},
		{"数据库错误", errors.New("read db failed: connection refused"), false},
	}
	for _, c := range cases {
		if got := isAuthError(c.err); got != c.want {
			t.Errorf("%s: isAuthError(%v) = %v, want %v", c.name, c.err, got, c.want)
		}
	}
}

func TestFetchBackoff(t *testing.T) {
	cases := []struct {
		name     string
		interval time.Duration
		fails    int
		want     time.Duration
	}{
		{"首次失败保持周期", 5 * time.Minute, 1, 5 * time.Minute},
		{"第二次翻倍", 5 * time.Minute, 2, 10 * time.Minute},
		{"第三次继续翻倍", 5 * time.Minute, 3, 20 * time.Minute},
		{"超过封顶", 5 * time.Minute, 4, fetchBackoffCap},
		{"多次失败仍封顶", 5 * time.Minute, 20, fetchBackoffCap},
		{"周期本身已达封顶", 30 * time.Minute, 2, fetchBackoffCap},
	}
	for _, c := range cases {
		if got := fetchBackoff(c.interval, c.fails); got != c.want {
			t.Errorf("%s: fetchBackoff(%s, %d) = %s, want %s", c.name, c.interval, c.fails, got, c.want)
		}
	}
}

func TestPollFor(t *testing.T) {
	cases := []struct {
		interval time.Duration
		want     time.Duration
	}{
		{5 * time.Minute, 30 * time.Second},
		{2 * time.Minute, 30 * time.Second},
		{30 * time.Second, 7500 * time.Millisecond},
		{4 * time.Second, time.Second},
		{time.Second, time.Second},
		{0, 30 * time.Second},
		{-time.Minute, 30 * time.Second},
	}
	for _, c := range cases {
		if got := pollFor(c.interval); got != c.want {
			t.Errorf("pollFor(%s) = %s, want %s", c.interval, got, c.want)
		}
	}
}

func TestNextFetchInMs(t *testing.T) {
	s := &Server{}
	// 未启用定时抓取（只读 / fetch-interval=0）返回哨兵值 -1。
	if got := s.nextFetchInMs(); got != noNextFetch {
		t.Fatalf("unset nextFetchInMs = %d, want %d", got, noNextFetch)
	}
	// 已排期：返回剩余毫秒（允许少量执行耗时）。
	s.setNextFetchAt(time.Now().Add(2 * time.Second))
	if got := s.nextFetchInMs(); got <= 0 || got > 2100 {
		t.Fatalf("scheduled nextFetchInMs = %d, want within (0, 2100]", got)
	}
	// 已到点/正在抓取：返回 0，页面据此显示“刷新中…”。
	s.setNextFetchAt(time.Now().Add(-time.Second))
	if got := s.nextFetchInMs(); got != 0 {
		t.Fatalf("due nextFetchInMs = %d, want 0", got)
	}
	// 零值清空后回到未启用。
	s.setNextFetchAt(time.Time{})
	if got := s.nextFetchInMs(); got != noNextFetch {
		t.Fatalf("cleared nextFetchInMs = %d, want %d", got, noNextFetch)
	}
}

func TestJitter(t *testing.T) {
	const d = 5 * time.Minute
	for i := 0; i < 100; i++ {
		got := jitter(d)
		if got < d || got > d+d/10 {
			t.Fatalf("jitter(%s) = %s, want within [%s, %s]", d, got, d, d+d/10)
		}
	}
	if got := jitter(0); got != 0 {
		t.Errorf("jitter(0) = %s, want 0", got)
	}
}
