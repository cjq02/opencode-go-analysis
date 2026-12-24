package format

import "fmt"

const (
	minutesPerHour = 60
	hoursPerDay    = 24
	minutesPerDay  = minutesPerHour * hoursPerDay
)

// RemainDays 剩余天数 >=1 时显示为「x.x天」，小于 1 天时显示为「HH:MM」。
func RemainDays(days float64) string {
	if days >= 1 {
		return fmt.Sprintf("%.1f天", days)
	}
	if days < 0 {
		days = 0
	}
	minutes := int(days * minutesPerDay)
	return fmt.Sprintf("%d小时%d分", minutes/minutesPerHour, minutes%minutesPerHour)
}

// ResetIn 把距重置的秒数格式化为中文可读时长：
//
//	2594s     -> 43分14秒
//	281505s   -> 3天6小时11分
//	1255740s  -> 14天12小时49分
//	<=0       -> 即将重置
func ResetIn(sec int64) string {
	if sec <= 0 {
		return "即将重置"
	}
	days := sec / 86400
	hours := (sec % 86400) / 3600
	minutes := (sec % 3600) / 60
	seconds := sec % 60
	switch {
	case days > 0:
		if minutes > 0 {
			return fmt.Sprintf("%d天%d小时%d分", days, hours, minutes)
		}
		if hours > 0 {
			return fmt.Sprintf("%d天%d小时", days, hours)
		}
		return fmt.Sprintf("%d天", days)
	case hours > 0:
		if minutes > 0 {
			return fmt.Sprintf("%d小时%d分", hours, minutes)
		}
		return fmt.Sprintf("%d小时", hours)
	case minutes > 0:
		if seconds > 0 {
			return fmt.Sprintf("%d分%d秒", minutes, seconds)
		}
		return fmt.Sprintf("%d分", minutes)
	default:
		return fmt.Sprintf("%d秒", sec)
	}
}
