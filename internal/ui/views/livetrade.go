package views

import (
	"context"
	"fmt"
	"image/color"
	"strings"
	"time"

	"github.com/dyike/keel/ui/core"
	"github.com/dyike/keel/ui/el"
	"github.com/dyike/keel/ui/kit"
	"github.com/dyike/keel/ui/theme"

	"github.com/dyike/CortexGo/internal/backtest"
	"github.com/dyike/CortexGo/internal/config"
	"github.com/dyike/CortexGo/internal/livetrade"
	"github.com/dyike/CortexGo/internal/market"
	"github.com/dyike/CortexGo/internal/storage"
	"github.com/dyike/CortexGo/internal/ui"
	"github.com/dyike/CortexGo/internal/ui/chart"
)

var allocationPalette = []color.NRGBA{
	theme.RGB(0x3B82F6), // blue
	theme.RGB(0x10B981), // emerald
	theme.RGB(0xF59E0B), // amber
	theme.RGB(0xEC4899), // pink
	theme.RGB(0x8B5CF6), // violet
	theme.RGB(0x06B6D4), // cyan
	theme.RGB(0xF97316), // orange
}

// LiveTradePage is a clean, minimal AI Live Paper Trading Room:
// clear surface hierarchy (Bg canvas -> Surface cards -> Subtle recessed wells),
// 5m K-line / QQQ benchmark chart, live positions & audit-linked trades,
// and right-side AI monologue + 6-axis decision radar.
type LiveTradePage struct {
	cfgMgr *config.Manager
	engine *livetrade.Engine
	toast  ToastFunc

	snap           livetrade.EngineSnapshot
	selectedSymbol string
	chartView      *chart.KLineView
	chartLoading   bool
	chartErr       string

	chartTab     string // "kline" | "equity"
	chartToggle  *kit.ToggleGroupView
	ledgerTab    string // "positions" | "trades"
	ledgerToggle *kit.ToggleGroupView
	aiTab        string // "live" | "history"
	aiToggle     *kit.ToggleGroupView

	addSymInput *kit.InputView
	selectedAud *livetrade.TradeAudit
}

// NewLiveTradePage constructs the AI Live Paper Trading Room page.
func NewLiveTradePage(
	cfgMgr *config.Manager,
	engine *livetrade.Engine,
	toast ToastFunc,
) *LiveTradePage {
	p := &LiveTradePage{
		cfgMgr:      cfgMgr,
		engine:      engine,
		toast:       toast,
		chartView:   chart.NewKLineView(),
		chartTab:    "kline",
		ledgerTab:   "positions",
		aiTab:       "live",
		addSymInput: kit.Input("").Placeholder("添加美股 如 GOOG"),
	}
	p.chartView.SetColorScheme("us")

	p.chartToggle = kit.ToggleGroup("5m K线", "净值 vs QQQ").OnChange(func(vals []string) {
		if len(vals) == 0 {
			return
		}
		if vals[0] == "净值 vs QQQ" {
			p.chartTab = "equity"
		} else {
			p.chartTab = "kline"
		}
	})
	p.chartToggle.SetValue("5m K线")

	p.ledgerToggle = kit.ToggleGroup("持仓与占比", "成交溯源").OnChange(func(vals []string) {
		if len(vals) == 0 {
			return
		}
		if vals[0] == "成交溯源" {
			p.ledgerTab = "trades"
		} else {
			p.ledgerTab = "positions"
		}
	})
	p.ledgerToggle.SetValue("持仓与占比")

	p.aiToggle = kit.ToggleGroup("实时研判", "决策记录").OnChange(func(vals []string) {
		if len(vals) == 0 {
			return
		}
		if vals[0] == "决策记录" {
			p.aiTab = "history"
		} else {
			p.aiTab = "live"
		}
	})
	p.aiToggle.SetValue("实时研判")

	p.addSymInput.OnSubmit(func(val string) {
		p.addSymbol(val)
	})

	p.snap = engine.SnapshotState()
	if len(p.snap.Watchlist) > 0 {
		p.selectedSymbol = p.snap.Watchlist[0]
	} else {
		p.selectedSymbol = "usNVDA"
	}

	engine.OnChange(func() {
		next := engine.SnapshotState()
		core.Update(func() {
			p.snap = next
		})
	})

	p.loadSelectedKLine()
	return p
}

