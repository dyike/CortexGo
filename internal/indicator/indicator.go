package indicator

import (
	"math"

	"github.com/dyike/CortexGo/internal/market"
)

// Series holds precomputed technical indicators aligned 1:1 with input KLineBars.
// Missing/warm-up values are represented as math.NaN().
type Series struct {
	MA5, MA10, MA20, MA60 []float64
	VolMA5, VolMA10       []float64

	BollUpper, BollMid, BollLower []float64

	DIF, DEA, MACDHist []float64
	K, D, J            []float64
	RSI6, RSI12, RSI24 []float64

	Signals     []SignalMark
	NineTurn    []int
	Divergences []DivergenceMark
	Mass        []float64
	MassAlert   bool
}

// SignalMark marks a technical buy/sell resonance point on a K-line bar.
type SignalMark struct {
	Index     int
	Direction string // "buy" | "sell"
	Label     string // "B" | "S"
	Reason    string
	Score     int
}

// Compute calculates all standard indicators for the given K-line bars.
func Compute(bars []market.KLineBar) Series {
	n := len(bars)
	if n == 0 {
		return Series{}
	}
	closes := make([]float64, n)
	vols := make([]float64, n)
	for i, b := range bars {
		closes[i] = b.Close
		vols[i] = b.Volume
	}

	s := Series{
		MA5:     SMA(closes, 5),
		MA10:    SMA(closes, 10),
		MA20:    SMA(closes, 20),
		MA60:    SMA(closes, 60),
		VolMA5:  SMA(vols, 5),
		VolMA10: SMA(vols, 10),
		RSI6:    RSI(closes, 6),
		RSI12:   RSI(closes, 12),
		RSI24:   RSI(closes, 24),
	}
	s.BollUpper, s.BollMid, s.BollLower = BOLL(closes, 20, 2.0)
	s.DIF, s.DEA, s.MACDHist = MACD(closes, 12, 26, 9)
	s.K, s.D, s.J = KDJ(bars, 9, 3, 3)
	s.Signals = detectSignals(bars, &s)
	s.NineTurn = NineTurn(bars)
	s.Divergences = DetectDivergences(bars, s.DIF, s.RSI6)
	s.Mass, s.MassAlert = MassIndex(bars)
	return s
}

// SMA computes Simple Moving Average.
func SMA(values []float64, period int) []float64 {
	n := len(values)
	out := make([]float64, n)
	if period <= 0 || n == 0 {
		return out
	}
	var sum float64
	for i := 0; i < n; i++ {
		sum += values[i]
		if i >= period {
			sum -= values[i-period]
		}
		if i < period-1 {
			out[i] = math.NaN()
		} else {
			out[i] = sum / float64(period)
		}
	}
	return out
}

// EMA computes Exponential Moving Average.
func EMA(values []float64, period int) []float64 {
	n := len(values)
	out := make([]float64, n)
	if n == 0 || period <= 0 {
		return out
	}
	k := 2.0 / float64(period+1)
	out[0] = values[0]
	for i := 1; i < n; i++ {
		out[i] = values[i]*k + out[i-1]*(1-k)
	}
	return out
}

// BOLL computes Bollinger Bands (Upper, Mid, Lower).
func BOLL(closes []float64, period int, mult float64) (upper, mid, lower []float64) {
	n := len(closes)
	upper = make([]float64, n)
	mid = SMA(closes, period)
	lower = make([]float64, n)
	for i := 0; i < n; i++ {
		if i < period-1 || math.IsNaN(mid[i]) {
			upper[i] = math.NaN()
			lower[i] = math.NaN()
			continue
		}
		var variance float64
		for j := i - period + 1; j <= i; j++ {
			d := closes[j] - mid[i]
			variance += d * d
		}
		std := math.Sqrt(variance / float64(period))
		upper[i] = mid[i] + mult*std
		lower[i] = mid[i] - mult*std
	}
	return upper, mid, lower
}

// MACD computes DIF, DEA, and MACD histogram (2 * (DIF - DEA)).
func MACD(closes []float64, fast, slow, signal int) (dif, dea, hist []float64) {
	n := len(closes)
	if n == 0 {
		return nil, nil, nil
	}
	emaFast := EMA(closes, fast)
	emaSlow := EMA(closes, slow)
	dif = make([]float64, n)
	for i := 0; i < n; i++ {
		dif[i] = emaFast[i] - emaSlow[i]
	}
	dea = EMA(dif, signal)
	hist = make([]float64, n)
	for i := 0; i < n; i++ {
		hist[i] = 2 * (dif[i] - dea[i])
	}
	return dif, dea, hist
}

