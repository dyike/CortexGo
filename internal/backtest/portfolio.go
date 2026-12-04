package backtest

import (
	"context"
	"fmt"
	"math"
	"sort"

	"github.com/dyike/CortexGo/internal/indicator"
	"github.com/dyike/CortexGo/internal/market"
)

// PortfolioParams configures a realistic multi-symbol portfolio backtest.
type PortfolioParams struct {
	Symbols            []string
	Strategy           StrategyKind
	BarsCount          int     // e.g. 360 (~1.5 years)
	MaxPositions       int     // concurrent position slots, default 4
	StopLossPct        float64 // fixed stop-loss %, default 8
	TrailingStopPct    float64 // drawdown from peak %, 0 disables
	TakeProfitPct      float64 // fixed take-profit %, 0 disables
	CommissionPct      float64 // per-side %, default 0.03%
	StampDutyPct       float64 // sell-only %, default 0.05%
	SlippagePct        float64 // per-side %, default 0.10%
	NextOpenFill       bool    // execute day-T signal at day-(T+1) open
	EnforceTPlus1      bool    // A-share T+1 rule
	EnforceLimitUpDown bool    // block buy on limit-up open / sell on limit-down
	MarketTimingMA     int     // e.g. 20 or 60: block new buys when CSI 300 < MA(N)
}

// PortfolioTrade records one completed round-trip trade in a portfolio backtest.
type PortfolioTrade struct {
	Symbol     string
	EntryDate  string
	ExitDate   string
	EntryPrice float64
	ExitPrice  float64
	ReturnPct  float64
	HoldDays   int
	ExitReason string
}

// PortfolioResult summarizes portfolio backtest metrics plus In-Sample / Out-of-Sample split.
type PortfolioResult struct {
	StrategyName       string
	SymbolCount        int
	StartDate          string
	EndDate            string
	TotalReturnPct     float64
	AnnualReturnPct    float64
	BenchReturnPct     float64
	ExcessReturnPct    float64
	MaxDrawdownPct     float64
	SharpeRatio        float64
	CalmarRatio        float64
	WinRatePct         float64
	ProfitFactor       float64
	TradeCount         int
	SkippedLimitOrders int
	InSampleReturnPct  float64
	OutSampleReturnPct float64
	InSampleSharpe     float64
	OutSampleSharpe    float64
	Trades             []PortfolioTrade
	Curve              []EquityPoint
}

// RunPortfolio fetches historical bars for multiple symbols & CSI 300 and runs a realistic portfolio simulation.
func RunPortfolio(ctx context.Context, src KLineSource, params PortfolioParams) (PortfolioResult, error) {
	if len(params.Symbols) == 0 {
		return PortfolioResult{}, fmt.Errorf("请至少提供 1 只回测标的")
	}
	count := params.BarsCount
	if count < 80 {
		count = 360
	}
	series := make(map[string][]market.KLineBar, len(params.Symbols))
	for _, raw := range params.Symbols {
		canon, _ := market.NormalizeSymbol(raw)
		if canon == "" {
			continue
		}
		bars, err := src.KLine(ctx, canon, market.PeriodDay, market.AdjustQFQ, count)
		if err != nil || len(bars) < 40 {
			continue
		}
		series[canon] = bars
	}
	if len(series) == 0 {
		return PortfolioResult{}, fmt.Errorf("未能获取到足够的历史 K 线数据")
	}
	benchBars, _ := src.KLine(ctx, "sh000300", market.PeriodDay, market.AdjustQFQ, count)
	return EvaluatePortfolio(series, benchBars, params), nil
}