func (p *LiveTradePage) selectSymbol(canon string) {
	if canon == "" || canon == p.selectedSymbol {
		return
	}
	p.selectedSymbol = canon
	p.loadSelectedKLine()
}

func (p *LiveTradePage) addSymbol(raw string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return
	}
	if err := p.engine.AddWatchSymbol(s); err != nil {
		emitToast(p.toast, kit.ToneDanger, "添加观察标的失败", err.Error())
		return
	}
	canon, _ := market.NormalizeSymbol(s)
	p.addSymInput.SetValue("")
	p.selectedSymbol = canon
	p.snap = p.engine.SnapshotState()
	p.loadSelectedKLine()
	emitToast(p.toast, kit.ToneSuccess, "已加入观察池", market.DisplayCode(canon))
}

func (p *LiveTradePage) loadSelectedKLine() {
	sym := p.selectedSymbol
	if sym == "" {
		return
	}
	p.chartLoading = true
	p.chartErr = ""
	go func(target string) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		bars, err := p.engine.Candlesticks(ctx, target, market.Period5m, 100)
		core.Update(func() {
			if p.selectedSymbol != target {
				return
			}
			p.chartLoading = false
			if err != nil {
				p.chartErr = err.Error()
				return
			}
			p.chartView.SetBars(bars)
		})
	}(sym)
}

func (p *LiveTradePage) connectFeed() {
	go func() {
		err := p.engine.StartFeed()
		core.Update(func() {
			p.snap = p.engine.SnapshotState()
			if err != nil {
				emitToast(p.toast, kit.ToneDanger, "连接长桥失败", err.Error())
				return
			}
			emitToast(p.toast, kit.ToneSuccess, "长桥实时行情已连接", fmt.Sprintf("已订阅 %d 只标的", p.snap.FeedStatus.Subscribed))
			p.loadSelectedKLine()
		})
	}()
}

func (p *LiveTradePage) toggleAuto() {
	if p.snap.AutoRunning {
		p.engine.StopAuto()
		emitToast(p.toast, kit.ToneInfo, "已暂停 5m 自动决策", "实时行情保持连接，可随时手动触发决策")
		return
	}
	if err := p.engine.StartAuto(); err != nil {
		emitToast(p.toast, kit.ToneDanger, "启动失败", err.Error())
		return
	}
	emitToast(p.toast, kit.ToneSuccess, "AI 直播自动交易已启动", "每根 5m K 线收盘后自动调用 OpenAI 决策并撮合")
}

func (p *LiveTradePage) runDecisionNow() {
	if p.snap.Deciding {
		return
	}
	emitToast(p.toast, kit.ToneInfo, "触发本轮 AI 决策", "正在整理行情快照并流式调用 OpenAI Responses API…")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 75*time.Second)
		defer cancel()
		dec, err := p.engine.RunDecisionCycle(ctx)
		core.Update(func() {
			p.snap = p.engine.SnapshotState()
			if err != nil {
				emitToast(p.toast, kit.ToneDanger, "AI 决策失败", err.Error())
				return
			}
			switch dec.Status {
			case "filled":
				emitToast(p.toast, kit.ToneSuccess,
					fmt.Sprintf("模拟成交 · %s %s", dec.Action, market.DisplayCode(dec.Symbol)),
					dec.Reason)
			case "rejected":
				emitToast(p.toast, kit.ToneWarning,
					fmt.Sprintf("风控拦截 · %s %s", dec.Action, market.DisplayCode(dec.Symbol)),
					dec.RejectReason)
			default:
				emitToast(p.toast, kit.ToneInfo, "本轮观望 · HOLD", dec.Reason)
			}
		})
	}()
}

func (p *LiveTradePage) resetLedger() {
	if err := p.engine.ResetAccount(); err != nil {
		emitToast(p.toast, kit.ToneDanger, "重置账本失败", err.Error())
		return
	}
	p.selectedAud = nil
	p.snap = p.engine.SnapshotState()
	emitToast(p.toast, kit.ToneSuccess, "已重置模拟账本", fmt.Sprintf("资金恢复为 $%.2f USD", p.cfgMgr.Get().LiveInitialCash))
}

func (p *LiveTradePage) inspectTrade(tradeID int64) {
	aud, err := p.engine.InspectTradeAudit(tradeID)
	if err != nil {
		emitToast(p.toast, kit.ToneDanger, "读取溯源失败", err.Error())
		return
	}
	p.selectedAud = &aud
}

