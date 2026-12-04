package ai

import (
	"context"
	"fmt"
	"strings"

	"github.com/openmodu/modu/pkg/types"

	"github.com/dyike/CortexGo/internal/market"
	"github.com/dyike/CortexGo/internal/portfolio"
	"github.com/dyike/CortexGo/internal/storage"
)

// --- 12. get_market_breadth ---

type marketBreadthTool struct {
	marketSvc *market.Service
}

func (t *marketBreadthTool) Name() string  { return "get_market_breadth" }
func (t *marketBreadthTool) Label() string { return "大盘情绪温度计" }
func (t *marketBreadthTool) Description() string {
	return "获取 A 股全市场涨跌家数、涨停/跌停数、两市总成交额、情绪温度评分(0-100)及建议总仓位上限。"
}
func (t *marketBreadthTool) Parameters() any {
	return map[string]any{"type": "object", "properties": map[string]any{}}
}
func (t *marketBreadthTool) Execute(ctx context.Context, _ string, _ map[string]any, _ types.ToolUpdateCallback) (types.ToolResult, error) {
	b, err := t.marketSvc.MarketBreadth(ctx)
	if err != nil {
		return textResult("获取市场情绪温度计失败: " + err.Error()), nil
	}
	return textResult(fmt.Sprintf(
		"A股情绪温度计: %d/100 [%s]\n上涨 %d 家 / 下跌 %d 家 / 平盘 %d 家 | 涨停 %d / 跌停 %d | 两市成交额 %.0f 亿元\n建议仓位上限: %s",
		b.Temperature, b.Regime, b.UpCount, b.DownCount, b.FlatCount,
		b.LimitUpCount, b.LimitDownCount, b.TotalAmount, b.SuggestedCap,
	)), nil
}

// --- 13. get_fundamental_check ---

type fundamentalCheckTool struct {
	marketSvc *market.Service
}

func (t *fundamentalCheckTool) Name() string  { return "get_fundamental_check" }
func (t *fundamentalCheckTool) Label() string { return "基本面排雷体检" }
func (t *fundamentalCheckTool) Description() string {
	return "获取指定股票的财务基本面指标（PE/PB/ROE/营收与净利增速/毛利率/负债率/总市值）与排雷风控评分。"
}
func (t *fundamentalCheckTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"symbol": map[string]any{"type": "string", "description": "股票代码，例如 sh600519 或 300750"},
		},
		"required": []string{"symbol"},
	}
}
func (t *fundamentalCheckTool) Execute(ctx context.Context, _ string, args map[string]any, _ types.ToolUpdateCallback) (types.ToolResult, error) {
	sym, _ := args["symbol"].(string)
	fc, err := t.marketSvc.FundamentalCheck(ctx, sym)
	if err != nil {
		return textResult("基本面体检失败: " + err.Error()), nil
	}
	status := "通过"
	if !fc.Pass {
		status = "未通过(存在排雷警示)"
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("%s (%s) 基本面体检: %d/100 [%s]\n", fc.Name, market.DisplayCode(fc.Symbol), fc.Score, status))
	sb.WriteString(fmt.Sprintf("- 估值与规模: PE(TTM)=%.2f, PB=%.2f, 总市值=%.1f亿\n", fc.PETTM, fc.PB, fc.TotalMarketCap))
	sb.WriteString(fmt.Sprintf("- 成长与质量: ROE=%.2f%%, 营收同比=%+.1f%%, 净利同比=%+.1f%%, 毛利率=%.1f%%, 负债率=%.1f%%\n",
		fc.ROE, fc.RevYoY, fc.NetProfitYoY, fc.GrossMargin, fc.DebtRatio))
	if len(fc.Highlights) > 0 {
		sb.WriteString("- 亮点: " + strings.Join(fc.Highlights, "；") + "\n")
	}
	if len(fc.RiskFlags) > 0 {
		sb.WriteString("- 排雷警示: " + strings.Join(fc.RiskFlags, "；") + "\n")
	}
	return textResult(sb.String()), nil
}

// --- 14. get_portfolio_status ---

type portfolioStatusTool struct {
	marketSvc *market.Service
	db        *storage.DB
}

