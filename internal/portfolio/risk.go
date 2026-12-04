package portfolio

import (
	"fmt"
	"math"
	"strings"
)

// PositionSizingInput defines parameters for risk-based position sizing.
type PositionSizingInput struct {
	TotalEquity   float64 // Total account equity (e.g. 100000)
	RiskPct       float64 // Max loss per trade as % of equity (default 1.5%)
	EntryPrice    float64 // Planned entry price
	StopLossPrice float64 // Planned stop-loss price (if <=0 and ATR>0, uses Entry - 2*ATR)
	TargetPrice   float64 // Optional target price for risk/reward ratio
	ATR           float64 // Optional 14-day ATR for volatility-based stop
	MaxPosPct     float64 // Max single-position cap % of equity (default 20%)
	Market        string  // "CN", "ETF", "HK", "US" (CN/ETF rounded to 100-share lots)
}

// PositionSizingResult holds calculated shares, exposure, and risk checks.
type PositionSizingResult struct {
	RecommendedShares float64
	LotSize           int
	StopLossPrice     float64
	StopLossPct       float64
	PositionAmount    float64
	PositionPct       float64
	MaxLossAmount     float64
	ActualRiskPct     float64
	RiskRewardRatio   float64
	Warnings          []string
}

// CalcPositionSize computes lot-adjusted shares so worst-case stop-loss respects RiskPct and MaxPosPct.
func CalcPositionSize(in PositionSizingInput) PositionSizingResult {
	res := PositionSizingResult{LotSize: 1}
	if in.TotalEquity <= 0 || in.EntryPrice <= 0 {
		res.Warnings = append(res.Warnings, "总资金与入场价必须大于 0")
		return res
	}
	riskPct := in.RiskPct
	if riskPct <= 0 {
		riskPct = 1.5
	}
	maxPosPct := in.MaxPosPct
	if maxPosPct <= 0 {
		maxPosPct = 20.0
	}

	stop := in.StopLossPrice
	if stop <= 0 && in.ATR > 0 {
		stop = in.EntryPrice - 2.0*in.ATR
	}
	if stop <= 0 || stop >= in.EntryPrice {
		// Default fallback: 7% stop-loss if user omitted stop price
		stop = in.EntryPrice * 0.93
		res.Warnings = append(res.Warnings, fmt.Sprintf("未设置有效止损价，已按默认 -7%% (%.2f) 估算", stop))
	}

	riskPerShare := in.EntryPrice - stop
	stopPct := riskPerShare / in.EntryPrice * 100
	res.StopLossPrice = stop
	res.StopLossPct = stopPct

	if stopPct > 15 {
		res.Warnings = append(res.Warnings, fmt.Sprintf("止损幅度 %.1f%% 过宽，建议收紧止损或等待更佳买点", stopPct))
	}

	lot := 1
	mkt := strings.ToUpper(strings.TrimSpace(in.Market))
	if mkt == "" || mkt == "CN" || mkt == "ETF" {
		lot = 100
	}
	res.LotSize = lot

	maxRiskMoney := in.TotalEquity * (riskPct / 100.0)
	maxPosMoney := in.TotalEquity * (maxPosPct / 100.0)

	sharesByRisk := maxRiskMoney / riskPerShare
	sharesByCap := maxPosMoney / in.EntryPrice
	rawShares := math.Min(sharesByRisk, sharesByCap)
	if sharesByRisk > sharesByCap {
		res.Warnings = append(res.Warnings, fmt.Sprintf("已触发单票上限 %.0f%% 约束，仓位从风险上限缩减", maxPosPct))
	}

	lots := math.Floor(rawShares / float64(lot))
	if lots < 0 {
		lots = 0
	}
	shares := lots * float64(lot)
	if shares == 0 && rawShares > 0 {
		res.Warnings = append(res.Warnings, fmt.Sprintf("资金不足以在 %.1f%% 风险约束内买入 1 手 (%d 股)", riskPct, lot))
	}

	posAmt := shares * in.EntryPrice
	maxLoss := shares * riskPerShare
	res.RecommendedShares = shares
	res.PositionAmount = posAmt
	res.PositionPct = posAmt / in.TotalEquity * 100
	res.MaxLossAmount = maxLoss
	res.ActualRiskPct = maxLoss / in.TotalEquity * 100

	if in.TargetPrice > in.EntryPrice {
		rr := (in.TargetPrice - in.EntryPrice) / riskPerShare
		res.RiskRewardRatio = rr
		if rr < 2.0 {
			res.Warnings = append(res.Warnings, fmt.Sprintf("盈亏比 %.2f:1 偏低（建议 >= 2.0:1）", rr))
		}
	}
	return res
}

// CalcHalfKelly returns a conservative half-Kelly position fraction (%) capped at 25%.
func CalcHalfKelly(winRatePct, payoffRatio float64) float64 {
	if winRatePct <= 0 || winRatePct >= 100 || payoffRatio <= 0 {
		return 0
	}
	p := winRatePct / 100.0
	q := 1.0 - p
	k := p - q/payoffRatio
	if k <= 0 {
		return 0
	}
	half := k * 0.5 * 100.0
	if half > 25.0 {
		return 25.0
	}
	return half
}