// Render builds a clean, high-contrast live trading workspace on top of theme.Bg.
func (p *LiveTradePage) Render(cx *el.Context) el.Element {
	mc := ui.GetMarketColors("us")

	topBar := p.renderTopBar(cx)
	summary := p.renderSummaryStrip(mc)

	leftCol := el.Div().Grow().MinH(el.Dp(0)).Gap(12).Items(el.Stretch).Child(
		p.renderChartCard(cx, mc),
		p.renderLedgerCard(cx, mc),
	)

	rightCol := el.Div().W(el.Dp(376)).MinH(el.Dp(0)).Gap(12).Items(el.Stretch).Child(
		p.renderAIPanel(cx),
	)

	body := el.Div().Grow().MinH(el.Dp(0)).Row().Gap(12).Items(el.Stretch).Child(leftCol, rightCol)

	return el.Div().HFull().Bg(theme.Bg).P(14).Gap(12).Items(el.Stretch).Child(
		topBar,
		summary,
		body,
	)
}

func (p *LiveTradePage) renderTopBar(cx *el.Context) el.Element {
	dotCol := theme.Muted
	meta := "长桥未连接 · " + p.cfgMgr.Get().FastModel
	if p.snap.FeedStatus.Connected {
		dotCol = theme.Success
		meta = fmt.Sprintf("长桥实时 (%d只) · %s", p.snap.FeedStatus.Subscribed, p.cfgMgr.Get().FastModel)
	}
	if p.snap.AutoRunning && !p.snap.NextRunAt.IsZero() {
		rem := time.Until(p.snap.NextRunAt)
		if rem < 0 {
			rem = 0
		}
		meta += fmt.Sprintf(" · 下轮 %02d:%02d", int(rem.Minutes()), int(rem.Seconds())%60)
	}

	left := el.Div().Row().Items(el.Center).Gap(10).Child(
		el.Div().W(el.Dp(8)).H(el.Dp(8)).Rounded(theme.RadiusFull).Bg(dotCol),
		el.Text("AI 美股模拟直播间").TextSize(16).Bold().TextColor(theme.Text),
		el.Text(meta).TextSize(12).TextColor(theme.Muted),
	)

	autoLabel := "启动 5m 自动"
	autoVariant := kit.ButtonPrimary
	if p.snap.AutoRunning {
		autoLabel = "暂停自动"
		autoVariant = kit.ButtonSecondary
	}
	runLabel := "立即决策"
	if p.snap.Deciding {
		runLabel = "AI 思考中…"
	}

	right := el.Div().Row().Items(el.Center).Gap(8).Child(
		kit.Button("连接长桥", p.connectFeed).Variant(kit.ButtonSecondary).Size(28).Render(cx),
		kit.Button(autoLabel, p.toggleAuto).Variant(autoVariant).Size(28).Render(cx),
		kit.Button(runLabel, p.runDecisionNow).Variant(kit.ButtonSecondary).Size(28).Render(cx),
		kit.Button("重置", p.resetLedger).Variant(kit.ButtonGhost).Size(28).Render(cx),
	)

	return el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Child(left, right)
}

