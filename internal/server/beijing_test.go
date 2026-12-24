package server

import (
	"testing"
	"time"
)

func TestBeijingDay(t *testing.T) {
	cases := []struct {
		name string
		at   time.Time
		want string
	}{
		// UTC 12-24 17:52 = 北京 12-25 01:52，统计应算 12-25。
		{"凌晨换日", time.Date(2026, 12, 24, 17, 52, 0, 0, time.UTC), "2026-12-25"},
		// UTC 12-24 15:59:59 = 北京 12-24 23:59:59，仍是 12-24。
		{"换日前一秒", time.Date(2026, 12, 24, 15, 59, 59, 0, time.UTC), "2026-12-24"},
		{"北京时间零点", time.Date(2026, 12, 24, 16, 0, 0, 0, time.UTC), "2026-12-25"},
	}
	for _, tc := range cases {
		if got := beijingDay(tc.at); got != tc.want {
			t.Errorf("%s: beijingDay(%s) = %q, want %q", tc.name, tc.at, got, tc.want)
		}
	}
}
