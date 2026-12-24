package livetrade

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/dyike/CortexGo/internal/config"
	"github.com/dyike/CortexGo/internal/market"
)

const (
	// Swing / positive-expectancy strategy hard parameters.
	swingMaxDailyBuys        = 2     // Force selectivity: at most 2 new entries per trading day
	swingSymbolCooldownMin   = 60    // No rapid same-symbol churn or split orders
	swingFlipCooldownMin     = 45    // Wait 45m after any SELL before opening a new BUY
	swingMinHoldMin          = 60    // Hold at least 60m unless ATR hard stop or trailing profit triggers
	swingMaxRoundTripCostPct = 1.50  // Hard cost ceiling: reject inefficient orders above 1.50% round-trip friction
	swingMinHardStopPct      = -2.5  // Floor stop-loss (prevents entry fee + noise false triggers)
	swingMaxHardStopPct      = -6.0  // Cap stop-loss on ultra-volatile names
	swingTrailingActivatePct = 2.5   // Activate breakeven / trailing floor once unrealized profit reaches +2.5%
	swingChaseChangePct      = 6.0   // Block chasing intraday spikes already up > +6.0%
	swingChaseVWAPDistPct    = 2.5   // ...when extended > +2.5% above VWAP or at top of range
	swingChaseRangePosPct    = 85.0  // Top 15% of intraday range
	swingExhaustionRSI       = 78.0  // Overbought RSI6 climax threshold
	swingExhaustionRangePos  = 88.0  // Top 12% range with extreme RSI6
)

// EffectiveMaxPositionPct returns the effective single-position concentration limit.
// For small US Longbridge pools (<= $1,000), fixed $0.99/order platform fees require
// concentrated 1-2 position sizing (up to 55%) so round-trip friction stays under ~0.8%
// instead of fragmenting into $80-$130 mini-orders.
func EffectiveMaxPositionPct(cfg config.Config, mkt string) float64 {
	base := cfg.LiveMaxPositionPct
	if base <= 0 || base > 100 {
		base = 35
	}
	if cfg.IsLongbridgeExecution() && !config.IsHKMarket(mkt) {
		capUSD := cfg.BudgetFor(mkt)
		if capUSD > 0 && capUSD <= 1000 && base < 55 {
			return 55
		}
	}
	return base
}

// ComputeDynamicStopPct returns a negative percentage stop-loss scaled by the symbol's
// expected hourly volatility (ATR), bounded between -2.5% and -6.0%.
// High-volatility stocks (e.g. MP / MSTR) get wider breathing room so routine 15m-30m noise
// never shakes out a valid swing position, while low-vol ETFs keep tight -2.5% stops.
func ComputeDynamicStopPct(hourlyMovePct float64) float64 {
	if hourlyMovePct <= 0 || math.IsNaN(hourlyMovePct) || math.IsInf(hourlyMovePct, 0) {
		return swingMinHardStopPct
	}
	// Allow ~2.0x hourly ATR breathing room (minimum 2.5%, maximum 6.0%)
	stop := -math.Max(math.Abs(swingMinHardStopPct), hourlyMovePct*2.0)
	if stop < swingMaxHardStopPct {
		stop = swingMaxHardStopPct
	}
	return finiteOrZero(math.Round(stop*100) / 100)
}

// ComputeTrailingFloorPct returns the active trailing profit-protection floor (in % vs avg cost)
// once a position has reached peakUnrealizedPct >= +2.5%. Returns (0, false) if not yet activated.
func ComputeTrailingFloorPct(peakUnrealizedPct, hourlyMovePct float64) (float64, bool) {
	if peakUnrealizedPct < swingTrailingActivatePct {
		return 0, false
	}
	if peakUnrealizedPct < 5.0 {
		// Lock breakeven (+0.5% covers fees) while giving room to develop into a runner.
		return 0.5, true
	}
	trailDist := math.Max(1.8, hourlyMovePct*1.2)
	if trailDist > 4.0 {
		trailDist = 4.0
	}
	floor := peakUnrealizedPct - trailDist
	if floor < 1.5 {
		floor = 1.5
	}
	return finiteOrZero(math.Round(floor*100) / 100), true
}

// CheckEntryQuality enforces hard anti-chasing & exhaustion filters on BUY entries so the AI
// cannot FOMO into vertical +7% spikes at the top of the day's range (like chasing MP at +7.74%).
func CheckEntryQuality(canon string, tp snapshotTickerPayload) error {
	code := market.DisplayCode(canon)
	// 1. Parabolic spike chase guard: already up > +6% AND near intraday high or far above VWAP
	if tp.ChangePct >= swingChaseChangePct {
		aboveVWAP := tp.VWAP > 0 && tp.Last > 0 && ((tp.Last-tp.VWAP)/tp.VWAP*100) >= swingChaseVWAPDistPct
		if tp.RangePosPct >= swingChaseRangePosPct || aboveVWAP {
			return fmt.Errorf("触发防追高风控：%s 日内已暴涨 %+.2f%%（区间位置 %.0f%%），严禁在高潮末端追高接盘，请等待回踩 VWAP/均线再介入",
				code, tp.ChangePct, tp.RangePosPct)
		}
	}
	// 2. Short-term climax exhaustion guard: extreme RSI6 + pinned at intraday high
	if tp.RSI6 >= swingExhaustionRSI && tp.RangePosPct >= swingExhaustionRangePos && tp.ChangePct >= 2.0 {
		return fmt.Errorf("触发超买防追高风控：%s RSI6=%.1f 且贴近日内极高点(%.0f%%)，禁止在情绪高潮顶峰追买",
			code, tp.RSI6, tp.RangePosPct)
	}
	// 3. Daily downtrend warning: block counter-trend longs on stocks deep below daily MA20
	// unless it's an inverse hedge ETF (PSQ / SQQQ / 07552.HK / 07500.HK).
	if tp.DailyTrend == "downtrend" && tp.DistFromMA20DayPct <= -5.0 && !isInverseHedgeCode(code) {
		return fmt.Errorf("触发趋势过滤风控：%s 日线处于弱势下跌趋势（低于20日均线 %.1f%%），不做逆势抢反弹",
			code, tp.DistFromMA20DayPct)
	}
	return nil
}