func (p *LiveTradePage) renderSummaryStrip(mc ui.MarketColors) el.Element {
	retCol := mc.DeltaColor(p.snap.TotalReturnPct)
	alphaCol := mc.DeltaColor(p.snap.AlphaPct)

	// Card 1: Equity & Cash
	card1 := el.Div().Grow().Px(14).Py(10).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Gap(4).Items(el.Stretch).Child(
		el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Child(
			el.Text("总净值 (USD)").TextSize(11).TextColor(theme.Muted),
			el.Text(fmt.Sprintf("%s (%+.2f%%)", signedUSD(p.snap.TotalPnL.StringFixed(2)), p.snap.TotalReturnPct)).TextSize(11).Mono().Bold().TextColor(retCol),
		),
		el.Text("$"+p.snap.TotalEquity.StringFixed(2)).TextSize(22).Mono().Bold().TextColor(theme.Text),
		el.Text(fmt.Sprintf("现金 $%s · 持仓 $%s · 仓位 %.0f%%",
			p.snap.Cash.StringFixed(2), p.snap.MarketValue.StringFixed(2), p.snap.PositionWeightPct)).TextSize(11).Mono().TextColor(theme.Muted),
	)

	// Card 2: Mini Equity vs QQQ
	qqqStr := "QQQ --"
	qqqCol := theme.Muted
	if bq, ok := p.snap.Quotes[p.snap.BenchmarkSymbol]; ok && bq.Last.IsPositive() {
		chg := bq.ChangePct()
		qqqStr = fmt.Sprintf("QQQ $%s %+.2f%%", bq.Last.StringFixed(2), chg)
		qqqCol = mc.DeltaColor(chg)
	}
	eqPts := make([]backtest.EquityPoint, 0, len(p.snap.EquityPoints))
	for _, ep := range p.snap.EquityPoints {
		eqPts = append(eqPts, backtest.EquityPoint{
			Date:        ep.Label,
			StrategyNAV: ep.StrategyNAV,
			BenchNAV:    ep.BenchmarkNAV,
		})
	}
	card2 := el.Div().Grow().Px(14).Py(10).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Gap(4).Items(el.Stretch).Child(
		el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Child(
			el.Text(fmt.Sprintf("相对 QQQ  %+.2f%%", p.snap.AlphaPct)).TextSize(11).Bold().TextColor(alphaCol),
			el.Text(qqqStr).TextSize(11).Mono().TextColor(qqqCol),
		),
		el.Div().H(el.Dp(48)).Items(el.Stretch).Child(chart.MiniEquityCurve(eqPts, retCol)),
	)

	// Card 3: Stats & Stance
	card3 := el.Div().Grow().Px(14).Py(10).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Gap(4).Items(el.Stretch).Child(
		el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Child(
			el.Text("实盘统计").TextSize(11).TextColor(theme.Muted),
			el.Text(fmt.Sprintf("胜率 %.0f%% · 回撤 %.2f%%", p.snap.WinRatePct, p.snap.MaxDrawdownPct)).TextSize(11).Mono().TextColor(theme.Text),
		),
		el.Text(p.snap.LatestStance).TextSize(12).TextColor(theme.Text),
	)

	return el.Div().H(el.Dp(92)).Row().Gap(12).Items(el.Stretch).Child(card1, card2, card3)
}

func (p *LiveTradePage) renderChartCard(cx *el.Context, mc ui.MarketColors) el.Element {
	// Clean watchlist pill bar
	pills := el.Div().Grow().Row().Items(el.Center).Gap(6)
	maxChips := min(len(p.snap.Watchlist), 6)
	for i := 0; i < maxChips; i++ {
		canon := p.snap.Watchlist[i]
		code := market.DisplayCode(canon)
		q, hasQ := p.snap.Quotes[canon]
		selected := canon == p.selectedSymbol

		bg := theme.Subtle
		fg := theme.Text
		if selected {
			bg = theme.Primary
			fg = theme.RGB(0xFFFFFF)
		}

		label := code
		if hasQ && q.Last.IsPositive() {
			label = fmt.Sprintf("%s %+.1f%%", code, q.ChangePct())
		}

		pills.Child(el.Div().Px(10).Py(5).Rounded(theme.RadiusMd).Bg(bg).Focusable(false).OnClick(func() {
			p.selectSymbol(canon)
		}).Child(
			el.Text(label).TextSize(11).Mono().Bold().TextColor(fg),
		))
	}

	topRow := el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Gap(8).Child(
		pills,
		el.Div().Row().Items(el.Center).Gap(6).Child(
			el.Div().W(el.Dp(118)).Child(p.addSymInput.Render(cx)),
			p.chartToggle.Render(cx),
		),
	)

	var body el.Element
	if p.chartTab == "equity" {
		pts := make([]backtest.EquityPoint, 0, len(p.snap.EquityPoints))
		for _, ep := range p.snap.EquityPoints {
			pts = append(pts, backtest.EquityPoint{
				Date:        ep.Label,
				StrategyNAV: ep.StrategyNAV,
				BenchNAV:    ep.BenchmarkNAV,
			})
		}
		if len(pts) < 2 {
			body = el.Div().Grow().Items(el.Center).Justify(el.Center).Child(
				el.Text("运行至少 2 轮 AI 决策后显示「账户净值 vs QQQ 基准」对比曲线").TextSize(12).TextColor(theme.Muted),
			)
		} else {
			body = el.Div().Grow().Items(el.Stretch).Child(chart.EquityCurve(pts))
		}
	} else {
		if p.chartLoading {
			body = el.Div().Grow().Items(el.Center).Justify(el.Center).Child(
				el.Text("正在拉取 5m K 线…").TextSize(12).TextColor(theme.Muted),
			)
		} else if p.chartErr != "" {
			body = el.Div().Grow().Items(el.Center).Justify(el.Center).Gap(6).Child(
				el.Text("K 线提示："+p.chartErr).TextSize(12).TextColor(theme.Muted),
				el.Text("点击右上角「连接长桥」后自动订阅美股实时行情与 5m K 线").TextSize(11).TextColor(theme.Muted),
			)
		} else {
			body = el.Div().Grow().MinH(el.Dp(265)).Items(el.Stretch).Child(p.chartView.Render(cx))
		}
	}

	return el.Div().Grow().MinH(el.Dp(320)).P(12).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Gap(10).Items(el.Stretch).Child(
		topRow,
		body,
	)
}

