package format

import "testing"

func TestRemainDays(t *testing.T) {
	cases := []struct {
		days float64
		want string
	}{
		{3.25, "3.2天"},
		{1, "1.0天"},
		{0.5, "12:00"},
		{0.04166, "00:59"},
		{0, "00:00"},
		{-0.1, "00:00"},
	}
	for _, tc := range cases {
		if got := RemainDays(tc.days); got != tc.want {
			t.Errorf("RemainDays(%v) = %q, want %q", tc.days, got, tc.want)
		}
	}
}
