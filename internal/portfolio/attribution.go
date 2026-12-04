package portfolio

import (
	"encoding/csv"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dyike/CortexGo/internal/market"
	"github.com/dyike/CortexGo/internal/storage"
)

// StrategyAttribution summarizes realized performance for one strategy tag.
type StrategyAttribution struct {
	Strategy    string
	ClosedCount int
	WinRatePct  float64
	TotalPnL    float64
	AvgPnL      float64
	PayoffRatio float64
}

// AttributionReport aggregates closed-trade statistics across the account.
type AttributionReport struct {
	ClosedTrades int
	WinCount     int
	LossCount    int
	WinRatePct   float64
	TotalPnL     float64
	AvgWin       float64
	AvgLoss      float64
	PayoffRatio  float64 // AvgWin / AvgLoss
	ProfitFactor float64 // SumWin / SumLoss
	Expectancy   float64 // Expected PnL per trade
	AvgHoldDays  float64
	HalfKellyPct float64
	ByStrategy   []StrategyAttribution
	Diagnostics  []string
}

// ComputeAttribution analyzes all sell trades in the ledger for performance attribution.
func ComputeAttribution(trades []storage.PaperTrade) AttributionReport {
	var rep AttributionReport
	var sumWin, sumLoss float64
	var holdDaysSum int

	type stratBucket struct {
		count          int
		wins           int
		totalPnL       float64
		sumWin, sumLos float64
	}
	byStrat := make(map[string]*stratBucket)

	for _, t := range trades {
		if strings.ToLower(t.Side) != "sell" {
			continue
		}
		rep.ClosedTrades++
		rep.TotalPnL += t.RealizedPnL
		holdDaysSum += t.HoldDays

		st := strings.TrimSpace(t.Strategy)
		if st == "" {
			st = "manual"
		}
		b, ok := byStrat[st]
		if !ok {
			b = &stratBucket{}
			byStrat[st] = b
		}
		b.count++
		b.totalPnL += t.RealizedPnL

		if t.RealizedPnL > 0 {
			rep.WinCount++
			sumWin += t.RealizedPnL
			b.wins++
			b.sumWin += t.RealizedPnL
		} else {
			rep.LossCount++
			sumLoss += math.Abs(t.RealizedPnL)
			b.sumLos += math.Abs(t.RealizedPnL)
		}
	}

	if rep.ClosedTrades == 0 {
		rep.Diagnostics = append(rep.Diagnostics, "暂无已平仓记录，完成买入并卖出后将自动生成胜率与盈亏比归因。")
		return rep
	}

	rep.WinRatePct = float64(rep.WinCount) / float64(rep.ClosedTrades) * 100
	rep.Expectancy = rep.TotalPnL / float64(rep.ClosedTrades)
	rep.AvgHoldDays = float64(holdDaysSum) / float64(rep.ClosedTrades)
	if rep.WinCount > 0 {
		rep.AvgWin = sumWin / float64(rep.WinCount)
	}
	if rep.LossCount > 0 {
		rep.AvgLoss = sumLoss / float64(rep.LossCount)
	}
	if rep.AvgLoss > 0 {
		rep.PayoffRatio = rep.AvgWin / rep.AvgLoss
	} else if rep.AvgWin > 0 {
		rep.PayoffRatio = 9.99
	}
	if sumLoss > 0 {
		rep.ProfitFactor = sumWin / sumLoss
	} else if sumWin > 0 {
		rep.ProfitFactor = 9.99
	}
	rep.HalfKellyPct = CalcHalfKelly(rep.WinRatePct, rep.PayoffRatio)

	for name, b := range byStrat {
		sa := StrategyAttribution{
			Strategy:    name,
			ClosedCount: b.count,
			WinRatePct:  float64(b.wins) / float64(b.count) * 100,
			TotalPnL:    b.totalPnL,
			AvgPnL:      b.totalPnL / float64(b.count),
		}
		avgW := 0.0
		if b.wins > 0 {
			avgW = b.sumWin / float64(b.wins)
		}
		losses := b.count - b.wins
		avgL := 0.0
		if losses > 0 {
			avgL = b.sumLos / float64(losses)
		}
		if avgL > 0 {
			sa.PayoffRatio = avgW / avgL
		} else if avgW > 0 {
			sa.PayoffRatio = 9.99
		}
		rep.ByStrategy = append(rep.ByStrategy, sa)
	}
	sort.Slice(rep.ByStrategy, func(i, j int) bool {
		return rep.ByStrategy[i].TotalPnL > rep.ByStrategy[j].TotalPnL
	})

	// Actionable behavioral diagnostics
	if rep.PayoffRatio < 1.2 && rep.LossCount >= 3 {
		rep.Diagnostics = append(rep.Diagnostics, fmt.Sprintf("盈亏比 %.2f 偏低（均盈 %.0f vs 均亏 %.0f），存在「小赚就跑、大亏死扛」倾向，请严格执行止损。", rep.PayoffRatio, rep.AvgWin, rep.AvgLoss))
	}
	if rep.WinRatePct < 40 && rep.ClosedTrades >= 5 {
		rep.Diagnostics = append(rep.Diagnostics, fmt.Sprintf("胜率 %.1f%% 偏低，建议叠加「大盘择时」与「基本面排雷」过滤低质量信号。", rep.WinRatePct))
	}
	if rep.Expectancy > 0 && rep.ProfitFactor >= 1.5 {
		rep.Diagnostics = append(rep.Diagnostics, fmt.Sprintf("系统当前为正期望（盈亏比 %.2f，获利因子 %.2f），建议半凯利单票上限 %.1f%%。", rep.PayoffRatio, rep.ProfitFactor, rep.HalfKellyPct))
	}
	return rep
}