func (t *portfolioStatusTool) Name() string  { return "get_portfolio_status" }
func (t *portfolioStatusTool) Label() string { return "模拟盘持仓与交易归因" }
func (t *portfolioStatusTool) Description() string {
	return "查询用户模拟盘账户总资产、可用资金、当前持仓与风险警告，以及历史已平仓交易的真实胜率、盈亏比和行为归因诊断。"
}
func (t *portfolioStatusTool) Parameters() any {
	return map[string]any{"type": "object", "properties": map[string]any{}}
}
func (t *portfolioStatusTool) Execute(ctx context.Context, _ string, _ map[string]any, _ types.ToolUpdateCallback) (types.ToolResult, error) {
	eng := portfolio.NewEngine(t.db)
	acc, err := t.db.GetDefaultPaperAccount()
	if err != nil {
		return textResult("读取模拟账户失败: " + err.Error()), nil
	}
	positions, _ := t.db.ListPaperPositions(acc.ID)
	syms := make([]string, 0, len(positions))
	for _, p := range positions {
		syms = append(syms, p.Symbol)
	}
	var quotes map[string]market.Quote
	if len(syms) > 0 && t.marketSvc != nil {
		quotes, _ = t.marketSvc.Quotes(ctx, syms)
	}
	sum, err := eng.Summary(quotes)
	if err != nil {
		return textResult("汇总账户失败: " + err.Error()), nil
	}
	trades, _ := t.db.ListPaperTrades(acc.ID, 200)
	attr := portfolio.ComputeAttribution(trades)

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("模拟账户 [%s]: 总资产 %.2f | 可用现金 %.2f (%.1f%%) | 累计收益 %+.2f%% | 最大回撤 %.2f%%\n",
		sum.Account.Name, sum.TotalEquity, sum.Account.Cash, sum.CashPct, sum.TotalReturnPct, sum.MaxDrawdownPct))
	if len(sum.Positions) == 0 {
		sb.WriteString("- 当前空仓\n")
	} else {
		sb.WriteString("- 当前持仓:\n")
		for _, p := range sum.Positions {
			sb.WriteString(fmt.Sprintf("  * %s (%s): %.0f股, 成本 %.2f, 现价 %.2f, 浮盈 %+.2f%%, 仓位 %.1f%%, 较峰值回撤 %.1f%%\n",
				p.Name, market.DisplayCode(p.Symbol), p.Shares, p.AvgCost, p.LastPrice, p.UnrealizedPct, p.WeightPct, p.DrawdownFromPeak))
		}
	}
	if len(sum.RiskWarnings) > 0 {
		sb.WriteString("- 账户风控警告: " + strings.Join(sum.RiskWarnings, "；") + "\n")
	}
	sb.WriteString(fmt.Sprintf("- 历史归因(%d笔已平仓): 胜率 %.1f%%, 盈亏比 %.2f, 获利因子 %.2f, 半凯利建议上限 %.1f%%\n",
		attr.ClosedTrades, attr.WinRatePct, attr.PayoffRatio, attr.ProfitFactor, attr.HalfKellyPct))
	if len(attr.Diagnostics) > 0 {
		sb.WriteString("- 行为诊断: " + strings.Join(attr.Diagnostics, "；") + "\n")
	}
	return textResult(sb.String()), nil
}

// --- 15. calc_position_size ---

type positionSizeTool struct {
	db *storage.DB
}

func (t *positionSizeTool) Name() string  { return "calc_position_size" }
func (t *positionSizeTool) Label() string { return "风险定仓计算器" }
func (t *positionSizeTool) Description() string {
	return "根据账户总资金、单笔最大风险比例(%)、入场价、止损价和目标价，计算合理的买入股数（A股自动按100股整数倍）、仓位占比及盈亏比。"
}
func (t *positionSizeTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"total_equity":    map[string]any{"type": "number", "description": "账户总资金，不填则默认取模拟盘当前总资产"},
			"risk_pct":        map[string]any{"type": "number", "description": "单笔最大亏损占总资金比例(%)，默认 1.5"},
			"entry_price":     map[string]any{"type": "number", "description": "计划买入价"},
			"stop_loss_price": map[string]any{"type": "number", "description": "止损价"},
			"target_price":    map[string]any{"type": "number", "description": "目标止盈价（可选）"},
			"market":          map[string]any{"type": "string", "description": "市场：CN / ETF / HK / US，默认 CN"},
		},
		"required": []string{"entry_price", "stop_loss_price"},
	}
}
func (t *positionSizeTool) Execute(_ context.Context, _ string, args map[string]any, _ types.ToolUpdateCallback) (types.ToolResult, error) {
	equity, _ := args["total_equity"].(float64)
	if equity <= 0 && t.db != nil {
		if acc, err := t.db.GetDefaultPaperAccount(); err == nil {
			equity = acc.Cash
			if equity <= 0 {
				equity = acc.InitialCash
			}
		}
	}
	if equity <= 0 {
		equity = 100000
	}
	riskPct, _ := args["risk_pct"].(float64)
	entry, _ := args["entry_price"].(float64)
	stop, _ := args["stop_loss_price"].(float64)
	target, _ := args["target_price"].(float64)
	mkt, _ := args["market"].(string)

	res := portfolio.CalcPositionSize(portfolio.PositionSizingInput{
		TotalEquity:   equity,
		RiskPct:       riskPct,
		EntryPrice:    entry,
		StopLossPrice: stop,
		TargetPrice:   target,
		Market:        mkt,
	})
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("风险定仓结果 (总资金 %.0f):\n- 建议股数: %.0f 股 (仓位 %.2f%%, 金额 %.2f)\n- 止损价: %.2f (止损幅度 %.2f%%), 最大潜在亏损: %.2f (占总资金 %.2f%%)\n",
		equity, res.RecommendedShares, res.PositionPct, res.PositionAmount,
		res.StopLossPrice, res.StopLossPct, res.MaxLossAmount, res.ActualRiskPct))
	if res.RiskRewardRatio > 0 {
		sb.WriteString(fmt.Sprintf("- 盈亏比: %.2f : 1\n", res.RiskRewardRatio))
	}
	if len(res.Warnings) > 0 {
		sb.WriteString("- 风控提示: " + strings.Join(res.Warnings, "；") + "\n")
	}
	return textResult(sb.String()), nil
}