// EvaluatePortfolio runs a deterministic, zero-look-ahead multi-symbol portfolio simulation.
func EvaluatePortfolio(series map[string][]market.KLineBar, benchBars []market.KLineBar, params PortfolioParams) PortfolioResult {
	if params.MaxPositions <= 0 {
		params.MaxPositions = 4
	}
	if params.CommissionPct <= 0 {
		params.CommissionPct = 0.03
	}
	if params.StampDutyPct < 0 {
		params.StampDutyPct = 0
	}
	if params.SlippagePct < 0 {
		params.SlippagePct = 0
	}

	// Precompute indicators & date->bar index map for each symbol
	type symData struct {
		symbol  string
		bars    []market.KLineBar
		ind     indicator.Series
		sigDir  map[int]string
		dateIdx map[string]int
	}
	symbols := make([]string, 0, len(series))
	for s := range series {
		symbols = append(symbols, s)
	}
	sort.Strings(symbols)

	dateSet := make(map[string]struct{})
	dataMap := make(map[string]*symData, len(symbols))
	for _, sym := range symbols {
		bars := series[sym]
		ind := indicator.Compute(bars)
		sigDir := make(map[int]string, len(ind.Signals))
		for _, sg := range ind.Signals {
			sigDir[sg.Index] = sg.Direction
		}
		dIdx := make(map[string]int, len(bars))
		for i, b := range bars {
			dIdx[b.Time] = i
			if i >= 25 {
				dateSet[b.Time] = struct{}{}
			}
		}
		dataMap[sym] = &symData{symbol: sym, bars: bars, ind: ind, sigDir: sigDir, dateIdx: dIdx}
	}

	dates := make([]string, 0, len(dateSet))
	for d := range dateSet {
		dates = append(dates, d)
	}
	sort.Strings(dates)

	// Benchmark & optional Market Timing MA
	benchByDate := make(map[string]float64, len(benchBars))
	benchAllowed := make(map[string]bool, len(benchBars))
	var benchCloses []float64
	for _, b := range benchBars {
		benchCloses = append(benchCloses, b.Close)
	}
	var timingMA []float64
	if params.MarketTimingMA > 1 && len(benchCloses) >= params.MarketTimingMA {
		timingMA = indicator.SMA(benchCloses, params.MarketTimingMA)
	}
	for i, b := range benchBars {
		benchByDate[b.Time] = b.Close
		if timingMA != nil && !math.IsNaN(timingMA[i]) {
			benchAllowed[b.Time] = b.Close >= timingMA[i]
		} else {
			benchAllowed[b.Time] = true
		}
	}

	type position struct {
		symbol      string
		entryDate   string
		entryDateI  int
		entryPrice  float64
		peakPrice   float64
		shares      float64
		pendingSell string // exit reason queued for next open
	}

	cash := 1.0 // normalized initial equity = 1.0
	positions := make(map[string]*position)
	pendingBuys := make(map[string]bool)

	buyCostFactor := 1.0 + (params.CommissionPct+params.SlippagePct)/100.0
	sellNetFactor := 1.0 - (params.CommissionPct+params.StampDutyPct+params.SlippagePct)/100.0

	var (
		peakNAV      = 1.0
		maxDD        = 0.0
		benchStart   = 0.0
		lastBench    = 1.0
		prevNAV      = 1.0
		skippedLimit = 0
		trades       []PortfolioTrade
		curve        = make([]EquityPoint, 0, len(dates))
		dailyRets    = make([]float64, 0, len(dates))
	)

	for di, dt := range dates {
		// 1) Execute pending Next-Open fills at today's Open
		if params.NextOpenFill {
			// Sells first to free up cash/slots
			for sym, pos := range positions {
				if pos.pendingSell == "" {
					continue
				}
				sd := dataMap[sym]
				bi, ok := sd.dateIdx[dt]
				if !ok {
					continue
				}
				bar := sd.bars[bi]
				if params.EnforceTPlus1 && pos.entryDate == dt {
					continue
				}
				if params.EnforceLimitUpDown && bi > 0 && isLimitDown(bar.Open, sd.bars[bi-1].Close) {
					skippedLimit++
					continue
				}
				fill := bar.Open
				if fill <= 0 {
					fill = bar.Close
				}
				proceeds := pos.shares * fill * sellNetFactor
				cash += proceeds
				retPct := (fill*sellNetFactor/(pos.entryPrice*buyCostFactor) - 1.0) * 100
				trades = append(trades, PortfolioTrade{
					Symbol:     sym,
					EntryDate:  pos.entryDate,
					ExitDate:   dt,
					EntryPrice: pos.entryPrice,
					ExitPrice:  fill,
					ReturnPct:  retPct,
					HoldDays:   di - pos.entryDateI,
					ExitReason: pos.pendingSell,
				})
				delete(positions, sym)
			}
			// Pending buys
			if len(pendingBuys) > 0 {
				cand := make([]string, 0, len(pendingBuys))
				for sym := range pendingBuys {
					cand = append(cand, sym)
				}
				sort.Strings(cand)
				for _, sym := range cand {
					delete(pendingBuys, sym)
					if len(positions) >= params.MaxPositions {
						break
					}
					if _, held := positions[sym]; held {
						continue
					}
					sd := dataMap[sym]
					bi, ok := sd.dateIdx[dt]
					if !ok {
						continue
					}
					bar := sd.bars[bi]
					if params.EnforceLimitUpDown && bi > 0 && isLimitUp(bar.Open, sd.bars[bi-1].Close) {
						skippedLimit++
						continue
					}
					fill := bar.Open
					if fill <= 0 {
						fill = bar.Close
					}
					slotsLeft := params.MaxPositions - len(positions)
					alloc := cash / float64(slotsLeft)
					if alloc <= 1e-6 || fill <= 0 {
						continue
					}
					shares := alloc / (fill * buyCostFactor)
					cash -= alloc
					positions[sym] = &position{
						symbol:     sym,
						entryDate:  dt,
						entryDateI: di,
						entryPrice: fill,
						peakPrice:  fill,
						shares:     shares,
					}
				}
			}
		}

		// 2) Evaluate today's close signals & stops
		allowNewBuys := true
		if params.MarketTimingMA > 1 {
			if ok, exists := benchAllowed[dt]; exists {
				allowNewBuys = ok
			}
		}

		isLastDay := di == len(dates)-1
		for _, sym := range symbols {
			sd := dataMap[sym]
			bi, ok := sd.dateIdx[dt]
			if !ok || bi < 25 {
				continue
			}
			bar := sd.bars[bi]
			if bar.Close <= 0 {
				continue
			}
			buySig, sellSig := signalAt(params.Strategy, bi, sd.bars, &sd.ind, sd.sigDir)

			if pos, held := positions[sym]; held {
				if bar.High > pos.peakPrice {
					pos.peakPrice = bar.High
				}
				curRet := (bar.Close - pos.entryPrice) / pos.entryPrice * 100
				ddFromPeak := 0.0
				if pos.peakPrice > 0 {
					ddFromPeak = (pos.peakPrice - bar.Close) / pos.peakPrice * 100
				}
				reason := ""
				if params.StopLossPct > 0 && curRet <= -params.StopLossPct {
					reason = fmt.Sprintf("固定止损 (%.1f%%)", curRet)
				} else if params.TrailingStopPct > 0 && ddFromPeak >= params.TrailingStopPct {
					reason = fmt.Sprintf("移动止盈回撤 (%.1f%%)", ddFromPeak)
				} else if params.TakeProfitPct > 0 && curRet >= params.TakeProfitPct {
					reason = fmt.Sprintf("止盈 (+%.1f%%)", curRet)
				} else if sellSig {
					reason = "策略卖点"
				} else if isLastDay {
					reason = "期末平仓"
				}

				if reason != "" {
					if params.NextOpenFill && !isLastDay {
						pos.pendingSell = reason
					} else if !(params.EnforceTPlus1 && pos.entryDate == dt && !isLastDay) {
						proceeds := pos.shares * bar.Close * sellNetFactor
						cash += proceeds
						retPct := (bar.Close*sellNetFactor/(pos.entryPrice*buyCostFactor) - 1.0) * 100
						trades = append(trades, PortfolioTrade{
							Symbol:     sym,
							EntryDate:  pos.entryDate,
							ExitDate:   dt,
							EntryPrice: pos.entryPrice,
							ExitPrice:  bar.Close,
							ReturnPct:  retPct,
							HoldDays:   di - pos.entryDateI,
							ExitReason: reason,
						})
						delete(positions, sym)
					}
				}
			} else if buySig && allowNewBuys && !isLastDay {
				if params.NextOpenFill {
					pendingBuys[sym] = true
				} else if len(positions) < params.MaxPositions {
					slotsLeft := params.MaxPositions - len(positions)
					alloc := cash / float64(slotsLeft)
					if alloc > 1e-6 {
						shares := alloc / (bar.Close * buyCostFactor)
						cash -= alloc
						positions[sym] = &position{
							symbol:     sym,
							entryDate:  dt,
							entryDateI: di,
							entryPrice: bar.Close,
							peakPrice:  bar.Close,
							shares:     shares,
						}
					}
				}
			}
		}

		// 3) Mark-to-market equity
		if bc, ok := benchByDate[dt]; ok && bc > 0 {
			if benchStart == 0 {
				benchStart = bc
			}
			lastBench = bc / benchStart
		}
		mtm := cash
		for sym, pos := range positions {
			sd := dataMap[sym]
			price := pos.entryPrice
			if bi, ok := sd.dateIdx[dt]; ok && sd.bars[bi].Close > 0 {
				price = sd.bars[bi].Close
			}
			mtm += pos.shares * price * sellNetFactor
		}
		if mtm > peakNAV {
			peakNAV = mtm
		}
		dd := 0.0
		if peakNAV > 0 {
			dd = (peakNAV - mtm) / peakNAV * 100
			if dd > maxDD {
				maxDD = dd
			}
		}
		if prevNAV > 0 {
			dailyRets = append(dailyRets, (mtm-prevNAV)/prevNAV)
		}
		prevNAV = mtm
		curve = append(curve, EquityPoint{
			Date:        dt,
			StrategyNAV: mtm,
			BenchNAV:    lastBench,
			DrawdownPct: dd,
		})
	}

	finalNAV := cash
	if len(curve) > 0 {
		finalNAV = curve[len(curve)-1].StrategyNAV
	}
	totalRet := (finalNAV - 1.0) * 100
	benchRet := (lastBench - 1.0) * 100
	tradingDays := float64(max(len(curve), 1))
	annualRet := (math.Pow(math.Max(finalNAV, 0.01), 252.0/tradingDays) - 1.0) * 100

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
	sharpe := computeSharpe(dailyRets)
	calmar := 0.0
	if maxDD > 0.1 {
		calmar = annualRet / maxDD
	}

	// 70% In-Sample / 30% Out-of-Sample Walk-Forward comparison
	var isRet, oosRet, isSharpe, oosSharpe float64
	if len(curve) >= 20 {
		split := int(float64(len(curve)) * 0.7)
		if split > 5 && split < len(curve)-5 {
			midNAV := curve[split].StrategyNAV
			isRet = (midNAV - 1.0) * 100
			if midNAV > 0 {
				oosRet = (finalNAV/midNAV - 1.0) * 100
			}
			isSharpe = computeSharpe(dailyRets[:split])
			oosSharpe = computeSharpe(dailyRets[split:])
		}
	}

	startDate, endDate := "", ""
	if len(curve) > 0 {
		startDate = curve[0].Date
		endDate = curve[len(curve)-1].Date
	}

	return PortfolioResult{
		StrategyName:       StrategyDisplayName(params.Strategy),
		SymbolCount:        len(series),
		StartDate:          startDate,
		EndDate:            endDate,
		TotalReturnPct:     totalRet,
		AnnualReturnPct:    annualRet,
		BenchReturnPct:     benchRet,
		ExcessReturnPct:    totalRet - benchRet,
		MaxDrawdownPct:     maxDD,
		SharpeRatio:        sharpe,
		CalmarRatio:        calmar,
		WinRatePct:         winRate,
		ProfitFactor:       pf,
		TradeCount:         len(trades),
		SkippedLimitOrders: skippedLimit,
		InSampleReturnPct:  isRet,
		OutSampleReturnPct: oosRet,
		InSampleSharpe:     isSharpe,
		OutSampleSharpe:    oosSharpe,
		Trades:             trades,
		Curve:              curve,
	}
}

func isLimitUp(price, prevClose float64) bool {
	if prevClose <= 0 {
		return false
	}
	return (price-prevClose)/prevClose >= 0.098
}

func isLimitDown(price, prevClose float64) bool {
	if prevClose <= 0 {
		return false
	}
	return (price-prevClose)/prevClose <= -0.098
}
