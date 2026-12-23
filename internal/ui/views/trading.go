package views

import (
	"context"
	"fmt"
	"image/color"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/dyike/keel/ui/core"
	"github.com/dyike/keel/ui/el"
	"github.com/dyike/keel/ui/kit"
	"github.com/dyike/keel/ui/theme"

	"github.com/dyike/CortexGo/internal/config"
	"github.com/dyike/CortexGo/internal/market"
	"github.com/dyike/CortexGo/internal/portfolio"
	"github.com/dyike/CortexGo/internal/storage"
	"github.com/dyike/CortexGo/internal/ui"
)

// TradingPage provides Paper Trading Ledger, Risk Position Sizing Calculator,
// and Realized Trade Attribution + Broker CSV Import.
type TradingPage struct {
	cfgMgr      *config.Manager
	db          *storage.DB
	marketSvc   *market.Service
	engine      *portfolio.Engine
	onOpenKLine func(symbol, name string)
	toast       ToastFunc

	tabGroup  *kit.ToggleGroupView
	activeTab string // "paper" | "risk" | "attribution"

	// Paper trading order inputs
	ordSymIn    *kit.InputView
	ordSideSel  *kit.SelectView
	ordPriceIn  *kit.InputView
	ordSharesIn *kit.InputView
	ordStratIn  *kit.InputView
	ordReasonIn *kit.InputView

	summary    portfolio.AccountSummary
	trades     []storage.PaperTrade
	attr       portfolio.AttributionReport
	refreshing bool

	// Risk position sizing calculator inputs
	riskEquityIn *kit.InputView
	riskPctIn    *kit.InputView
	riskEntryIn  *kit.InputView
	riskStopIn   *kit.InputView
	riskTargetIn *kit.InputView
	riskSymIn    *kit.InputView
	riskMktSel   *kit.SelectView
	riskRes      *portfolio.PositionSizingResult

	// CSV broker statement import
	csvPathIn *kit.InputView
}

// NewTradingPage constructs the Paper Trading & Risk Control page.
func NewTradingPage(
	cfgMgr *config.Manager,
	db *storage.DB,
	marketSvc *market.Service,
	onOpenKLine func(symbol, name string),
	toast ToastFunc,
) *TradingPage {
	p := &TradingPage{
		cfgMgr:       cfgMgr,
		db:           db,
		marketSvc:    marketSvc,
		engine:       portfolio.NewEngine(db),
		onOpenKLine:  onOpenKLine,
		toast:        toast,
		activeTab:    "paper",
		ordSymIn:     kit.Input("").Placeholder("代码"),
		ordSideSel:   kit.Select("", "买入", "卖出"),
		ordPriceIn:   kit.Input("").Placeholder("价格(可空)"),
		ordSharesIn:  kit.Input("").Placeholder("股数"),
		ordStratIn:   kit.Input("").Placeholder("策略标签"),
		ordReasonIn:  kit.Input("").Placeholder("交易逻辑 / 止损理由…"),
		riskEquityIn: kit.Input("").Placeholder("总资金(默认10万)"),
		riskPctIn:    kit.Input("").Placeholder("单笔风险% (默认1.5)"),
		riskEntryIn:  kit.Input("").Placeholder("入场价"),
		riskStopIn:   kit.Input("").Placeholder("止损价"),
		riskTargetIn: kit.Input("").Placeholder("目标价(可选)"),
		riskSymIn:    kit.Input("").Placeholder("标的代码(可选)"),
		riskMktSel:   kit.Select("", "CN", "ETF", "HK", "US"),
		csvPathIn:    kit.Input("").Placeholder("输入券商交割单 CSV 本地路径（含：日期,代码,名称,方向,价格,数量）"),
	}
	p.ordSideSel.SetValue("买入")
	p.riskPctIn.SetValue("1.5")
	p.riskMktSel.SetValue("CN")

	p.tabGroup = kit.ToggleGroup("模拟实盘账本", "风险定仓计算器", "交易归因与导入").OnChange(func(vals []string) {
		if len(vals) == 0 {
			return
		}
		switch vals[0] {
		case "风险定仓计算器":
			p.activeTab = "risk"
			if p.summary.TotalEquity > 0 && strings.TrimSpace(p.riskEquityIn.Value()) == "" {
				p.riskEquityIn.SetValue(fmt.Sprintf("%.0f", p.summary.TotalEquity))
			}
		case "交易归因与导入":
			p.activeTab = "attribution"
			p.reloadLocal()
		default:
			p.activeTab = "paper"
			p.Refresh()
		}
	})
	p.tabGroup.SetValue("模拟实盘账本")
	p.reloadLocal()
	return p
}

