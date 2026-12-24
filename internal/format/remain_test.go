package format

import "testing"

func TestRemainDays(t *testing.T) {
	cases := []struct {
		days float64
		want string
	}{
		{3.25, "3.2天"},
		{1, "1.0天"},
		{0.5, "12小时0分"},
		{0.04166, "0小时59分"},
		{0, "0小时0分"},
		{-0.1, "0小时0分"},
	}
	for _, tc := range cases {
		if got := RemainDays(tc.days); got != tc.want {
			t.Errorf("RemainDays(%v) = %q, want %q", tc.days, got, tc.want)
		}
	}
}

func TestResetIn(t *testing.T) {
	cases := []struct {
		sec  int64
		want string
	}{
		{0, "即将重置"},
		{-5, "即将重置"},
		{14, "14秒"},
		{60, "1分"},
		{2594, "43分14秒"},
		{3600, "1小时"},
		{3660, "1小时1分"},
		{86400, "1天"},
		{90000, "1天1小时"},
		{281505, "3天6小时11分"},
		{1255740, "14天12小时49分"},
	}
	for _, tc := range cases {
		if got := ResetIn(tc.sec); got != tc.want {
			t.Errorf("ResetIn(%d) = %q, want %q", tc.sec, got, tc.want)
		}
	}
}
