package market

import (
	"strings"
	"time"
)

var (
	locShanghai = mustLoadLoc("Asia/Shanghai", 8*3600)
	locNewYork  = mustLoadLoc("America/New_York", -5*3600)
)

func mustLoadLoc(name string, fallbackOffset int) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		return time.FixedZone(name, fallbackOffset)
	}
	return loc
}

// IsCNTradingTime reports whether A-share market is in trading session.
func IsCNTradingTime(now time.Time) bool {
	t := now.In(locShanghai)
	wd := t.Weekday()
	if wd == time.Saturday || wd == time.Sunday {
		return false
	}
	hm := t.Hour()*100 + t.Minute()
	return (hm >= 915 && hm <= 1135) || (hm >= 1300 && hm <= 1505)
}

// IsHKTradingTime reports whether Hong Kong market is in trading session.
func IsHKTradingTime(now time.Time) bool {
	t := now.In(locShanghai)
	wd := t.Weekday()
	if wd == time.Saturday || wd == time.Sunday {
		return false
	}
	hm := t.Hour()*100 + t.Minute()
	return (hm >= 930 && hm <= 1205) || (hm >= 1300 && hm <= 1610)
}

// IsUSTradingTime reports whether US regular market is open.
func IsUSTradingTime(now time.Time) bool {
	t := now.In(locNewYork)
	wd := t.Weekday()
	if wd == time.Saturday || wd == time.Sunday {
		return false
	}
	hm := t.Hour()*100 + t.Minute()
	return hm >= 930 && hm <= 1605
}

// IsAnyMarketOpen reports whether CN, HK, or US market is currently trading.
func IsAnyMarketOpen(now time.Time) bool {
	return IsCNTradingTime(now) || IsHKTradingTime(now) || IsUSTradingTime(now)
}

// MarketStatusSummary returns a concise status string for the title bar.
func MarketStatusSummary(now time.Time) string {
	parts := make([]string, 0, 3)
	if IsCNTradingTime(now) {
		parts = append(parts, "A股交易中")
	} else {
		parts = append(parts, "A股休市")
	}
	if IsHKTradingTime(now) {
		parts = append(parts, "港股交易中")
	} else {
		parts = append(parts, "港股休市")
	}
	if IsUSTradingTime(now) {
		parts = append(parts, "美股交易中")
	} else {
		parts = append(parts, "美股休市")
	}
	return strings.Join(parts, " · ")
}