func isInverseHedgeCode(displayCode string) bool {
	switch strings.ToUpper(strings.TrimSpace(displayCode)) {
	case "PSQ", "SQQQ", "SH", "SDS", "07552.HK", "07500.HK":
		return true
	}
	return false
}

// ComputeDailyTrend classifies a symbol's daily trend ("uptrend" | "downtrend" | "range")
// and percentage distance from its 20-day moving average.
func ComputeDailyTrend(bars []market.KLineBar) (trend string, distMA20Pct float64) {
	if len(bars) < 20 {
		return "range", 0
	}
	n := len(bars)
	lastClose := bars[n-1].Close
	if lastClose <= 0 {
		return "range", 0
	}
	sum20 := 0.0
	for i := n - 20; i < n; i++ {
		sum20 += bars[i].Close
	}
	ma20 := sum20 / 20.0
	sum5 := 0.0
	for i := n - 5; i < n; i++ {
		sum5 += bars[i].Close
	}
	ma5 := sum5 / 5.0
	if ma20 <= 0 {
		return "range", 0
	}
	dist := (lastClose - ma20) / ma20 * 100
	dist = finiteOrZero(math.Round(dist*100) / 100)
	switch {
	case lastClose > ma20 && ma5 >= ma20*0.995:
		return "uptrend", dist
	case lastClose < ma20 && ma5 <= ma20*1.005:
		return "downtrend", dist
	default:
		return "range", dist
	}
}

// PositionRiskMetrics summarizes dynamic ATR stop, peak tracking, trailing floor,
// and fee-adjusted price PnL for an open position.
type PositionRiskMetrics struct {
	HoldMinutes        int     `json:"hold_minutes"`
	PricePnLPct        float64 `json:"price_pnl_pct"`
	PeakUnrealizedPct  float64 `json:"peak_unrealized_pct"`
	DynamicStopPct     float64 `json:"dynamic_stop_pct"`
	TrailingActive     bool    `json:"trailing_active,omitempty"`
	TrailingFloorPct   float64 `json:"trailing_floor_pct,omitempty"`
	BreachedHardStop   bool    `json:"breached_hard_stop,omitempty"`
	BreachedTrailing   bool    `json:"breached_trailing,omitempty"`
	TwoBarBelowVWAP    bool    `json:"two_bar_below_vwap,omitempty"`
}

func computePositionRisk(
	now time.Time,
	pos LivePositionView,
	entryFillPrice decimal.Decimal,
	entryTime time.Time,
	peakPct float64,
	hourlyMovePct float64,
	twoBarBelowVWAP bool,
) PositionRiskMetrics {
	holdMin := 0
	if !entryTime.IsZero() && now.After(entryTime) {
		holdMin = int(now.Sub(entryTime).Minutes())
	}
	pricePnL := pos.UnrealizedPct
	if entryFillPrice.IsPositive() && pos.LastPrice.IsPositive() {
		pricePnL, _ = pos.LastPrice.Sub(entryFillPrice).Div(entryFillPrice).Mul(decimal.NewFromInt(100)).Float64()
		pricePnL = finiteOrZero(math.Round(pricePnL*100) / 100)
	}
	if pos.UnrealizedPct > peakPct {
		peakPct = pos.UnrealizedPct
	}
	dynStop := ComputeDynamicStopPct(hourlyMovePct)
	trailFloor, trailActive := ComputeTrailingFloorPct(peakPct, hourlyMovePct)

	// Hard stop requires true price drawdown below dynStop (not just entry fee drag!),
	// OR severe catastrophic drawdown <= 1.35 * dynStop even on a single spike.
	breachedStop := (pricePnL <= dynStop && (twoBarBelowVWAP || pricePnL <= dynStop*1.35))
	breachedTrail := trailActive && pos.UnrealizedPct <= trailFloor

	return PositionRiskMetrics{
		HoldMinutes:       holdMin,
		PricePnLPct:       pricePnL,
		PeakUnrealizedPct: finiteOrZero(math.Round(peakPct*100) / 100),
		DynamicStopPct:    dynStop,
		TrailingActive:    trailActive,
		TrailingFloorPct:  trailFloor,
		BreachedHardStop:  breachedStop,
		BreachedTrailing:  breachedTrail,
		TwoBarBelowVWAP:   twoBarBelowVWAP,
	}
}
