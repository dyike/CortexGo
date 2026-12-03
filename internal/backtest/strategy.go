package backtest

import (
	"context"
	"fmt"
	"math"

	"github.com/dyike/CortexGo/internal/indicator"
	"github.com/dyike/CortexGo/internal/market"
)

// KLineSource decouples backtesting from concrete market providers or UI packages.
type KLineSource interface {
	KLine(ctx context.Context, symbol string, period market.Period, adjust market.Adjust, count int) ([]market.KLineBar, error)
}

// StrategyKind enumerates built-in pure-Go quantitative strategies.
type StrategyKind string

const (
	StrategyResonance StrategyKind = "resonance"     // 多指标共振
	StrategyMACross   StrategyKind = "ma_cross"      // MA5/MA20 双均线
	StrategyMACD      StrategyKind = "macd"          // MACD 金叉死叉
	StrategyNineTurn  StrategyKind = "nine_turn"     // 神奇九转反转
	StrategyMass      StrategyKind = "mass_reversal" // MASS 反转预警
)

// StrategyParams configures a single-symbol historical strategy backtest.
type StrategyParams struct {
	Symbol       string
	Strategy     StrategyKind
	BarsCount    int     // e.g. 240 (~1 year) or 480 (~2 years)
	StopLossPct  float64 // e.g. 8 means -8% stop-loss (0 disables)
	TakeProfitPct float64 // e.g. 20 means +20% take-profit (0 disables)
	CommissionPct float64 // per-side commission+slippage %, default 0.1%
}

// TradeRecord captures one completed round-trip trade.
type TradeRecord struct {
	EntryDate  string
	ExitDate   string
	EntryPrice float64
	ExitPrice  float64
	ReturnPct  float64
	HoldDays   int
	ExitReason string
}

// EquityPoint represents one bar on the normalized equity curve (1.0 = start).
type EquityPoint struct {
	Date        string
	StrategyNAV float64
	BenchNAV    float64
	DrawdownPct float64
}

// StrategyResult holds full performance metrics, equity curve, and trade log.
type StrategyResult struct {
	Symbol          string
	StrategyName    string
	StartDate       string
	EndDate         string
	TotalReturnPct  float64
	AnnualReturnPct float64
	BenchReturnPct  float64
	ExcessReturnPct float64
	MaxDrawdownPct  float64
	SharpeRatio     float64
	WinRatePct      float64
	ProfitFactor    float64
	TradeCount      int
	Trades          []TradeRecord
	Curve           []EquityPoint
}

// StrategyDisplayName returns the human-readable Chinese name of a strategy.
func StrategyDisplayName(k StrategyKind) string {
	switch k {
	case StrategyMACross:
		return "MA5/MA20 双均线趋势"
	case StrategyMACD:
		return "MACD 金叉死叉"
	case StrategyNineTurn:
		return "神奇九转反转"
	case StrategyMass:
		return "MASS 梅斯反转"
	default:
		return "多指标共振买卖点"
	}
}

// RunStrategy fetches historical bars & CSI 300 benchmark and runs a zero-look-ahead backtest.
func RunStrategy(ctx context.Context, src KLineSource, params StrategyParams) (StrategyResult, error) {
	canon, _ := market.NormalizeSymbol(params.Symbol)
	if canon == "" {
		return StrategyResult{}, fmt.Errorf("请输入有效的股票代码")
	}
	count := params.BarsCount
	if count <= 60 {
		count = 240
	}
	bars, err := src.KLine(ctx, canon, market.PeriodDay, market.AdjustQFQ, count)
	if err != nil {
		return StrategyResult{}, fmt.Errorf("获取历史K线失败: %w", err)
	}
	if len(bars) < 40 {
		return StrategyResult{}, fmt.Errorf("历史K线不足（仅 %d 根，至少需要 40 根）", len(bars))
	}
	benchBars, _ := src.KLine(ctx, "sh000300", market.PeriodDay, market.AdjustQFQ, count)
	return EvaluateStrategy(canon, bars, benchBars, params), nil
}