func (p *TradingPage) showAlert(tone kit.Tone, title, body string) {
	if p.toast != nil {
		p.toast(tone, title, body)
	}
}

func (p *TradingPage) reloadLocal() {
	if p.db == nil {
		return
	}
	sum, err := p.engine.Summary(nil)
	if err == nil {
		p.summary = sum
		if strings.TrimSpace(p.riskEquityIn.Value()) == "" && sum.TotalEquity > 0 {
			p.riskEquityIn.SetValue(fmt.Sprintf("%.0f", sum.TotalEquity))
		}
		trades, _ := p.db.ListPaperTrades(sum.Account.ID, 200)
		p.trades = trades
		p.attr = portfolio.ComputeAttribution(trades)
	}
}

// Refresh fetches live quotes for open paper positions and recalculates equity & attribution.
func (p *TradingPage) Refresh() {
	if p.refreshing || p.db == nil {
		return
	}
	p.refreshing = true
	go func() {
		acc, err := p.db.GetDefaultPaperAccount()
		if err != nil {
			core.Update(func() { p.refreshing = false })
			return
		}
		positions, _ := p.db.ListPaperPositions(acc.ID)
		syms := make([]string, 0, len(positions))
		for _, pos := range positions {
			syms = append(syms, pos.Symbol)
		}
		var quotes map[string]market.Quote
		if len(syms) > 0 && p.marketSvc != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			quotes, _ = p.marketSvc.Quotes(ctx, syms)
			cancel()
		}
		sum, err := p.engine.Summary(quotes)
		trades, _ := p.db.ListPaperTrades(acc.ID, 200)
		attr := portfolio.ComputeAttribution(trades)
		core.Update(func() {
			p.refreshing = false
			if err == nil {
				p.summary = sum
				p.trades = trades
				p.attr = attr
			}
		})
	}()
}

func (p *TradingPage) submitOrder() {
	symRaw := strings.TrimSpace(p.ordSymIn.Value())
	canon, mkt := market.NormalizeSymbol(symRaw)
	if canon == "" {
		p.showAlert(kit.ToneDanger, "请输入有效代码", "例如 600519、00700 或 NVDA")
		return
	}
	shares, err := strconv.ParseFloat(strings.TrimSpace(p.ordSharesIn.Value()), 64)
	if err != nil || shares <= 0 {
		p.showAlert(kit.ToneDanger, "股数无效", "请输入大于 0 的委托股数")
		return
	}
	side := "buy"
	if p.ordSideSel.Value() == "卖出" {
		side = "sell"
	}
	priceStr := strings.TrimSpace(p.ordPriceIn.Value())
	price, _ := strconv.ParseFloat(priceStr, 64)
	strat := strings.TrimSpace(p.ordStratIn.Value())
	reason := strings.TrimSpace(p.ordReasonIn.Value())

	go func() {
		name := market.DisplayCode(canon)
		if p.marketSvc != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
			quotes, _ := p.marketSvc.Quotes(ctx, []string{canon})
			cancel()
			if q, ok := quotes[canon]; ok {
				if q.Name != "" {
					name = q.Name
				}
				if price <= 0 && q.Price > 0 {
					price = q.Price
				}
			}
		}
		if price <= 0 {
			core.Update(func() { p.showAlert(kit.ToneDanger, "缺少成交价", "未能获取实时现价，请手动填写价格") })
			return
		}
		tr, err := p.engine.ExecuteOrder(portfolio.OrderRequest{
			Symbol:   canon,
			Name:     name,
			Market:   mkt,
			Side:     side,
			Price:    price,
			Shares:   shares,
			Strategy: strat,
			Reason:   reason,
		})
		core.Update(func() {
			if err != nil {
				p.showAlert(kit.ToneDanger, "模拟委托失败", err.Error())
				return
			}
			p.ordPriceIn.SetValue("")
			p.ordReasonIn.SetValue("")
			p.showAlert(kit.ToneSuccess, "模拟成交", fmt.Sprintf("%s %s %.0f股 @ %.2f", strings.ToUpper(tr.Side), tr.Name, tr.Shares, tr.Price))
			p.Refresh()
		})
	}()
}