func (p *LiveTradePage) renderLedgerCard(cx *el.Context, mc ui.MarketColors) el.Element {
	header := el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Child(
		el.Text("模拟账本（SQLite 持久化）").TextSize(13).Bold().TextColor(theme.Text),
		p.ledgerToggle.Render(cx),
	)

	var content el.Element
	if p.ledgerTab == "positions" {
		slices := make([]chart.DonutSlice, 0, len(p.snap.Positions)+1)
		rows := el.Div().Grow().MinH(el.Dp(0)).ScrollY().Gap(6).Items(el.Stretch)

		for i, pos := range p.snap.Positions {
			col := allocationPalette[i%len(allocationPalette)]
			mvF, _ := pos.MarketValue.Float64()
			slices = append(slices, chart.DonutSlice{
				Label: market.DisplayCode(pos.Symbol),
				Value: mvF,
				Color: col,
			})
			pnlCol := mc.DeltaColor(pos.UnrealizedPct)
			rows.Child(el.Div().Px(10).Py(7).Rounded(theme.RadiusMd).Bg(theme.Subtle).Row().Items(el.Center).Justify(el.SpaceBetween).Child(
				el.Div().Row().Items(el.Center).Gap(8).Child(
					el.Div().W(el.Dp(7)).H(el.Dp(7)).Rounded(theme.RadiusFull).Bg(col),
					el.Text(market.DisplayCode(pos.Symbol)).TextSize(12).Bold().TextColor(theme.Text),
					el.Text(pos.Shares.StringFixed(4)+" 股 · 均价 $"+pos.AvgCost.StringFixed(2)).TextSize(11).Mono().TextColor(theme.Muted),
				),
				el.Div().Row().Items(el.Center).Gap(10).Child(
					el.Text("$"+pos.MarketValue.StringFixed(2)).TextSize(12).Mono().Bold().TextColor(theme.Text),
					el.Text(fmt.Sprintf("%+.2f%%", pos.UnrealizedPct)).TextSize(11).Mono().Bold().TextColor(pnlCol),
				),
			))
		}
		cashF, _ := p.snap.Cash.Float64()
		cashCol := theme.RGB(0x94A3B8)
		slices = append(slices, chart.DonutSlice{Label: "现金", Value: cashF, Color: cashCol})
		rows.Child(el.Div().Px(10).Py(7).Rounded(theme.RadiusMd).Bg(theme.Subtle).Row().Items(el.Center).Justify(el.SpaceBetween).Child(
			el.Div().Row().Items(el.Center).Gap(8).Child(
				el.Div().W(el.Dp(7)).H(el.Dp(7)).Rounded(theme.RadiusFull).Bg(cashCol),
				el.Text("可用现金").TextSize(12).Bold().TextColor(theme.Text),
			),
			el.Text(fmt.Sprintf("$%s (%.0f%%)", p.snap.Cash.StringFixed(2), 100-p.snap.PositionWeightPct)).TextSize(11).Mono().TextColor(theme.Muted),
		))

		donut := el.Div().W(el.Dp(108)).H(el.Dp(108)).Child(
			chart.DonutChart(slices, fmt.Sprintf("%.0f%%", p.snap.PositionWeightPct), fmt.Sprintf("持仓 %d 只", len(p.snap.Positions))),
		)
		content = el.Div().Grow().MinH(el.Dp(0)).Row().Gap(14).Items(el.Center).Child(rows, donut)
	} else {
		list := el.Div().Grow().MinH(el.Dp(0)).ScrollY().Gap(6).Items(el.Stretch)
		if len(p.snap.Trades) == 0 {
			list.Child(el.Div().Py(24).Items(el.Center).Child(
				el.Text("暂无模拟成交记录，点击任意成交可追溯当时的行情快照与 AI 决策").TextSize(12).TextColor(theme.Muted),
			))
		} else {
			for _, tr := range p.snap.Trades {
				tCopy := tr
				sideCol := mc.Up
				if tCopy.Side == "SELL" {
					sideCol = mc.Down
				}
				bg := theme.Subtle
				if p.selectedAud != nil && p.selectedAud.Trade.ID == tCopy.ID {
					bg = theme.Highlight
				}
				list.Child(el.Div().Px(10).Py(7).Rounded(theme.RadiusMd).Bg(bg).Focusable(false).Row().Items(el.Center).Justify(el.SpaceBetween).OnClick(func() {
					p.inspectTrade(tCopy.ID)
				}).Child(
					el.Div().Row().Items(el.Center).Gap(8).Child(
						el.Text(tCopy.ExecutedAt.Format("01-02 15:04")).TextSize(11).Mono().TextColor(theme.Muted),
						el.Text(tCopy.Side).TextSize(11).Bold().TextColor(sideCol),
						el.Text(market.DisplayCode(tCopy.Symbol)).TextSize(12).Bold().TextColor(theme.Text),
						el.Text(fmt.Sprintf("%s 股 @ $%s", tCopy.Shares[:min(len(tCopy.Shares), 6)], tCopy.FillPrice[:min(len(tCopy.FillPrice), 6)])).TextSize(11).Mono().TextColor(theme.Text),
					),
					el.Text(fmt.Sprintf("决策 #%d 溯源 ▸", tCopy.DecisionID)).TextSize(11).TextColor(theme.PrimaryText),
				))
			}
		}
		if p.selectedAud != nil {
			list.Child(p.renderAuditDrawer(p.selectedAud))
		}
		content = list
	}

	return el.Div().H(el.Dp(176)).P(12).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Gap(8).Items(el.Stretch).Child(
		header,
		content,
	)
}