// ImportBrokerCSV parses a standard broker statement CSV (Chinese or English headers) and records trades.
// Supported columns (flexible order): 日期/date, 代码/symbol, 名称/name, 方向/side (买/卖/buy/sell), 价格/price, 数量/shares, 策略/strategy, 备注/reason.
func (e *Engine) ImportBrokerCSV(r io.Reader) (int, error) {
	cr := csv.NewReader(r)
	cr.FieldsPerRecord = -1
	cr.TrimLeadingSpace = true

	header, err := cr.Read()
	if err != nil {
		return 0, fmt.Errorf("读取 CSV 表头失败: %w", err)
	}
	colIdx := map[string]int{
		"date": -1, "symbol": -1, "name": -1, "side": -1,
		"price": -1, "shares": -1, "strategy": -1, "reason": -1,
	}
	for i, h := range header {
		key := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(h, "\ufeff")))
		switch {
		case strings.Contains(key, "日期") || strings.Contains(key, "时间") || key == "date" || key == "time":
			colIdx["date"] = i
		case strings.Contains(key, "代码") || key == "symbol" || key == "code":
			colIdx["symbol"] = i
		case strings.Contains(key, "名称") || key == "name":
			colIdx["name"] = i
		case strings.Contains(key, "方向") || strings.Contains(key, "买卖") || key == "side" || key == "action":
			colIdx["side"] = i
		case strings.Contains(key, "价格") || strings.Contains(key, "均价") || key == "price":
			colIdx["price"] = i
		case strings.Contains(key, "数量") || strings.Contains(key, "股数") || key == "shares" || key == "qty" || key == "volume":
			colIdx["shares"] = i
		case strings.Contains(key, "策略") || key == "strategy":
			colIdx["strategy"] = i
		case strings.Contains(key, "备注") || strings.Contains(key, "原因") || key == "reason" || key == "note":
			colIdx["reason"] = i
		}
	}
	if colIdx["symbol"] < 0 || colIdx["side"] < 0 || colIdx["price"] < 0 || colIdx["shares"] < 0 {
		return 0, fmt.Errorf("CSV 缺少必需列（需包含：代码、方向、价格、数量）")
	}

	// Disable T+1 check during historical statement import
	origT1 := e.fees.EnforceTPlus1
	e.fees.EnforceTPlus1 = false
	defer func() { e.fees.EnforceTPlus1 = origT1 }()

	imported := 0
	for {
		row, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil || len(row) == 0 {
			continue
		}
		get := func(k string) string {
			idx := colIdx[k]
			if idx < 0 || idx >= len(row) {
				return ""
			}
			return strings.TrimSpace(row[idx])
		}
		sym := get("symbol")
		if sym == "" {
			continue
		}
		canon, mkt := market.NormalizeSymbol(sym)
		if canon == "" {
			continue
		}
		rawSide := strings.ToLower(get("side"))
		side := ""
		switch {
		case strings.Contains(rawSide, "买") || rawSide == "buy" || rawSide == "b":
			side = "buy"
		case strings.Contains(rawSide, "卖") || rawSide == "sell" || rawSide == "s":
			side = "sell"
		default:
			continue
		}
		price, err1 := strconv.ParseFloat(strings.ReplaceAll(get("price"), ",", ""), 64)
		shares, err2 := strconv.ParseFloat(strings.ReplaceAll(get("shares"), ",", ""), 64)
		if err1 != nil || err2 != nil || price <= 0 || shares <= 0 {
			continue
		}
		at := time.Now()
		if ds := get("date"); ds != "" {
			for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02", "2006/01/02", "20060102"} {
				if parsed, err := time.ParseInLocation(layout, ds, time.Local); err == nil {
					at = parsed
					break
				}
			}
		}
		strat := get("strategy")
		if strat == "" {
			strat = "imported"
		}
		if _, err := e.ExecuteOrder(OrderRequest{
			Symbol:   canon,
			Name:     get("name"),
			Market:   mkt,
			Side:     side,
			Price:    price,
			Shares:   shares,
			Strategy: strat,
			Reason:   get("reason"),
			At:       at,
		}); err == nil {
			imported++
		}
	}
	return imported, nil
}
