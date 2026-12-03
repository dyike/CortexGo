package backtest

import (
	"context"
	"strings"

	"github.com/dyike/CortexGo/internal/market"
	"github.com/dyike/CortexGo/internal/storage"
)

// Stats aggregates backtest performance across all evaluated AI recommendations.
type Stats struct {
	TotalCount    int
	TestedCount   int
	WinRate5D     float64
	AvgReturn5D   float64
	AvgExcess5D   float64
	AvgReturn10D  float64
	AvgReturn20D  float64
}

// RunRecommendations evaluates forward 5D/10D/20D returns vs CSI 300 benchmark for saved AI recommendations.
func RunRecommendations(ctx context.Context, db *storage.DB, marketSvc *market.Service) (Stats, error) {
	recs, err := db.ListRecommendations(200)
	if err != nil {
		return Stats{}, err
	}
	// Fetch CSI 300 benchmark once for the entire batch
	benchBars, _ := marketSvc.KLine(ctx, "sh000300", market.PeriodDay, market.AdjustQFQ, 300)

	for i := range recs {
		r := &recs[i]
		bars, err := marketSvc.KLine(ctx, r.Symbol, market.PeriodDay, market.AdjustQFQ, 300)
		if err != nil || len(bars) < 2 {
			continue
		}
		idx := findDateIndex(bars, r.RecommendDate)
		if idx < 0 || idx >= len(bars)-1 {
			continue
		}
		entry := r.EntryPrice
		if entry <= 0 {
			entry = bars[idx].Close
		}
		if entry <= 0 {
			continue
		}

		r5 := forwardReturn(bars, idx, 5, entry)
		r10 := forwardReturn(bars, idx, 10, entry)
		r20 := forwardReturn(bars, idx, 20, entry)

		var b5 float64
		if bIdx := findDateIndex(benchBars, r.RecommendDate); bIdx >= 0 && bIdx < len(benchBars)-1 {
			b5 = forwardReturn(benchBars, bIdx, 5, benchBars[bIdx].Close)
		}

		_ = db.UpdateRecommendationBacktest(r.ID, r5, r10, r20, b5)
		r.Return5D = r5
		r.Return10D = r10
		r.Return20D = r20
		r.BenchReturn5D = b5
		r.Backtested = true
	}

	return ComputeStats(recs), nil
}

// ComputeStats calculates aggregate win rate & excess return from recommendations.
func ComputeStats(recs []storage.Recommendation) Stats {
	s := Stats{TotalCount: len(recs)}
	var wins5 int
	var sum5, sumEx5, sum10, sum20 float64
	for _, r := range recs {
		if !r.Backtested {
			continue
		}
		s.TestedCount++
		if r.Return5D > 0 {
			wins5++
		}
		sum5 += r.Return5D
		sumEx5 += (r.Return5D - r.BenchReturn5D)
		sum10 += r.Return10D
		sum20 += r.Return20D
	}
	if s.TestedCount > 0 {
		n := float64(s.TestedCount)
		s.WinRate5D = float64(wins5) / n * 100
		s.AvgReturn5D = sum5 / n
		s.AvgExcess5D = sumEx5 / n
		s.AvgReturn10D = sum10 / n
		s.AvgReturn20D = sum20 / n
	}
	return s
}

func findDateIndex(bars []market.KLineBar, dateStr string) int {
	for i, b := range bars {
		d := b.Time
		if len(d) >= 10 {
			d = d[:10]
		}
		if strings.Compare(d, dateStr) >= 0 {
			return i
		}
	}
	return -1
}

func forwardReturn(bars []market.KLineBar, startIdx, offset int, entry float64) float64 {
	target := startIdx + offset
	if target >= len(bars) {
		target = len(bars) - 1
	}
	if target <= startIdx || entry <= 0 {
		return 0
	}
	return (bars[target].Close - entry) / entry * 100
}
