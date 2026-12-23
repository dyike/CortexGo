package livetrade

import (
	"errors"
	"strings"
	"time"
	_ "time/tzdata"
)

var ErrMarketClosed = errors.New("当前市场休市，AI 交易员已打烊")

var newYork = func() *time.Location {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		panic(err)
	}
	return loc
}()

var hongKong = func() *time.Location {
	loc, err := time.LoadLocation("Asia/Hong_Kong")
	if err != nil {
		panic(err)
	}
	return loc
}()

// MarketLocation returns the exchange timezone for "hk" (Asia/Hong_Kong) or "us" (America/New_York).
func MarketLocation(mkt string) *time.Location {
	return marketLocation(mkt)
}

func marketLocation(mkt string) *time.Location {
	if strings.EqualFold(mkt, "hk") {
		return hongKong
	}
	return newYork
}

// ResolveLiveMarket resolves "auto" (or empty) to the currently active or next-opening
// market ("hk" during HKEX daytime & lunch break or when HKEX opens next; "us" during NYSE
// hours or when NYSE opens next). Explicit "us" or "hk" overrides automatic switching.
func ResolveLiveMarket(pref string, now time.Time) string {
	switch strings.ToLower(strings.TrimSpace(pref)) {
	case "us":
		return "us"
	case "hk":
		return "hk"
	}
	hkOpen, _ := hkSessionAt(now)
	hkPhase, _, _, _ := sessionPhaseForMarket("hk", now)
	usOpen, _ := sessionAt(now)
	if !now.Before(hkOpen) || hkPhase == "lunch_break" {
		return "hk"
	}
	if !now.Before(usOpen) {
		return "us"
	}
	if hkOpen.Before(usOpen) {
		return "hk"
	}
	return "us"
}

// sessionAtForMarket returns the current or next regular trading session for "us" (NYSE) or "hk" (HKEX).
func sessionAtForMarket(mkt string, now time.Time) (open, close time.Time) {
	if strings.EqualFold(mkt, "hk") {
		return hkSessionAt(now)
	}
	return sessionAt(now)
}

// hkSessionAt returns the current or next HKEX regular equity trading session:
// Morning 09:30-12:00 HKT and Afternoon 13:00-16:00 HKT (excluding lunch break & major holidays).
func hkSessionAt(now time.Time) (open, close time.Time) {
	t := now.In(hongKong)
	day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, hongKong)
	for ; ; day = day.AddDate(0, 0, 1) {
		kind := hkSessionKind(day)
		if kind == 0 {
			continue
		}
		mOpen := time.Date(day.Year(), day.Month(), day.Day(), 9, 30, 0, 0, hongKong)
		mClose := time.Date(day.Year(), day.Month(), day.Day(), 12, 0, 0, 0, hongKong)
		if now.Before(mClose) {
			return mOpen, mClose
		}
		if kind == 1 {
			// Half-day (Christmas Eve / New Year's Eve): morning session only
			continue
		}
		aOpen := time.Date(day.Year(), day.Month(), day.Day(), 13, 0, 0, 0, hongKong)
		aClose := time.Date(day.Year(), day.Month(), day.Day(), 16, 0, 0, 0, hongKong)
		if now.Before(aClose) {
			return aOpen, aClose
		}
	}
}

// hkSessionKind returns 0=closed, 1=half-day (morning only), 2=full day (morning+afternoon).
func hkSessionKind(day time.Time) int {
	w := day.Weekday()
	if w == time.Saturday || w == time.Sunday {
		return 0
	}
	y, m, d := day.Date()
	// Major fixed HKEX holidays (New Year, Labour Day, HKSAR Day, National Day, Christmas)
	switch {
	case m == time.January && d == 1,
		m == time.May && d == 1,
		m == time.July && d == 1,
		m == time.October && d == 1,
		m == time.December && (d == 25 || d == 26):
		return 0
	case (m == time.March || m == time.April) && w == time.Friday && day.YearDay() == easterSunday(y).YearDay()-2:
		return 0
	case (m == time.March || m == time.April) && w == time.Monday && day.YearDay() == easterSunday(y).YearDay()+1:
		return 0
	case (m == time.December && (d == 24 || d == 31)):
		return 1
	}
	return 2
}

// sessionAt returns the current or next NYSE core equity session, excluding
// extended hours. https://www.nyse.com/trade/hours-calendars
func sessionAt(now time.Time) (open, close time.Time) {
	t := now.In(newYork)
	open = time.Date(t.Year(), t.Month(), t.Day(), 9, 30, 0, 0, newYork)
	for ; ; open = open.AddDate(0, 0, 1) {
		hours := sessionLength(open)
		close = open.Add(hours)
		if hours > 0 && now.Before(close) {
			return
		}
	}
}