func (p *TradingPage) closePosition(pos portfolio.PositionView) {
	price := pos.LastPrice
	if price <= 0 {
		price = pos.AvgCost
	}
	tr, err := p.engine.ExecuteOrder(portfolio.OrderRequest{
		Symbol:   pos.Symbol,
		Name:     pos.Name,
		Market:   pos.Market,
		Side:     "sell",
		Price:    price,
		Shares:   pos.Shares,
		Strategy: "manual_close",
		Reason:   "一键清仓",
	})
	if err != nil {
		p.showAlert(kit.ToneDanger, "平仓失败", err.Error())
		return
	}
	p.showAlert(kit.ToneSuccess, "已平仓", fmt.Sprintf("%s 实现盈亏 %+.2f", tr.Name, tr.RealizedPnL))
	p.Refresh()
}

func (p *TradingPage) calcRisk() {
	eq, _ := strconv.ParseFloat(strings.TrimSpace(p.riskEquityIn.Value()), 64)
	if eq <= 0 {
		eq = p.summary.TotalEquity
		if eq <= 0 {
			eq = 100000
		}
	}
	rp, _ := strconv.ParseFloat(strings.TrimSpace(p.riskPctIn.Value()), 64)
	entry, _ := strconv.ParseFloat(strings.TrimSpace(p.riskEntryIn.Value()), 64)
	stop, _ := strconv.ParseFloat(strings.TrimSpace(p.riskStopIn.Value()), 64)
	target, _ := strconv.ParseFloat(strings.TrimSpace(p.riskTargetIn.Value()), 64)
	res := portfolio.CalcPositionSize(portfolio.PositionSizingInput{
		TotalEquity:   eq,
		RiskPct:       rp,
		EntryPrice:    entry,
		StopLossPrice: stop,
		TargetPrice:   target,
		Market:        p.riskMktSel.Value(),
	})
	p.riskRes = &res
}

func (p *TradingPage) applyRiskToOrder() {
	if p.riskRes == nil || p.riskRes.RecommendedShares <= 0 {
		p.showAlert(kit.ToneWarning, "请先计算定仓", "计算结果股数需大于 0")
		return
	}
	sym := strings.TrimSpace(p.riskSymIn.Value())
	if sym != "" {
		p.ordSymIn.SetValue(sym)
	}
	p.ordSideSel.SetValue("买入")
	p.ordPriceIn.SetValue(strings.TrimSpace(p.riskEntryIn.Value()))
	p.ordSharesIn.SetValue(fmt.Sprintf("%.0f", p.riskRes.RecommendedShares))
	p.ordStratIn.SetValue("risk_sized")
	p.ordReasonIn.SetValue(fmt.Sprintf("风控定仓：止损 %.2f (单笔风险 %.1f%%)", p.riskRes.StopLossPrice, p.riskRes.ActualRiskPct))
	p.activeTab = "paper"
	p.tabGroup.SetValue("模拟实盘账本")
	p.showAlert(kit.ToneInfo, "已填入模拟委托单", "请核对代码与价格后点击「提交模拟委托」")
}

func (p *TradingPage) importCSV() {
	path := strings.TrimSpace(p.csvPathIn.Value())
	if path == "" {
		p.showAlert(kit.ToneWarning, "请输入文件路径", "请填入本地券商交割单 CSV 文件路径")
		return
	}
	f, err := os.Open(path)
	if err != nil {
		p.showAlert(kit.ToneDanger, "打开文件失败", err.Error())
		return
	}
	defer f.Close()
	n, err := p.engine.ImportBrokerCSV(f)
	if err != nil {
		p.showAlert(kit.ToneDanger, "导入失败", err.Error())
		return
	}
	p.showAlert(kit.ToneSuccess, "交割单导入完成", fmt.Sprintf("成功导入 %d 笔成交记录并刷新归因", n))
	p.Refresh()
}

