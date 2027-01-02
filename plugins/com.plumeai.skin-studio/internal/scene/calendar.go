// calendar.go 判断某一天属于哪个节日。
package scene

import "time"

type season int

const (
	seasonNone season = iota
	seasonWinter
	seasonNewYear
	seasonSpring
)

// springFestivals 是正月初一的公历日期（北京时间）。农历没有简单公式，2027 与 2030 年的朔月又紧贴零点，所以直接列表。
var springFestivals = [...]struct {
	year  int
	month time.Month
	day   int
}{
	{2026, 2, 17}, {2027, 2, 6}, {2028, 1, 26}, {2029, 2, 13}, {2030, 2, 3},
	{2031, 1, 23}, {2032, 2, 11}, {2033, 1, 31}, {2034, 2, 19}, {2035, 2, 8},
	{2036, 1, 28}, {2037, 2, 15}, {2038, 2, 4}, {2039, 1, 24}, {2040, 2, 12},
	{2041, 2, 1}, {2042, 1, 22}, {2043, 2, 10}, {2044, 1, 30}, {2045, 2, 17},
	{2046, 2, 6}, {2047, 1, 26}, {2048, 2, 14}, {2049, 2, 2}, {2050, 1, 23},
}

// seasonOn 返回 t 所在时区那一天的节日：冬日 12 月 18 至 30 日，新年 12 月 31 日至 1 月 3 日，春节除夕至正月初七。
func seasonOn(t time.Time) season {
	year, month, day := t.Date()
	switch {
	case month == time.December && day >= 18 && day <= 30:
		return seasonWinter
	case (month == time.December && day == 31) || (month == time.January && day <= 3):
		return seasonNewYear
	}
	today := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	for _, f := range springFestivals {
		if f.year != year {
			continue
		}
		first := time.Date(f.year, f.month, f.day, 0, 0, 0, 0, time.UTC)
		if days := int(today.Sub(first).Hours() / 24); days >= -1 && days <= 6 {
			return seasonSpring
		}
	}
	return seasonNone
}