func sessionLength(day time.Time) time.Duration {
	y, m, d := day.Date()
	w := day.Weekday()
	if w == time.Saturday || w == time.Sunday {
		return 0
	}
	// Fixed holidays observed Friday or Monday. New Year's Day on
	// Saturday has no substitute trading holiday.
	observed := func(month time.Month, date int) bool {
		return m == month && (d == date || (d == date-1 && w == time.Friday) || (d == date+1 && w == time.Monday))
	}
	switch {
	case observed(time.January, 1), observed(time.June, 19), observed(time.July, 4), observed(time.December, 25):
		return 0
	case w == time.Monday && ((m == time.January || m == time.February) && d >= 15 && d <= 21 ||
		m == time.May && d >= 25 || m == time.September && d <= 7):
		return 0
	case (m == time.March || m == time.April) && w == time.Friday && day.YearDay() == easterSunday(y).YearDay()-2:
		return 0
	case m == time.November && w == time.Thursday && d >= 22 && d <= 28:
		return 0
	case m == time.November && w == time.Friday && d >= 23 && d <= 29,
		m == time.July && d == 3, m == time.December && d == 24:
		return 3*time.Hour + 30*time.Minute
	}
	return 6*time.Hour + 30*time.Minute
}

// Gregorian Easter (Meeus/Jones/Butcher) determines Good Friday.
func easterSunday(year int) time.Time {
	a, b, c := year%19, year/100, year%100
	f := (b + 8) / 25
	g := (b - f + 1) / 3
	h := (19*a + b - b/4 - g + 15) % 30
	l := (32 + 2*(b%4) + 2*(c/4) - h - c%4) % 7
	n := h + l - 7*((a+11*h+22*l)/451) + 114
	return time.Date(year, time.Month(n/31), n%31+1, 0, 0, 0, 0, newYork)
}

func nextDecisionTime(now time.Time, interval int) time.Time {
	return nextDecisionTimeForMarket("us", now, interval)
}

func nextDecisionTimeForMarket(mkt string, now time.Time, interval int) time.Time {
	open, close := sessionAtForMarket(mkt, now)
	if now.Before(open) {
		now = open
	}
	next := nextBarCloseTime(now, interval)
	if !next.Before(close) {
		open, _ = sessionAtForMarket(mkt, close)
		return nextBarCloseTime(open, interval)
	}
	return next
}

// sessionPhase classifies the current NYSE regular-session window for intraday trading discipline.
func sessionPhase(now time.Time) (phase string, sinceOpenMin, toCloseMin int, halfDay bool) {
	return sessionPhaseForMarket("us", now)
}

func sessionPhaseForMarket(mkt string, now time.Time) (phase string, sinceOpenMin, toCloseMin int, halfDay bool) {
	open, close := sessionAtForMarket(mkt, now)
	if strings.EqualFold(mkt, "hk") {
		hkDay := open.In(hongKong)
		halfDay = hkSessionKind(hkDay) == 1
		if now.Before(open) {
			if hkDay.Hour() == 13 && now.In(hongKong).Format("2006-01-02") == hkDay.Format("2006-01-02") {
				return "lunch_break", 0, 0, halfDay
			}
			return "closed", 0, 0, halfDay
		}
		sinceOpenMin = int(now.Sub(open).Minutes())
		toCloseMin = int(close.Sub(now).Minutes())
		switch {
		case toCloseMin <= 15 && open.In(hongKong).Hour() == 13:
			phase = "closing_bell"
		case sinceOpenMin < 15 && open.In(hongKong).Hour() == 9:
			phase = "open_drive"
		case open.In(hongKong).Hour() == 9:
			phase = "morning_session"
		case sinceOpenMin < 15 && open.In(hongKong).Hour() == 13:
			phase = "afternoon_open"
		default:
			phase = "afternoon_session"
		}
		return phase, sinceOpenMin, toCloseMin, halfDay
	}

	halfDay = close.Sub(open) < 6*time.Hour
	if now.Before(open) {
		return "closed", 0, 0, halfDay
	}
	sinceOpenMin = int(now.Sub(open).Minutes())
	toCloseMin = int(close.Sub(now).Minutes())
	switch {
	case toCloseMin <= 15:
		phase = "closing_bell"
	case sinceOpenMin < 15:
		phase = "open_drive"
	case halfDay:
		phase = "half_day_regular"
	case sinceOpenMin < 120:
		phase = "morning_trend"
	case toCloseMin <= 120:
		phase = "power_hour"
	default:
		phase = "midday_chop"
	}
	return phase, sinceOpenMin, toCloseMin, halfDay
}