// Render implements el.View.
func (p *TradingPage) Render(cx *el.Context) el.Element {
	topBar := el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Child(
		el.Div().Row().Items(el.Center).Gap(12).Child(
			el.Text("模拟实盘与风控").TextSize(18).Bold(),
			p.tabGroup.Render(cx),
		),
		el.Div().Row().Items(el.Center).Gap(8).Child(
			kit.Button("刷新净值", p.Refresh).Variant(kit.ButtonGhost).Size(28).Render(cx),
			kit.Button("重置10万账户", func() {
				if p.db != nil && p.summary.Account.ID > 0 {
					_ = p.db.ResetPaperAccount(p.summary.Account.ID, 100000)
					p.showAlert(kit.ToneInfo, "已重置模拟盘", "初始资金恢复为 100,000")
					p.Refresh()
				}
			}).Variant(kit.ButtonGhost).Size(28).Render(cx),
		),
	)

	var body el.Element
	switch p.activeTab {
	case "risk":
		body = p.renderRiskCalc(cx)
	case "attribution":
		body = p.renderAttribution(cx)
	default:
		body = p.renderPaperAccount(cx)
	}

	return el.Div().Grow().MinH(el.Dp(0)).P(16).Gap(12).Items(el.Stretch).Child(topBar, body)
}

