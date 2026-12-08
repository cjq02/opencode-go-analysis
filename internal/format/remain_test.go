package format

import "testing"

func TestRemainDays(t *testing.T) {
	cases := []struct {
		days float64
		want string
	}{
		{3.25, "3.2天"},
		{1, "1.0天"},
		{0.5, "12小时00分"},
		{0.04166, "00小时59分"},
		{0, "00小时00分"},
		{-0.1, "00小时00分"},
	}
	for _, tc := range cases {
		if got := RemainDays(tc.days); got != tc.want {
			t.Errorf("RemainDays(%v) = %q, want %q", tc.days, got, tc.want)
		}
	}
}
