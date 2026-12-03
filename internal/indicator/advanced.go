package indicator

import (
	"math"

	"github.com/dyike/CortexGo/internal/market"
)

// DivergenceMark records an automatically detected MACD/RSI bullish or bearish divergence.
type DivergenceMark struct {
	Index     int
	Direction string // "bull" (底背离) | "bear" (顶背离)
	Indicator string // "MACD" | "RSI"
}

// VolumeBucket represents one price bin in Volume Profile (VPVR).
type VolumeBucket struct {
	PriceLow  float64
	PriceHigh float64
	BuyVol    float64
	SellVol   float64
	TotalVol  float64
	IsPOC     bool
}

// NineTurn computes TD Sequential 9-turn counts:
// +1..+9 for consecutive closes > close[i-4] (top/sell countdown),
// -1..-9 for consecutive closes < close[i-4] (bottom/buy countdown).
func NineTurn(bars []market.KLineBar) []int {
	n := len(bars)
	out := make([]int, n)
	upCount, downCount := 0, 0
	for i := 4; i < n; i++ {
		if bars[i].Close > bars[i-4].Close {
			upCount++
			downCount = 0
			if upCount <= 9 {
				out[i] = upCount
			}
			if upCount == 9 {
				upCount = 0
			}
		} else if bars[i].Close < bars[i-4].Close {
			downCount++
			upCount = 0
			if downCount <= 9 {
				out[i] = -downCount
			}
			if downCount == 9 {
				downCount = 0
			}
		} else {
			upCount, downCount = 0, 0
		}
	}
	return out
}

// DetectDivergences detects non-repainting MACD & RSI swing divergences.
func DetectDivergences(bars []market.KLineBar, dif, rsi6 []float64) []DivergenceMark {
	n := len(bars)
	if n < 30 || len(dif) < n || len(rsi6) < n {
		return nil
	}
	var marks []DivergenceMark
	lastBull, lastBear := -10, -10

	for i := 15; i < n-1; i++ {
		// Lookback window [i-14 : i-3] for prior local pivot
		prevLowIdx, prevHighIdx := i-14, i-14
		for j := i - 13; j <= i-3; j++ {
			if bars[j].Low < bars[prevLowIdx].Low {
				prevLowIdx = j
			}
			if bars[j].High > bars[prevHighIdx].High {
				prevHighIdx = j
			}
		}

		// Bullish divergence: price makes lower low, MACD DIF or RSI makes higher low
		if i-lastBull >= 8 && bars[i].Low < bars[prevLowIdx].Low && bars[i].Close > bars[i].Open {
			if dif[i] > dif[prevLowIdx] && dif[i] < 0 {
				marks = append(marks, DivergenceMark{Index: i, Direction: "bull", Indicator: "MACD"})
				lastBull = i
			} else if !math.IsNaN(rsi6[i]) && !math.IsNaN(rsi6[prevLowIdx]) && rsi6[i] > rsi6[prevLowIdx] && rsi6[i] < 40 {
				marks = append(marks, DivergenceMark{Index: i, Direction: "bull", Indicator: "RSI"})
				lastBull = i
			}
		}

		// Bearish divergence: price makes higher high, MACD DIF or RSI makes lower high
		if i-lastBear >= 8 && bars[i].High > bars[prevHighIdx].High && bars[i].Close < bars[i].Open {
			if dif[i] < dif[prevHighIdx] && dif[i] > 0 {
				marks = append(marks, DivergenceMark{Index: i, Direction: "bear", Indicator: "MACD"})
				lastBear = i
			} else if !math.IsNaN(rsi6[i]) && !math.IsNaN(rsi6[prevHighIdx]) && rsi6[i] < rsi6[prevHighIdx] && rsi6[i] > 65 {
				marks = append(marks, DivergenceMark{Index: i, Direction: "bear", Indicator: "RSI"})
				lastBear = i
			}
		}
	}
	return marks
}

// MassIndex computes Donald Dorsey's Mass Index (9-EMA / 9-EMA-of-EMA summed over 25 bars).
// A reversal bulge occurs when MI rises above 27 and then drops below 26.5.
func MassIndex(bars []market.KLineBar) (mi []float64, inBulgeAlert bool) {
	n := len(bars)
	mi = make([]float64, n)
	for i := range mi {
		mi[i] = math.NaN()
	}
	if n < 35 {
		return mi, false
	}
	hl := make([]float64, n)
	for i, b := range bars {
		r := b.High - b.Low
		if r < 1e-6 {
			r = 1e-6
		}
		hl[i] = r
	}
	ema1 := EMA(hl, 9)
	ema2 := EMA(ema1, 9)
	ratio := make([]float64, n)
	for i := 0; i < n; i++ {
		if ema2[i] > 0 {
			ratio[i] = ema1[i] / ema2[i]
		}
	}
	var sum float64
	for i := 0; i < n; i++ {
		sum += ratio[i]
		if i >= 25 {
			sum -= ratio[i-25]
		}
		if i >= 24 {
			mi[i] = sum
		}
	}
	// Check if recent 8 bars formed a Mass bulge (> 26.5)
	for i := max(24, n-8); i < n; i++ {
		if !math.IsNaN(mi[i]) && mi[i] >= 26.5 {
			inBulgeAlert = true
			break
		}
	}
	return mi, inBulgeAlert
}

// VolumeProfile computes horizontal Volume Profile (VPVR) across visible bars.
func VolumeProfile(bars []market.KLineBar, buckets int) []VolumeBucket {
	if len(bars) == 0 || buckets <= 0 {
		return nil
	}
	minP, maxP := math.Inf(1), math.Inf(-1)
	for _, b := range bars {
		if b.Low < minP {
			minP = b.Low
		}
		if b.High > maxP {
			maxP = b.High
		}
	}
	if !math.IsInf(minP, 0) && !math.IsInf(maxP, 0) && maxP > minP {
		step := (maxP - minP) / float64(buckets)
		out := make([]VolumeBucket, buckets)
		for i := range out {
			out[i].PriceLow = minP + float64(i)*step
			out[i].PriceHigh = out[i].PriceLow + step
		}
		for _, b := range bars {
			mid := (b.High + b.Low + b.Close) / 3
			idx := int((mid - minP) / step)
			if idx < 0 {
				idx = 0
			}
			if idx >= buckets {
				idx = buckets - 1
			}
			if b.Close >= b.Open {
				out[idx].BuyVol += b.Volume
			} else {
				out[idx].SellVol += b.Volume
			}
			out[idx].TotalVol += b.Volume
		}
		pocIdx := 0
		for i := 1; i < len(out); i++ {
			if out[i].TotalVol > out[pocIdx].TotalVol {
				pocIdx = i
			}
		}
		out[pocIdx].IsPOC = true
		return out
	}
	return nil
}