func (p *TradingPage) renderPaperAccount(cx *el.Context) el.Element {
	mc := ui.GetMarketColors(p.cfgMgr.Get().ColorScheme)
	privacy := p.cfgMgr.Get().PrivacyMode
	s := p.summary

	mask := func(val string) string {
		if privacy {
			return "****"
		}
		return val
	}

	kpi := func(label, val string, col color.NRGBA) el.Element {
		if privacy {
			col = theme.Muted
		}
		return el.Div().Grow().Gap(2).Child(
			el.Text(label).TextSize(11).TextColor(theme.Muted),
			el.Text(mask(val)).TextSize(16).Mono().Bold().TextColor(col),
		)
	}
	kpiCard := el.Div().P(14).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Row().Gap(12).Child(
		kpi("总资产", fmt.Sprintf("¥%.2f", s.TotalEquity), theme.Text),
		kpi("可用现金", fmt.Sprintf("¥%.2f (%.0f%%)", s.Account.Cash, s.CashPct), theme.Text),
		kpi("持仓市值", fmt.Sprintf("¥%.2f", s.MarketValue), theme.PrimaryText),
		kpi("累计盈亏", fmt.Sprintf("%+.2f (%+.2f%%)", s.TotalPnL, s.TotalReturnPct), mc.DeltaColor(s.TotalPnL)),
		kpi("最大回撤", fmt.Sprintf("-%.2f%%", s.MaxDrawdownPct), mc.Down),
	)

	orderBar := el.Div().P(12).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Row().Items(el.Center).Gap(8).Child(
		el.Div().W(el.Dp(96)).Child(p.ordSymIn.Render(cx)),
		el.Div().W(el.Dp(78)).Child(p.ordSideSel.Render(cx)),
		el.Div().W(el.Dp(108)).Child(p.ordPriceIn.Render(cx)),
		el.Div().W(el.Dp(84)).Child(p.ordSharesIn.Render(cx)),
		el.Div().W(el.Dp(104)).Child(p.ordStratIn.Render(cx)),
		el.Div().Grow().MinW(el.Dp(0)).Child(p.ordReasonIn.Render(cx)),
		kit.Button("提交模拟委托", p.submitOrder).Size(32).Render(cx),
	)

	// Risk warnings banner if any
	var warnEl el.Element
	if len(s.RiskWarnings) > 0 {
		warnEl = el.Div().Px(12).Py(8).Rounded(theme.RadiusMd).Bg(theme.Surface).Border(1, theme.RGB(0xF59E0B)).Row().Items(el.Center).Gap(6).Child(
			kit.Icon(kit.IconWarning).Size(14).Color(theme.RGB(0xF59E0B)).Render(cx),
			el.Text("账户风控提醒：" + strings.Join(s.RiskWarnings, " ｜ ")).TextSize(12).TextColor(theme.RGB(0xF59E0B)),
		)
	}

	// Open positions
	posCard := el.Div().Grow().MinH(el.Dp(140)).P(14).Gap(8).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch).Child(
		el.Text(fmt.Sprintf("当前持仓 (%d 只)", len(s.Positions))).TextSize(14).Bold(),
	)
	posList := el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).ScrollY().Pr(10).Gap(6).Items(el.Stretch)
	if len(s.Positions) == 0 {
		posList.Child(el.Text("当前空仓。可使用上方委托条模拟建仓，或在「风险定仓计算器」中算好股数后一键带入。").TextSize(12).TextColor(theme.Muted).P(8))
	} else {
		for _, item := range s.Positions {
			pos := item
			detailTxt := fmt.Sprintf("%.0f股 · 成本 %.2f · 现价 %.2f", pos.Shares, pos.AvgCost, pos.LastPrice)
			weightTxt := fmt.Sprintf("仓位 %.1f%% · 峰值回撤 -%.1f%%", pos.WeightPct, pos.DrawdownFromPeak)
			pnlTxt := fmt.Sprintf("%+.2f (%+.2f%%)", pos.UnrealizedPnL, pos.UnrealizedPct)
			pnlCol := mc.DeltaColor(pos.UnrealizedPnL)
			if privacy {
				detailTxt = fmt.Sprintf("****股 · 成本 **** · 现价 %.2f", pos.LastPrice)
				weightTxt = "仓位 **** · 峰值回撤 ****"
				pnlTxt = "**** (****)"
				pnlCol = theme.Muted
			}
			posList.Child(el.Div().Px(10).Py(8).Rounded(theme.RadiusSm).Bg(theme.Bg).Row().Items(el.Center).Justify(el.SpaceBetween).Child(
				el.Div().Row().Items(el.Center).Gap(10).OnClick(func() {
					if p.onOpenKLine != nil {
						p.onOpenKLine(pos.Symbol, pos.Name)
					}
				}).Child(
					el.Text(pos.Name).TextSize(13).Bold(),
					el.Text(market.DisplayCode(pos.Symbol)).TextSize(11).Mono().TextColor(theme.Muted),
					el.Text(detailTxt).TextSize(11).Mono(),
					el.Text(weightTxt).TextSize(11).TextColor(theme.Muted),
				),
				el.Div().Row().Items(el.Center).Gap(10).Child(
					el.Text(pnlTxt).TextSize(12).Mono().Bold().TextColor(pnlCol),
					kit.Button("平仓", func() { p.closePosition(pos) }).Variant(kit.ButtonGhost).Size(24).Render(cx),
				),
			))
		}
	}
	posCard.Child(posList)

	// Recent trades
	trCard := el.Div().Grow().MinH(el.Dp(130)).P(14).Gap(8).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch).Child(
		el.Text(fmt.Sprintf("最近成交流水 (%d 笔)", len(p.trades))).TextSize(14).Bold(),
	)
	trList := el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).ScrollY().Pr(10).Gap(4).Items(el.Stretch)
	for _, tr := range p.trades {
		sideTxt := "买"
		sideCol := mc.Up
		pnlTxt := fmt.Sprintf("佣金 %.2f", tr.Commission)
		pnlCol := mc.DeltaColor(tr.RealizedPnL)
		if tr.Side == "sell" {
			sideTxt = "卖"
			sideCol = mc.Down
			pnlTxt = fmt.Sprintf("实现盈亏 %+.2f (%d日)", tr.RealizedPnL, tr.HoldDays)
		}
		qtyPriceTxt := fmt.Sprintf("%s %.0f股 @ %.2f", tr.Name, tr.Shares, tr.Price)
		if privacy {
			qtyPriceTxt = fmt.Sprintf("%s ****股 @ %.2f", tr.Name, tr.Price)
			pnlTxt = "****"
			pnlCol = theme.Muted
		}
		trList.Child(el.Div().Px(10).Py(6).Rounded(theme.RadiusSm).Bg(theme.Bg).Row().Items(el.Center).Justify(el.SpaceBetween).Child(
			el.Div().Row().Items(el.Center).Gap(8).Child(
				el.Text(tr.TradedAt.Format("01-02 15:04")).TextSize(11).Mono().TextColor(theme.Muted),
				el.Text("["+sideTxt+"]").TextSize(11).Bold().TextColor(sideCol),
				el.Text(qtyPriceTxt).TextSize(12).Mono(),
				el.Text("· "+tr.Strategy).TextSize(11).TextColor(theme.Muted),
			),
			el.Text(pnlTxt).TextSize(11).Mono().TextColor(pnlCol),
		))
	}
	trCard.Child(trList)

	col := el.Div().Grow().MinH(el.Dp(0)).Gap(10).Items(el.Stretch).Child(kpiCard, orderBar)
	if warnEl != nil {
		col.Child(warnEl)
	}
	col.Child(posCard, trCard)
	return col
}

