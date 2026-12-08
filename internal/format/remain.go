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
	return fmt.Sprintf("%02d小时%02d分", minutes/minutesPerHour, minutes%minutesPerHour)
}