// KDJ computes stochastic K, D, J lines.
func KDJ(bars []market.KLineBar, nPeriod, m1, m2 int) (k, d, j []float64) {
	n := len(bars)
	k = make([]float64, n)
	d = make([]float64, n)
	j = make([]float64, n)
	if n == 0 {
		return k, d, j
	}
	prevK, prevD := 50.0, 50.0
	for i := 0; i < n; i++ {
		start := i - nPeriod + 1
		if start < 0 {
			start = 0
		}
		low := bars[start].Low
		high := bars[start].High
		for p := start + 1; p <= i; p++ {
			if bars[p].Low < low {
				low = bars[p].Low
			}
			if bars[p].High > high {
				high = bars[p].High
			}
		}
		rsv := 50.0
		if high > low {
			rsv = (bars[i].Close - low) / (high - low) * 100
		}
		k[i] = (float64(m1-1)*prevK + rsv) / float64(m1)
		d[i] = (float64(m2-1)*prevD + k[i]) / float64(m2)
		j[i] = 3*k[i] - 2*d[i]
		prevK, prevD = k[i], d[i]
	}
	return k, d, j
}

// RSI computes Relative Strength Index (Wilder smoothing).
func RSI(closes []float64, period int) []float64 {
	n := len(closes)
	out := make([]float64, n)
	for i := range out {
		out[i] = math.NaN()
	}
	if n <= period || period <= 0 {
		return out
	}
	var gainSum, lossSum float64
	for i := 1; i <= period; i++ {
		diff := closes[i] - closes[i-1]
		if diff > 0 {
			gainSum += diff
		} else {
			lossSum -= diff
		}
	}
	avgGain := gainSum / float64(period)
	avgLoss := lossSum / float64(period)
	if avgLoss == 0 {
		out[period] = 100
	} else {
		rs := avgGain / avgLoss
		out[period] = 100 - 100/(1+rs)
	}
	for i := period + 1; i < n; i++ {
		diff := closes[i] - closes[i-1]
		var g, l float64
		if diff > 0 {
			g = diff
		} else {
			l = -diff
		}
		avgGain = (avgGain*float64(period-1) + g) / float64(period)
		avgLoss = (avgLoss*float64(period-1) + l) / float64(period)
		if avgLoss == 0 {
			out[i] = 100
		} else {
			rs := avgGain / avgLoss
			out[i] = 100 - 100/(1+rs)
		}
	}
	return out
}

// detectSignals identifies multi-indicator resonance buy/sell points (MACD + KDJ + MA + BOLL + RSI).
func detectSignals(bars []market.KLineBar, s *Series) []SignalMark {
	n := len(bars)
	if n < 25 {
		return nil
	}
	var marks []SignalMark
	lastMarkIdx := -5

	for i := 20; i < n; i++ {
		if i-lastMarkIdx < 4 {
			continue
		}
		buyScore, sellScore := 0, 0
		var buyReason, sellReason string

		// 1. MACD golden/death cross
		if s.DIF[i-1] <= s.DEA[i-1] && s.DIF[i] > s.DEA[i] {
			buyScore += 2
			buyReason = "MACD金叉"
		} else if s.DIF[i-1] >= s.DEA[i-1] && s.DIF[i] < s.DEA[i] {
			sellScore += 2
			sellReason = "MACD死叉"
		}

		// 2. KDJ oversold golden cross / overbought death cross
		if s.K[i-1] <= s.D[i-1] && s.K[i] > s.D[i] && s.K[i] < 35 {
			buyScore += 2
			if buyReason == "" {
				buyReason = "KDJ低位金叉"
			}
		} else if s.K[i-1] >= s.D[i-1] && s.K[i] < s.D[i] && s.K[i] > 70 {
			sellScore += 2
			if sellReason == "" {
				sellReason = "KDJ高位死叉"
			}
		}

		// 3. MA5 / MA10 cross
		if !math.IsNaN(s.MA5[i-1]) && !math.IsNaN(s.MA10[i-1]) {
			if s.MA5[i-1] <= s.MA10[i-1] && s.MA5[i] > s.MA10[i] {
				buyScore++
			} else if s.MA5[i-1] >= s.MA10[i-1] && s.MA5[i] < s.MA10[i] {
				sellScore++
			}
		}

		// 4. RSI extreme
		if !math.IsNaN(s.RSI6[i]) {
			if s.RSI6[i] < 25 {
				buyScore++
			} else if s.RSI6[i] > 80 {
				sellScore++
			}
		}

		// 5. BOLL band touch
		if !math.IsNaN(s.BollLower[i]) {
			if bars[i].Low <= s.BollLower[i] && bars[i].Close > s.BollLower[i] {
				buyScore++
			} else if bars[i].High >= s.BollUpper[i] && bars[i].Close < s.BollUpper[i] {
				sellScore++
			}
		}

		if buyScore >= 3 && buyScore > sellScore {
			if buyReason == "" {
				buyReason = "多指标共振买点"
			}
			marks = append(marks, SignalMark{Index: i, Direction: "buy", Label: "B", Reason: buyReason, Score: buyScore})
			lastMarkIdx = i
		} else if sellScore >= 3 && sellScore > buyScore {
			if sellReason == "" {
				sellReason = "多指标共振卖点"
			}
			marks = append(marks, SignalMark{Index: i, Direction: "sell", Label: "S", Reason: sellReason, Score: sellScore})
			lastMarkIdx = i
		}
	}
	return marks
}