func (p *LiveTradePage) renderAIPanel(cx *el.Context) el.Element {
	header := el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Child(
		el.Text("AI 交易员思考流").TextSize(14).Bold().TextColor(theme.Text),
		p.aiToggle.Render(cx),
	)

	var body el.Element
	if p.aiTab == "history" {
		tl := el.Div().Grow().MinH(el.Dp(0)).ScrollY().Gap(8).Items(el.Stretch)
		if len(p.snap.Decisions) == 0 {
			tl.Child(el.Div().Py(28).Items(el.Center).Child(
				el.Text("暂无历史决策记录，点击「立即决策」或启动 5m 自动运行").TextSize(12).TextColor(theme.Muted),
			))
		} else {
			for _, dec := range p.snap.Decisions {
				tl.Child(renderDecisionCard(dec))
			}
		}
		body = tl
	} else {
		// Recessed monologue well (theme.Subtle gives crisp gray-white contrast on Surface)
		conf := int(p.snap.LatestConfidence * 100)
		monoTitle := fmt.Sprintf("实时独白 · 信心 %d%%", conf)
		monoText := p.snap.LatestStance
		if p.snap.Deciding {
			monoTitle = "● 流式思考输出中…"
			if p.snap.StreamingText != "" {
				monoText = p.snap.StreamingText
			}
		} else if len(p.snap.Decisions) > 0 && p.snap.Decisions[0].Monologue != "" {
			monoText = p.snap.Decisions[0].Monologue
		}

		monoBox := el.Div().P(12).Rounded(theme.RadiusMd).Bg(theme.Subtle).Gap(6).Items(el.Stretch).Child(
			el.Text(monoTitle).TextSize(11).Bold().TextColor(theme.PrimaryText),
			el.Text(monoText).TextSize(12).TextColor(theme.Text),
			el.Text("下轮计划："+p.snap.LatestPlanNote).TextSize(11).TextColor(theme.Muted),
		)
		if p.snap.LastError != "" {
			monoBox.Child(el.Text("提示："+p.snap.LastError).TextSize(11).TextColor(theme.Warning))
		}

		// Clean spacious 6-Axis Radar Card
		rs := p.snap.RadarScores
		axes := []chart.RadarAxis{
			{Label: "趋势结构", Score: rs[0]},
			{Label: "资金动量", Score: rs[1]},
			{Label: "相对强弱", Score: rs[2]},
			{Label: "盈亏赔率", Score: rs[3]},
			{Label: "风险可控", Score: rs[4]},
			{Label: "入场时机", Score: rs[5]},
		}
		avgScore := (rs[0] + rs[1] + rs[2] + rs[3] + rs[4] + rs[5]) / 6.0
		radarBox := el.Div().Grow().MinH(el.Dp(230)).P(12).Rounded(theme.RadiusMd).Bg(theme.Subtle).Gap(6).Items(el.Stretch).Child(
			el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Child(
				el.Text(market.DisplayCode(p.selectedSymbol)+" · 六维决策雷达").TextSize(12).Bold().TextColor(theme.Text),
				el.Text(fmt.Sprintf("综合 %.0f 分", avgScore)).TextSize(11).Mono().Bold().TextColor(theme.PrimaryText),
			),
			chart.RadarChart(axes, fmt.Sprintf("%.0f", avgScore), theme.Primary),
		)

		body = el.Div().Grow().MinH(el.Dp(0)).Gap(10).Items(el.Stretch).Child(monoBox, radarBox)
	}

	return el.Div().HFull().P(12).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Gap(10).Items(el.Stretch).Child(
		header,
		body,
	)
}