func (p *TradingPage) renderRiskCalc(cx *el.Context) el.Element {
	form := el.Div().P(16).Gap(10).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch).Child(
		el.Text("硬风控定仓计算器（以损定仓 · 杜绝单笔重伤）").TextSize(15).Bold(),
		el.Text("核心原则：每笔交易最坏止损亏损不超过总资金的 1%~2%，单票仓位不超过 20%~25%，盈亏比力争 >= 2:1。").TextSize(12).TextColor(theme.Muted),
		el.Div().Row().Items(el.Center).Gap(8).Child(
			el.Div().W(el.Dp(120)).Child(p.riskSymIn.Render(cx)),
			el.Div().W(el.Dp(80)).Child(p.riskMktSel.Render(cx)),
			el.Div().W(el.Dp(130)).Child(p.riskEquityIn.Render(cx)),
			el.Div().W(el.Dp(120)).Child(p.riskPctIn.Render(cx)),
		),
		el.Div().Row().Items(el.Center).Gap(8).Child(
			el.Div().W(el.Dp(120)).Child(p.riskEntryIn.Render(cx)),
			el.Div().W(el.Dp(120)).Child(p.riskStopIn.Render(cx)),
			el.Div().W(el.Dp(120)).Child(p.riskTargetIn.Render(cx)),
			kit.Button("计算建议仓位", p.calcRisk).Size(32).Render(cx),
			kit.Button("带入模拟委托 →", p.applyRiskToOrder).Variant(kit.ButtonGhost).Size(32).Render(cx),
		),
	)

	resBox := el.Div().Grow().P(16).Gap(8).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch)
	if p.riskRes == nil {
		resBox.Child(el.Text("输入总资金、入场价与止损价后点击「计算建议仓位」。").TextSize(13).TextColor(theme.Muted))
	} else {
		r := p.riskRes
		resBox.Child(
			el.Text("测算结果").TextSize(14).Bold(),
			el.Div().Row().Gap(16).Child(
				el.Div().Grow().Gap(2).Child(
					el.Text("建议买入股数").TextSize(11).TextColor(theme.Muted),
					el.Text(fmt.Sprintf("%.0f 股 (每手 %d)", r.RecommendedShares, r.LotSize)).TextSize(18).Mono().Bold().TextColor(theme.PrimaryText),
				),
				el.Div().Grow().Gap(2).Child(
					el.Text("占用资金 / 仓位").TextSize(11).TextColor(theme.Muted),
					el.Text(fmt.Sprintf("¥%.0f (%.1f%%)", r.PositionAmount, r.PositionPct)).TextSize(18).Mono().Bold(),
				),
				el.Div().Grow().Gap(2).Child(
					el.Text("止损最大亏损").TextSize(11).TextColor(theme.Muted),
					el.Text(fmt.Sprintf("-¥%.0f (%.2f%%)", r.MaxLossAmount, r.ActualRiskPct)).TextSize(18).Mono().Bold().TextColor(theme.RGB(0xEF4444)),
				),
				el.Div().Grow().Gap(2).Child(
					el.Text("预期盈亏比").TextSize(11).TextColor(theme.Muted),
					el.Text(fmt.Sprintf("%.2f : 1", r.RiskRewardRatio)).TextSize(18).Mono().Bold().TextColor(theme.Success),
				),
			),
		)
		for _, w := range r.Warnings {
			resBox.Child(el.Div().Row().Items(el.Center).Gap(6).Child(
				kit.Icon(kit.IconWarning).Size(14).Color(theme.RGB(0xF59E0B)).Render(cx),
				el.Text(w).TextSize(12).TextColor(theme.RGB(0xF59E0B)),
			))
		}
	}

	return el.Div().Grow().MinH(el.Dp(0)).Gap(12).Items(el.Stretch).Child(form, resBox)
}

