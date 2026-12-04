package backtest

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/dyike/CortexGo/internal/market"
)

func synthTrendBars(n int, startPrice float64, amp float64, drift float64) []market.KLineBar {
	bars := make([]market.KLineBar, n)
	base := time.Date(2025, 1, 2, 0, 0, 0, 0, time.UTC)
	price := startPrice
	for i := 0; i < n; i++ {
		cyc := math.Sin(float64(i)/12.0) * amp
		open := price
		closeP := math.Max(1.0, price*(1.0+drift)+cyc*0.02)
		high := math.Max(open, closeP) * 1.015
		low := math.Min(open, closeP) * 0.985
		bars[i] = market.KLineBar{
			Time:   base.AddDate(0, 0, i).Format("2006-01-02"),
			Open:   open,
			High:   high,
			Low:    low,
			Close:  closeP,
			Volume: 100000 + float64(i%10)*10000,
		}
		price = closeP
	}
	return bars
}

func TestEvaluatePortfolioRealisticRules(t *testing.T) {
	series := map[string][]market.KLineBar{
		"sh600519": synthTrendBars(180, 100, 3.0, 0.002),
		"sz300750": synthTrendBars(180, 50, 2.5, 0.0015),
		"sh600036": synthTrendBars(180, 30, 1.5, 0.001),
	}
	bench := synthTrendBars(180, 3500, 1.0, 0.0005)

	res := EvaluatePortfolio(series, bench, PortfolioParams{
		Strategy:           StrategyMACross,
		MaxPositions:       2,
		StopLossPct:        8,
		TrailingStopPct:    10,
		CommissionPct:      0.03,
		StampDutyPct:       0.05,
		SlippagePct:        0.1,
		NextOpenFill:       true,
		EnforceTPlus1:      true,
		EnforceLimitUpDown: true,
		MarketTimingMA:     20,
	})
	if res.SymbolCount != 3 {
		t.Fatalf("expected 3 symbols, got %d", res.SymbolCount)
	}
	if len(res.Curve) == 0 {
		t.Fatalf("expected non-empty equity curve")
	}
	for _, tr := range res.Trades {
		if tr.HoldDays < 1 && tr.ExitReason != "期末平仓" {
			t.Fatalf("T+1 violated: %s", fmt.Sprintf("%+v", tr))
		}
	}
}
