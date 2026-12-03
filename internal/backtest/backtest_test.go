package backtest

import (
	"fmt"
	"math"
	"testing"

	"github.com/dyike/CortexGo/internal/market"
)

func TestEvaluateStrategyDeterministic(t *testing.T) {
	bars := make([]market.KLineBar, 120)
	bench := make([]market.KLineBar, 120)
	p := 100.0
	bp := 3500.0
	for i := range bars {
		date := fmt.Sprintf("2026-%02d-%02d", (i/28)+1, (i%28)+1)
		delta := math.Sin(float64(i)/6.0)*3.0 + 0.15
		open := p
		closeP := p + delta
		bars[i] = market.KLineBar{
			Time:   date,
			Open:   open,
			High:   math.Max(open, closeP) + 1.2,
			Low:    math.Min(open, closeP) - 1.2,
			Close:  closeP,
			Volume: 50000 + float64(i*200),
		}
		p = closeP

		bp += 2.0
		bench[i] = market.KLineBar{Time: date, Open: bp - 1, High: bp + 5, Low: bp - 5, Close: bp}
	}

	res := EvaluateStrategy("sh600519", bars, bench, StrategyParams{
		Symbol:        "sh600519",
		Strategy:      StrategyMACross,
		StopLossPct:   8,
		TakeProfitPct: 20,
	})
	if len(res.Curve) == 0 {
		t.Fatalf("expected non-empty equity curve")
	}
	if res.MaxDrawdownPct < 0 {
		t.Fatalf("invalid negative max drawdown: %v", res.MaxDrawdownPct)
	}
	if res.TradeCount == 0 {
		t.Fatalf("expected at least 1 trade on oscillating series")
	}
}

func TestSelectReplayIndicesNoLookahead(t *testing.T) {
	idxs := selectReplayIndices(180, 4)
	if len(idxs) != 4 {
		t.Fatalf("expected 4 checkpoints, got %v", idxs)
	}
	for _, idx := range idxs {
		if idx > 180-11 {
			t.Fatalf("checkpoint %d leaves fewer than 10 forward bars", idx)
		}
	}
}