// EvaluateStrategy runs deterministic pure-Go backtest simulation on pre-loaded OHLCV bars.
func EvaluateStrategy(symbol string, bars, benchBars []market.KLineBar, params StrategyParams) StrategyResult {
	if params.CommissionPct <= 0 {
		params.CommissionPct = 0.1 // 0.1% per side default
	}
	ind := indicator.Compute(bars)
	n := len(bars)

	// Index resonance signals by bar index for O(1) lookup
	sigDir := make(map[int]string, len(ind.Signals))
	for _, s := range ind.Signals {
		sigDir[s.Index] = s.Direction
	}
	// Index benchmark close by date
	benchByDate := make(map[string]float64, len(benchBars))
	for _, b := range benchBars {
		benchByDate[b.Time] = b.Close
	}

	const warmup = 25
	var (
		nav         = 1.0
		peakNAV     = 1.0
		maxDD       = 0.0
		inPos       = false
		entryPrice  = 0.0
		entryIdx    = 0
		benchStart  = 0.0
		lastBench   = 1.0
		trades      []TradeRecord
		curve       = make([]EquityPoint, 0, n-warmup)
		dailyRets   = make([]float64, 0, n-warmup)
		prevNAV     = 1.0
	)

	feeFactor := 1.0 - params.CommissionPct/100.0

	for i := warmup; i < n; i++ {
		bar := bars[i]
		if bar.Close <= 0 {
			continue
		}

		// Benchmark tracking
		if bc, ok := benchByDate[bar.Time]; ok && bc > 0 {
			if benchStart == 0 {
				benchStart = bc
			}
			lastBench = bc / benchStart
		}

		buySig, sellSig := signalAt(params.Strategy, i, bars, &ind, sigDir)

		if inPos {
			curRetPct := (bar.Close - entryPrice) / entryPrice * 100
			exitReason := ""
			if params.StopLossPct > 0 && curRetPct <= -params.StopLossPct {
				exitReason = fmt.Sprintf("止损 (%.1f%%)", curRetPct)
			} else if params.TakeProfitPct > 0 && curRetPct >= params.TakeProfitPct {
				exitReason = fmt.Sprintf("止盈 (+%.1f%%)", curRetPct)
			} else if sellSig {
				exitReason = "策略卖点"
			} else if i == n-1 {
				exitReason = "期末平仓"
			}

			if exitReason != "" {
				grossMult := bar.Close / entryPrice
				netMult := grossMult * feeFactor * feeFactor
				nav *= netMult
				trades = append(trades, TradeRecord{
					EntryDate:  bars[entryIdx].Time,
					ExitDate:   bar.Time,
					EntryPrice: entryPrice,
					ExitPrice:  bar.Close,
					ReturnPct:  (netMult - 1) * 100,
					HoldDays:   i - entryIdx,
					ExitReason: exitReason,
				})
				inPos = false
			}
		} else if buySig && i < n-1 {
			inPos = true
			entryPrice = bar.Close
			entryIdx = i
		}

		// Mark-to-market NAV for equity curve
		mtmNAV := nav
		if inPos && entryPrice > 0 {
			mtmNAV = nav * (bar.Close / entryPrice) * feeFactor
		}
		if mtmNAV > peakNAV {
			peakNAV = mtmNAV
		}
		dd := 0.0
		if peakNAV > 0 {
			dd = (peakNAV - mtmNAV) / peakNAV * 100
			if dd > maxDD {
				maxDD = dd
			}
		}
		if prevNAV > 0 {
			dailyRets = append(dailyRets, (mtmNAV-prevNAV)/prevNAV)
		}
		prevNAV = mtmNAV

		curve = append(curve, EquityPoint{
			Date:        bar.Time,
			StrategyNAV: mtmNAV,
			BenchNAV:    lastBench,
			DrawdownPct: dd,
		})
	}

	finalNAV := nav
	if len(curve) > 0 {
		finalNAV = curve[len(curve)-1].StrategyNAV
	}
	totalRet := (finalNAV - 1.0) * 100
	benchRet := (lastBench - 1.0) * 100

	// Annualized return (252 trading days/year)
	tradingDays := float64(max(len(curve), 1))
	annualRet := (math.Pow(math.Max(finalNAV, 0.01), 252.0/tradingDays) - 1.0) * 100

	// Win rate & profit factor
	var wins int
	var sumWin, sumLoss float64
	for _, tr := range trades {
		if tr.ReturnPct > 0 {
			wins++
			sumWin += tr.ReturnPct
		} else {
			sumLoss += math.Abs(tr.ReturnPct)
		}
	}
	winRate := 0.0
	if len(trades) > 0 {
		winRate = float64(wins) / float64(len(trades)) * 100
	}
	pf := 0.0
	if sumLoss > 0 {
		pf = sumWin / sumLoss
	} else if sumWin > 0 {
		pf = 9.99
	}

	// Annualized Sharpe ratio (rf = 2% -> daily ~0.00008)
	sharpe := computeSharpe(dailyRets)

	startDate, endDate := "", ""
	if len(curve) > 0 {
		startDate = curve[0].Date
		endDate = curve[len(curve)-1].Date
	}

	return StrategyResult{
		Symbol:          symbol,
		StrategyName:    StrategyDisplayName(params.Strategy),
		StartDate:       startDate,
		EndDate:         endDate,
		TotalReturnPct:  totalRet,
		AnnualReturnPct: annualRet,
		BenchReturnPct:  benchRet,
		ExcessReturnPct: totalRet - benchRet,
		MaxDrawdownPct:  maxDD,
		SharpeRatio:     sharpe,
		WinRatePct:      winRate,
		ProfitFactor:    pf,
		TradeCount:      len(trades),
		Trades:          trades,
		Curve:           curve,
	}
}

