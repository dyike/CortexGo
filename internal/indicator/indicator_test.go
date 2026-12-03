package indicator

import (
	"math"
	"testing"

	"github.com/dyike/CortexGo/internal/market"
)

func TestComputeIndicators(t *testing.T) {
	bars := make([]market.KLineBar, 80)
	price := 100.0
	for i := range bars {
		delta := math.Sin(float64(i)/5.0) * 2.5
		open := price
		closeP := price + delta
		high := math.Max(open, closeP) + 1.0
		low := math.Min(open, closeP) - 1.0
		bars[i] = market.KLineBar{
			Time:   "2026-01-01",
			Open:   open,
			High:   high,
			Low:    low,
			Close:  closeP,
			Volume: 10000 + float64(i*100),
		}
		price = closeP
	}

	s := Compute(bars)
	if len(s.MA5) != 80 || len(s.DIF) != 80 || len(s.K) != 80 || len(s.RSI6) != 80 {
		t.Fatalf("unexpected indicator lengths")
	}
	if !math.IsNaN(s.MA5[0]) || math.IsNaN(s.MA5[4]) {
		t.Fatalf("MA5 warm-up check failed: [0]=%v [4]=%v", s.MA5[0], s.MA5[4])
	}
	if math.IsNaN(s.BollUpper[25]) || s.BollUpper[25] <= s.BollMid[25] || s.BollLower[25] >= s.BollMid[25] {
		t.Fatalf("BOLL band ordering invalid at 25: %v / %v / %v", s.BollUpper[25], s.BollMid[25], s.BollLower[25])
	}
	if math.IsNaN(s.RSI6[20]) || s.RSI6[20] < 0 || s.RSI6[20] > 100 {
		t.Fatalf("RSI6 out of bounds: %v", s.RSI6[20])
	}
}