func (p *TradingPage) renderAttribution(cx *el.Context) el.Element {
	mc := ui.GetMarketColors(p.cfgMgr.Get().ColorScheme)
	a := p.attr

	kpi := func(label, val string, col color.NRGBA) el.Element {
		return el.Div().Grow().Gap(2).Child(
			el.Text(label).TextSize(11).TextColor(theme.Muted),
			el.Text(val).TextSize(15).Mono().Bold().TextColor(col),
		)
	}
	kpiCard := el.Div().P(14).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Row().Gap(12).Child(
		kpi("已平仓笔数", fmt.Sprintf("%d 笔", a.ClosedTrades), theme.Text),
		kpi("真实胜率", fmt.Sprintf("%.1f%%", a.WinRatePct), theme.PrimaryText),
		kpi("盈亏比 (均盈/均亏)", fmt.Sprintf("%.2f", a.PayoffRatio), theme.Text),
		kpi("获利因子", fmt.Sprintf("%.2f", a.ProfitFactor), theme.Text),
		kpi("单笔期望收益", fmt.Sprintf("%+.1f", a.Expectancy), mc.DeltaColor(a.Expectancy)),
		kpi("半凯利建议上限", fmt.Sprintf("%.1f%%", a.HalfKellyPct), theme.Success),
	)

	diagCard := el.Div().P(14).Gap(6).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch).Child(
		el.Text("交易行为诊断与改进建议").TextSize(14).Bold(),
	)
	for _, d := range a.Diagnostics {
		diagCard.Child(el.Text("• " + d).TextSize(12).TextColor(theme.Text))
	}

	stratCard := el.Div().Grow().MinH(el.Dp(120)).P(14).Gap(6).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch).Child(
		el.Text("按策略标签归因统计").TextSize(14).Bold(),
	)
	sList := el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).ScrollY().Pr(10).Gap(4).Items(el.Stretch)
	if len(a.ByStrategy) == 0 {
		sList.Child(el.Text("暂无已平仓策略统计。").TextSize(12).TextColor(theme.Muted))
	} else {
		for _, st := range a.ByStrategy {
			sList.Child(el.Div().Px(10).Py(6).Rounded(theme.RadiusSm).Bg(theme.Bg).Row().Items(el.Center).Justify(el.SpaceBetween).Child(
				el.Text(fmt.Sprintf("%s  (%d 笔 · 胜率 %.1f%% · 盈亏比 %.2f)", st.Strategy, st.ClosedCount, st.WinRatePct, st.PayoffRatio)).TextSize(12).Mono(),
				el.Text(fmt.Sprintf("%+.2f", st.TotalPnL)).TextSize(12).Mono().Bold().TextColor(mc.DeltaColor(st.TotalPnL)),
			))
		}
	}
	stratCard.Child(sList)

	importCard := el.Div().P(12).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Row().Items(el.Center).Gap(8).Child(
		el.Div().Grow().Child(p.csvPathIn.Render(cx)),
		kit.Button("导入交割单 CSV", p.importCSV).Size(32).Render(cx),
	)

	return el.Div().Grow().MinH(el.Dp(0)).Gap(10).Items(el.Stretch).Child(kpiCard, diagCard, stratCard, importCard)
}