func signalAt(kind StrategyKind, i int, bars []market.KLineBar, ind *indicator.Series, sigDir map[int]string) (buy, sell bool) {
	switch kind {
	case StrategyMACross:
		if i > 0 && !math.IsNaN(ind.MA5[i-1]) && !math.IsNaN(ind.MA20[i-1]) {
			buy = ind.MA5[i-1] <= ind.MA20[i-1] && ind.MA5[i] > ind.MA20[i]
			sell = ind.MA5[i-1] >= ind.MA20[i-1] && ind.MA5[i] < ind.MA20[i]
		}
	case StrategyMACD:
		if i > 0 {
			buy = ind.DIF[i-1] <= ind.DEA[i-1] && ind.DIF[i] > ind.DEA[i]
			sell = ind.DIF[i-1] >= ind.DEA[i-1] && ind.DIF[i] < ind.DEA[i]
		}
	case StrategyNineTurn:
		if i < len(ind.NineTurn) {
			buy = ind.NineTurn[i] == -9
			sell = ind.NineTurn[i] == 9
		}
	case StrategyMass:
		if i > 0 && i < len(ind.Mass) && !math.IsNaN(ind.Mass[i]) && !math.IsNaN(ind.Mass[i-1]) {
			buy = ind.Mass[i-1] >= 26.5 && ind.Mass[i] < 26.5 && !math.IsNaN(ind.MA20[i]) && bars[i].Close >= ind.MA20[i]
			sell = !math.IsNaN(ind.MA10[i]) && bars[i].Close < ind.MA10[i]*0.97
		}
	default: // StrategyResonance
		d := sigDir[i]
		buy = d == "buy"
		sell = d == "sell"
	}
	return buy, sell
}

func computeSharpe(rets []float64) float64 {
	if len(rets) < 5 {
		return 0
	}
	var sum float64
	for _, r := range rets {
		sum += r
	}
	mean := sum / float64(len(rets))
	var variance float64
	for _, r := range rets {
		d := r - mean
		variance += d * d
	}
	std := math.Sqrt(variance / float64(len(rets)))
	if std < 1e-9 {
		return 0
	}
	rfDaily := 0.02 / 252.0
	return (mean - rfDaily) / std * math.Sqrt(252.0)
}
