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
	// Lightweight safety rails only (prevent runaway loops / duplicate clicks / hopeless micro-orders),
	// NOT rigid strategy bans — strategy timing, re-entry, and trade count are decided by the AI
	// based on expected edge vs. real transaction cost.
	sanityMaxDailyBuys        = 8    // Runaway-loop safety ceiling; never blocks a genuine active trend day
	sanityDuplicateCooldownMin = 10  // Prevent accidental duplicate/split orders on the same 10m bar
	sanityMaxRoundTripCostPct = 2.50 // Hard floor only against hopeless micro-orders (>2.5% pure fee drag)

	// Reference risk/exit analytics passed to the AI as decision context (advisory, not rigid vetoes).
	refMinHardStopPct      = -2.5 // Baseline ATR stop floor (prevents entry fee + noise false triggers)
	refMaxHardStopPct      = -6.0 // Cap reference stop on ultra-volatile names
	refTrailingActivatePct = 2.5  // Reference profit level to start thinking about breakeven/trailing lock
	refChaseChangePct      = 6.0  // Elevated chase-risk notice above +6% intraday
	refChaseVWAPDistPct    = 2.5  // Extended > +2.5% above VWAP
	refChaseRangePosPct    = 85.0 // Top 15% of intraday range
	refExhaustionRSI       = 78.0 // Overbought RSI6 warning threshold
	refExhaustionRangePos  = 88.0 // Top 12% range with high RSI6
)

// EffectiveMaxPositionPct returns the effective single-position concentration limit.
// For small US Longbridge pools (<= $1,000), fixed $0.99/order platform fees require
// concentrated 1-2 position sizing (up to 55%) so round-trip friction stays under ~0.8%
// instead of fragmenting into costly mini-orders.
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

// ComputeDynamicStopPct returns a negative reference stop-loss percentage scaled by the symbol's
// expected hourly volatility (ATR), bounded between -2.5% and -6.0%.
func ComputeDynamicStopPct(hourlyMovePct float64) float64 {
	if hourlyMovePct <= 0 || math.IsNaN(hourlyMovePct) || math.IsInf(hourlyMovePct, 0) {
		return refMinHardStopPct
	}
	stop := -math.Max(math.Abs(refMinHardStopPct), hourlyMovePct*2.0)
	if stop < refMaxHardStopPct {
		stop = refMaxHardStopPct
	}
	return finiteOrZero(math.Round(stop*100) / 100)
}

// ComputeTrailingFloorPct returns the reference trailing profit-protection floor (in % vs avg cost)
// once a position has reached peakUnrealizedPct >= +2.5%. Returns (0, false) if not yet activated.
func ComputeTrailingFloorPct(peakUnrealizedPct, hourlyMovePct float64) (float64, bool) {
	if peakUnrealizedPct < refTrailingActivatePct {
		return 0, false
	}
	if peakUnrealizedPct < 5.0 {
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

// AssessEntryRisk evaluates chase / exhaustion / counter-trend risk as transparent advisory context
// for the AI trader ("low" | "elevated" | "high" + explanation), rather than hard-blocking valid
// high-conviction breakouts during strong catalyst sessions.
func AssessEntryRisk(canon string, tp snapshotTickerPayload) (level string, note string) {
	code := market.DisplayCode(canon)
	var notes []string
	level = "low"

	if tp.ChangePct >= refChaseChangePct {
		aboveVWAP := tp.VWAP > 0 && tp.Last > 0 && ((tp.Last-tp.VWAP)/tp.VWAP*100) >= refChaseVWAPDistPct
		if tp.RangePosPct >= refChaseRangePosPct || aboveVWAP {
			level = "high"
			notes = append(notes, fmt.Sprintf("日内已涨 %+.2f%% 且位于区间 %.0f%% 高位，追高需有强催化与持续放量支撑", tp.ChangePct, tp.RangePosPct))
		} else {
			level = "elevated"
			notes = append(notes, fmt.Sprintf("日内涨幅较大(%+.2f%%)，注意控制成本与回撤空间", tp.ChangePct))
		}
	}
	if tp.RSI6 >= refExhaustionRSI && tp.RangePosPct >= refExhaustionRangePos && tp.ChangePct >= 2.0 {
		if level == "low" {
			level = "elevated"
		}
		notes = append(notes, fmt.Sprintf("短线 RSI6=%.1f 偏热且贴近日内高点(%.0f%%)", tp.RSI6, tp.RangePosPct))
	}
	if tp.DailyTrend == "downtrend" && tp.DistFromMA20DayPct <= -5.0 && !isInverseHedgeCode(code) {
		if level == "low" {
			level = "elevated"
		}
		notes = append(notes, fmt.Sprintf("日线偏弱(低于20日均线 %.1f%%)，逆势介入需更强量价反转依据", tp.DistFromMA20DayPct))
	}
	return level, strings.Join(notes, "；")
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

// PositionRiskMetrics summarizes reference ATR stop, peak tracking, trailing floor,
// and fee-adjusted price PnL for an open position.
type PositionRiskMetrics struct {
	HoldMinutes       int     `json:"hold_minutes"`
	PricePnLPct       float64 `json:"price_pnl_pct"`
	PeakUnrealizedPct float64 `json:"peak_unrealized_pct"`
	DynamicStopPct    float64 `json:"dynamic_stop_pct"`
	TrailingActive    bool    `json:"trailing_active,omitempty"`
	TrailingFloorPct  float64 `json:"trailing_floor_pct,omitempty"`
	BreachedHardStop  bool    `json:"breached_hard_stop,omitempty"`
	BreachedTrailing  bool    `json:"breached_trailing,omitempty"`
	TwoBarBelowVWAP   bool    `json:"two_bar_below_vwap,omitempty"`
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