func (p *LiveTradePage) renderAuditDrawer(aud *livetrade.TradeAudit) el.Element {
	snapPreview := aud.Decision.SnapshotJSON
	if len(snapPreview) > 280 {
		snapPreview = snapPreview[:280] + "…"
	}
	return el.Div().P(10).Rounded(theme.RadiusMd).Bg(theme.Subtle).Border(1, theme.Primary).Gap(4).Items(el.Stretch).Child(
		el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Child(
			el.Text(fmt.Sprintf("成交 #%d 溯源 · 决策 #%d (%s)", aud.Trade.ID, aud.Decision.ID, aud.Decision.Model)).TextSize(12).Bold().TextColor(theme.PrimaryText),
			el.Text("关闭").TextSize(11).TextColor(theme.Muted).Focusable(false).OnClick(func() { p.selectedAud = nil }),
		),
		el.Text(fmt.Sprintf("成交价 $%s | 最新 $%s | Bid1 $%s | Ask1 $%s | 费 $%s",
			aud.Trade.FillPrice, aud.Trade.QuotePrice, aud.Trade.BidPrice, aud.Trade.AskPrice, aud.Trade.FeeUSD)).TextSize(10).Mono().TextColor(theme.Text),
		el.Text("理由："+aud.Decision.Reason).TextSize(11).TextColor(theme.Text),
		el.Text("行情快照："+snapPreview).TextSize(10).Mono().TextColor(theme.Muted),
	)
}

func renderDecisionCard(dec storage.LiveDecision) el.Element {
	badgeCol := theme.Muted
	switch dec.Action {
	case "BUY":
		badgeCol = theme.Success
	case "SELL":
		badgeCol = theme.Danger
	}
	statusLabel := dec.Status
	switch dec.Status {
	case "filled":
		statusLabel = "已成交"
	case "rejected":
		statusLabel = "风控拦截"
	case "error":
		statusLabel = "调用异常"
	case "hold":
		statusLabel = "观望"
	}

	title := dec.Action
	if dec.Symbol != "" {
		title += " " + market.DisplayCode(dec.Symbol)
	}
	card := el.Div().P(10).Rounded(theme.RadiusMd).Bg(theme.Subtle).Gap(4).Items(el.Stretch).Child(
		el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Child(
			el.Text(title+" · "+statusLabel).TextSize(12).Bold().TextColor(badgeCol),
			el.Text(dec.BarTime).TextSize(10).Mono().TextColor(theme.Muted),
		),
	)
	if dec.Reason != "" {
		card.Child(el.Text(dec.Reason).TextSize(11).TextColor(theme.Text))
	}
	if dec.RejectReason != "" {
		card.Child(el.Text("原因："+dec.RejectReason).TextSize(10).TextColor(theme.Warning))
	}
	return card
}

func signedUSD(s string) string {
	if strings.HasPrefix(s, "-") {
		return "-$" + s[1:]
	}
	return "+$" + s
}
