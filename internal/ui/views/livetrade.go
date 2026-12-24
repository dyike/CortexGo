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
	"github.com/shopspring/decimal"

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
	cfgMgr       *config.Manager
	engine       *livetrade.Engine
	openSettings func(section string)
	onOpenKLine  func(symbol, name string)
	toast        ToastFunc

	snap           livetrade.EngineSnapshot
	selectedSymbol string
	chartView      *chart.KLineView
	chartLoading   bool
	chartErr       string

	chartTab     string // "kline" | "equity"
	chartToggle  *kit.ToggleGroupView
	ledgerTab    string // "positions" | "trades" | "discover"
	ledgerToggle *kit.ToggleGroupView
	aiTab        string // "live" | "history"
	aiToggle     *kit.ToggleGroupView
	expandedPane string // "" | "chart" | "ledger" | "ai"
	expandIcon   *kit.IconView
	collapseIcon *kit.IconView

	addSymInput       *kit.InputView
	selectedAud       *livetrade.TradeAudit
	historyDate       string // "" = all dates, or "YYYY-MM-DD"
	historyOnlyTrades bool
	archiveOpen       time.Time
	confirmResetUntil time.Time
	connecting        bool
	discovering       bool
	discoverGen       uint64
	sentimentScanning bool
	sentimentGen      uint64
}

// NewLiveTradePage constructs the AI Live Paper Trading Room page.
func NewLiveTradePage(
	cfgMgr *config.Manager,
	engine *livetrade.Engine,
	openSettings func(section string),
	toast ToastFunc,
) *LiveTradePage {
	p := &LiveTradePage{
		cfgMgr:       cfgMgr,
		engine:       engine,
		openSettings: openSettings,
		toast:        toast,
		chartView:    chart.NewKLineView(),
		chartTab:     "kline",
		ledgerTab:    "positions",
		aiTab:        "live",
		addSymInput:  kit.Input("").Placeholder("添加代码"),
		expandIcon:   mustSVGIcon(svgExpandIcon),
		collapseIcon: mustSVGIcon(svgCollapseIcon),
	}
	p.chartView.SetColorScheme("us")

	p.chartToggle = kit.ToggleGroup("5m K线", "净值 vs 基准").OnChange(func(vals []string) {
		if len(vals) == 0 {
			return
		}
		if vals[0] == "净值 vs 基准" {
			p.chartTab = "equity"
		} else {
			p.chartTab = "kline"
		}
	})
	p.chartToggle.SetValue("5m K线")

	p.ledgerToggle = kit.ToggleGroup("持仓与占比", "成交溯源", "发现标的").OnChange(func(vals []string) {
		if len(vals) == 0 {
			return
		}
		switch vals[0] {
		case "成交溯源":
			p.ledgerTab = "trades"
		case "发现标的":
			p.ledgerTab = "discover"
			if len(p.snap.Discoveries) == 0 && !p.discovering {
				p.runDiscover()
			}
		default:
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
	} else if p.snap.Market == config.LiveMarketHK {
		p.selectedSymbol = "hk00700"
	} else {
		p.selectedSymbol = "usNVDA"
	}

	engine.OnChange(func() {
		core.Update(func() {
			next := engine.SnapshotState()
			reopened := p.snap.MarketClosed && !next.MarketClosed
			marketSwitched := p.snap.Market != next.Market
			wasViewingArchive := !p.archiveOpen.IsZero()
			p.snap = next
			if marketSwitched {
				p.selectedAud = nil
				p.chartErr = ""
				p.chartView.SetBars(nil)
				p.discoverGen++
				p.discovering = false
				p.sentimentGen++
				p.sentimentScanning = false
				if wasViewingArchive && next.MarketClosed {
					p.archiveOpen = next.SessionOpen
				}
				if len(next.Watchlist) > 0 {
					p.selectedSymbol = next.Watchlist[0]
				}
				p.loadSelectedKLine()
				if p.ledgerTab == "discover" && len(next.Discoveries) == 0 {
					p.runDiscover()
				}
				return
			}
			if reopened {
				p.loadSelectedKLine()
			}
		})
	})

	if !p.snap.MarketClosed {
		p.loadSelectedKLine()
	}
	return p
}

// SetOpenKLine registers a callback to jump directly from the live room to the unified K-Line desk.
func (p *LiveTradePage) SetOpenKLine(fn func(symbol, name string)) {
	p.onOpenKLine = fn
}

func (p *LiveTradePage) isHK() bool {
	return p.snap.Market == config.LiveMarketHK
}

func (p *LiveTradePage) currSym() string {
	if p.snap.CurrencySymbol != "" {
		return p.snap.CurrencySymbol
	}
	return "$"
}

func (p *LiveTradePage) benchLabel() string {
	if p.snap.BenchmarkSymbol != "" {
		return market.DisplayCode(p.snap.BenchmarkSymbol)
	}
	if p.isHK() {
		return "02800"
	}
	return "QQQ"
}

func (p *LiveTradePage) symName(canon string) string {
	if canon == "" {
		return ""
	}
	if p.snap.SymbolNames != nil {
		if n := p.snap.SymbolNames[canon]; n != "" {
			return n
		}
	}
	return livetrade.LookupSymbolName(canon)
}

func (p *LiveTradePage) marketTitle() string {
	if p.isHK() {
		return "港股"
	}
	return "美股"
}

func (p *LiveTradePage) quickBuySpec() (amount float64, label string) {
	if p.isHK() {
		return 10000, "买 HK$1万"
	}
	return 20, "买 $20"
}

func (p *LiveTradePage) switchMarket(target string) {
	if target == p.snap.MarketPref {
		return
	}
	wasViewingArchive := !p.archiveOpen.IsZero()
	_ = p.cfgMgr.Update(func(c *config.Config) {
		c.LiveMarket = target
	})
	p.engine.RefreshMode()
	p.snap = p.engine.SnapshotState()
	p.selectedAud = nil
	p.historyDate = ""
	p.chartErr = ""
	p.chartView.SetBars(nil)
	p.discoverGen++
	p.discovering = false
	p.sentimentGen++
	p.sentimentScanning = false
	if wasViewingArchive && p.snap.MarketClosed {
		p.archiveOpen = p.snap.SessionOpen
	}
	if len(p.snap.Watchlist) > 0 {
		p.selectedSymbol = p.snap.Watchlist[0]
	}
	p.loadSelectedKLine()
	if p.ledgerTab == "discover" && len(p.snap.Discoveries) == 0 {
		p.runDiscover()
	}
	var label string
	switch target {
	case config.LiveMarketHK:
		label = "已固定为港股直播间 (HKD)"
	case config.LiveMarketUS:
		label = "已固定为美股直播间 (USD)"
	default:
		label = fmt.Sprintf("已开启港美自动切换 · 当前：%s (%s)", p.marketTitle(), p.snap.Currency)
	}
	emitToast(p.toast, kit.ToneInfo, label, fmt.Sprintf("观察池 %d 只 · 基准 %s", len(p.snap.Watchlist), p.benchLabel()))
}

const (
	svgExpandIcon   = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path fill="currentColor" d="M5 10V5h5v2H7v3H5zm9-5h5v5h-2V7h-3V5zm3 9h2v5h-5v-2h3v-3zM7 14v3h3v2H5v-5h2z"/></svg>`
	svgCollapseIcon = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path fill="currentColor" d="M5 16h3v3h2v-5H5v2zm3-8H5v2h5V5H8v3zm6 11h2v-3h3v-2h-5v5zm2-11V5h-2v5h5V8h-3z"/></svg>`
)

func mustSVGIcon(raw string) *kit.IconView {
	ic, err := kit.SVGIcon([]byte(raw))
	if err != nil {
		return kit.Icon(kit.IconExternalLink)
	}
	return ic
}

func (p *LiveTradePage) renderZoomButton(cx *el.Context, paneID string) el.Element {
	expanded := p.expandedPane == paneID
	ic := p.expandIcon
	fg := theme.Muted
	bg := theme.Subtle
	onClick := func() { p.expandedPane = paneID }
	if expanded {
		ic = p.collapseIcon
		fg = theme.PrimaryText
		bg = theme.Highlight
		onClick = func() { p.expandedPane = "" }
	}
	return el.Div().W(el.Dp(26)).H(el.Dp(26)).Rounded(theme.RadiusMd).Bg(bg).Border(1, theme.Border).
		NoShrink().Focusable(false).Items(el.Center).Justify(el.Center).
		Hover(func(st *el.Style) { st.Bg(theme.Highlight) }).
		OnClick(onClick).
		Child(ic.Size(15).Color(fg).Render(cx))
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
	if p.connecting {
		return
	}
	p.connecting = true
	go func() {
		err := p.engine.StartFeed()
		core.Update(func() {
			p.connecting = false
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
		p.engine.DisarmAuto()
		emitToast(p.toast, kit.ToneInfo, "已暂停自动交易", "已关闭自动决策，可随时手动触发或重新开启")
		return
	}
	if err := p.engine.ArmAuto(); err != nil {
		emitToast(p.toast, kit.ToneDanger, "启动失败", err.Error())
		return
	}
	if p.snap.MarketClosed {
		emitToast(p.toast, kit.ToneSuccess, "已预约开盘自动交易", fmt.Sprintf("下次开盘 %s 自动连接长桥并启动决策", p.snap.SessionOpen.Local().Format("01-02 15:04")))
		return
	}
	emitToast(p.toast, kit.ToneSuccess, "AI 直播自动交易已启动", fmt.Sprintf("每 %d 分钟自动评估盘面并按风控执行", max(p.cfgMgr.Get().LiveIntervalMinutes, 1)))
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
	now := time.Now()
	if p.confirmResetUntil.IsZero() || now.After(p.confirmResetUntil) {
		p.confirmResetUntil = now.Add(4 * time.Second)
		emitToast(p.toast, kit.ToneWarning, "再次点击确认重置", "将清空当前模拟持仓、成交与净值曲线，4 秒内再次点击生效")
		go func(deadline time.Time) {
			time.Sleep(4200 * time.Millisecond)
			core.Update(func() {
				if p.confirmResetUntil.Equal(deadline) {
					p.confirmResetUntil = time.Time{}
				}
			})
		}(p.confirmResetUntil)
		return
	}
	p.confirmResetUntil = time.Time{}
	if err := p.engine.ResetAccount(); err != nil {
		emitToast(p.toast, kit.ToneDanger, "重置账本失败", err.Error())
		return
	}
	p.selectedAud = nil
	p.snap = p.engine.SnapshotState()
	emitToast(p.toast, kit.ToneSuccess, "已重置模拟账本", fmt.Sprintf("资金恢复为 %s%s %s", p.currSym(), p.snap.InitialCash.StringFixed(2), p.snap.Currency))
}

func (p *LiveTradePage) flattenPosition(symbol string) {
	go func() {
		tr, err := p.engine.FlattenPosition(symbol)
		core.Update(func() {
			p.snap = p.engine.SnapshotState()
			if err != nil {
				emitToast(p.toast, kit.ToneDanger, "手动平仓失败", err.Error())
				return
			}
			cs := p.currSym()
			emitToast(p.toast, kit.ToneSuccess,
				fmt.Sprintf("已手动平仓 · %s", market.DisplayCode(tr.Symbol)),
				fmt.Sprintf("成交价 %s%s · 实现盈亏 %s", cs, formatLiveDecimal(tr.FillPrice, 2), signedMoney(cs, formatLiveDecimal(tr.RealizedPnL, 2))))
		})
	}()
}

func (p *LiveTradePage) runDiscover() {
	if p.discovering {
		return
	}
	p.discovering = true
	p.discoverGen++
	gen := p.discoverGen
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		items, err := p.engine.DiscoverOpportunities(ctx, 10)
		core.Update(func() {
			if gen != p.discoverGen {
				return
			}
			p.discovering = false
			p.snap = p.engine.SnapshotState()
			if err != nil {
				emitToast(p.toast, kit.ToneDanger, fmt.Sprintf("扫描%s失败", p.marketTitle()), err.Error())
				return
			}
			emitToast(p.toast, kit.ToneSuccess, fmt.Sprintf("%s机会扫描完成", p.marketTitle()), fmt.Sprintf("已筛选 %d 只高关注度标的", len(items)))
		})
	}()
}

func (p *LiveTradePage) runSentimentScan() {
	if p.sentimentScanning {
		return
	}
	p.sentimentScanning = true
	p.sentimentGen++
	gen := p.sentimentGen
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 55*time.Second)
		defer cancel()
		rep, err := p.engine.RunSentimentSelection(ctx, true)
		core.Update(func() {
			if gen != p.sentimentGen {
				return
			}
			p.sentimentScanning = false
			p.snap = p.engine.SnapshotState()
			if err != nil {
				emitToast(p.toast, kit.ToneDanger, "舆情选股失败", err.Error())
				return
			}
			detail := rep.Summary
			if len(rep.PromotedSymbols) > 0 {
				codes := make([]string, 0, len(rep.PromotedSymbols))
				for _, s := range rep.PromotedSymbols {
					codes = append(codes, market.DisplayCode(s))
				}
				detail = fmt.Sprintf("已自动纳入观察池：%s · %s", strings.Join(codes, ", "), rep.Summary)
			}
			emitToast(p.toast, kit.ToneSuccess, fmt.Sprintf("舆情选股完成（%d 只）", len(rep.Picks)), detail)
		})
	}()
}

func (p *LiveTradePage) quickBuy(symbol string, notionalUSD float64) {
	go func() {
		tr, err := p.engine.ExecuteManualOrder("BUY", symbol, notionalUSD, "")
		core.Update(func() {
			p.snap = p.engine.SnapshotState()
			if err != nil {
				emitToast(p.toast, kit.ToneDanger, "模拟买入失败", err.Error())
				return
			}
			p.selectedSymbol = tr.Symbol
			p.loadSelectedKLine()
			cs := p.currSym()
			emitToast(p.toast, kit.ToneSuccess,
				fmt.Sprintf("下单成交 · %s", market.DisplayCode(tr.Symbol)),
				fmt.Sprintf("%s 股 @ %s%s（%s%s）", formatLiveDecimal(tr.Shares, 2), cs, formatLiveDecimal(tr.FillPrice, 2), cs, formatLiveDecimal(tr.NotionalUSD, 2)))
		})
	}()
}

func (p *LiveTradePage) inspectTrade(tradeID int64) {
	aud, err := p.engine.InspectTradeAudit(tradeID)
	if err != nil {
		emitToast(p.toast, kit.ToneDanger, "读取溯源失败", err.Error())
		return
	}
	p.selectedAud = &aud
}

// Render builds a clean, responsive live trading workspace on top of theme.Bg.
func (p *LiveTradePage) Render(cx *el.Context) el.Element {
	mc := ui.GetMarketColors("us")
	if p.expandedPane != "" {
		cx.Shortcut("escape", func() { p.expandedPane = "" })
	}

	vpW, vpH := cx.ViewportSize()
	if vpW <= 0 {
		vpW = 1280
	}
	if vpH <= 0 {
		vpH = 800
	}
	roomW, _ := cx.LastSize("livetrade-root")
	if roomW <= 0 {
		roomW = vpW - 210
		if roomW < 720 {
			roomW = vpW
		}
	}
	rightW := float32(368)
	if roomW < 1180 {
		rightW = 324
	}
	leftW := roomW - rightW - 36
	if p.expandedPane == "ledger" {
		leftW = roomW - 24
	}

	topBar := p.renderTopBar(cx)
	room := el.Div().ID("livetrade-root").HFull().Bg(theme.Bg).P(12).Gap(10).Items(el.Stretch).Child(topBar)

	switch p.expandedPane {
	case "chart":
		room.Child(el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).Items(el.Stretch).Child(
			p.renderChartCard(cx, mc),
		))
	case "ledger":
		room.Child(el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).Items(el.Stretch).Child(
			p.renderLedgerCard(cx, mc, leftW, vpH),
		))
	case "ai":
		room.Child(el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).Items(el.Stretch).Child(
			p.renderAIPanel(cx, roomW),
		))
	default:
		summary := p.renderSummaryStrip(mc)
		leftCol := el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).Gap(10).Items(el.Stretch).Child(
			p.renderChartCard(cx, mc),
			p.renderLedgerCard(cx, mc, leftW, vpH),
		)
		rightCol := el.Div().W(el.Dp(rightW)).NoShrink().MinH(el.Dp(0)).Gap(10).Items(el.Stretch).Child(
			p.renderAIPanel(cx, rightW),
		)
		body := el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).Row().Gap(10).Items(el.Stretch).Child(leftCol, rightCol)
		room.Child(summary, body)
	}

	if p.snap.MarketClosed && !p.archiveOpen.Equal(p.snap.SessionOpen) {
		room.Child(p.renderClosed(cx))
	}
	return room
}

func (p *LiveTradePage) renderClosed(cx *el.Context) el.Element {
	s := p.snap
	cs := p.currSym()
	mktName := p.marketTitle()
	next := "下次开盘 " + s.SessionOpen.Local().Format("01-02 15:04 MST")
	if s.AutoRunning {
		next += " · 开盘后自动恢复决策"
	}
	equity := cs + s.TotalEquity.StringFixed(2)
	label := "账户净值"
	if len(s.Quotes) == 0 && len(s.Positions) > 0 {
		label = "按成本估值"
		if n := len(s.EquityPoints); n > 0 {
			label = "上次记录净值"
			equity = cs + formatLiveDecimal(s.EquityPoints[n-1].EquityUSD, 2)
		}
	}
	position := "空仓"
	if len(s.Positions) == 1 {
		position = market.DisplayCode(s.Positions[0].Symbol)
	} else if len(s.Positions) > 1 {
		position = fmt.Sprintf("%d 只股票", len(s.Positions))
	}
	last := "暂无记录"
	if len(s.Decisions) > 0 {
		last = s.Decisions[0].CreatedAt.Local().Format("01-02 15:04")
	}
	metric := func(name, value string) el.Element {
		return el.Div().Gap(5).Child(el.Text(name).TextSize(11).TextColor(theme.Muted), el.Text(value).Mono().Bold().TextSize(14).TextColor(theme.Text))
	}
	subHead := mktName + "休市 · 行情推流已暂停"
	mainHead := "AI 交易员已打烊"
	desc := "休市期间暂停 AI 调用，可查看持仓、成交和历史决策，或切换至另一市场。"
	if s.SessionPhase == "lunch_break" {
		subHead = "港股午间休市 (12:00-13:00 HKT)"
		mainHead = "午间休市 · 等待下午盘"
		desc = "港交所午休期间暂缓决策，13:00 自动恢复实时盘口与 5m AI 决策。"
	}
	otherMarket := config.LiveMarketHK
	otherLabel := "切换至港股直播间"
	if p.isHK() {
		otherMarket = config.LiveMarketUS
		otherLabel = "切换至美股直播间"
	}
	card := el.Div().W(el.Dp(480)).P(24).Gap(18).Items(el.Stretch).Bg(theme.Surface).Rounded(theme.RadiusLg).Border(1, theme.Border).Child(
		el.Div().Row().Gap(12).Items(el.Center).Child(
			el.Div().P(10).Rounded(theme.RadiusMd).Bg(theme.Subtle).Child(kit.Icon(kit.IconClock).Size(24).Color(theme.PrimaryText).Render(cx)),
			el.Div().Gap(4).Child(el.Text(subHead).TextSize(12).TextColor(theme.Muted),
				el.Text(mainHead).TextSize(20).Bold().TextColor(theme.Text))),
		el.Div().Gap(6).Child(el.Text(desc).TextSize(13).TextColor(theme.Text),
			el.Text(next).TextSize(12).TextColor(theme.Muted)),
		el.Div().Row().P(14).Rounded(theme.RadiusMd).Bg(theme.Subtle).Justify(el.SpaceBetween).Child(
			metric(label, equity), metric("当前持仓", position), metric("最后决策", last)),
		el.Div().Row().Gap(8).Items(el.Center).Child(
			el.Div().Grow().Items(el.Stretch).Child(kit.Button("查看留存数据", func() { p.archiveOpen = s.SessionOpen; p.loadSelectedKLine() }).Variant(kit.ButtonSecondary).Size(36).Render(cx)),
			kit.Button(otherLabel, func() { p.switchMarket(otherMarket) }).Variant(kit.ButtonGhost).Size(36).Render(cx),
		),
	)
	return el.Div().Absolute().Left(0).Top(0).WFull().HFull().Bg(color.NRGBA{R: 12, G: 12, B: 14, A: 196}).Items(el.Center).Justify(el.Center).OnClick(func() {}).Child(card)
}

func (p *LiveTradePage) renderMarketSwitchPill() el.Element {
	mkPill := func(code, label string) el.Element {
		active := p.snap.MarketPref == code
		bg := theme.Bg
		fg := theme.Muted
		if active {
			bg = theme.Primary
			fg = theme.RGB(0xFFFFFF)
		}
		pill := el.Div().Px(8).Py(2).Rounded(theme.RadiusSm).Bg(bg).Focusable(false).OnClick(func() {
			p.switchMarket(code)
		}).Child(el.Text(label).TextSize(11).Bold().MaxLines(1).NoShrink().TextColor(fg))
		if !active {
			pill.Hover(func(st *el.Style) { st.Bg(theme.Highlight) })
		}
		return pill
	}
	return el.Div().Row().Items(el.Center).Gap(2).P(2).Rounded(theme.RadiusMd).Bg(theme.Subtle).Border(1, theme.Border).NoShrink().Child(
		mkPill(config.LiveMarketAuto, "自动"),
		mkPill(config.LiveMarketHK, "港股"),
		mkPill(config.LiveMarketUS, "美股"),
	)
}

func (p *LiveTradePage) renderTopBar(cx *el.Context) el.Element {
	cfg := p.cfgMgr.Get()
	cs := p.currSym()
	title := fmt.Sprintf("AI %s直播间", p.marketTitle())
	if p.snap.MarketClosed {
		closedNote := fmt.Sprintf("休市中 · 下次开盘 %s", p.snap.SessionOpen.Local().Format("01-02 15:04"))
		if p.snap.MarketPref == config.LiveMarketAuto {
			closedNote = "自动切换 · " + closedNote
		}
		if p.snap.SessionPhase == "lunch_break" {
			closedNote = "港股午休 (12:00-13:00 HKT) · 13:00 自动恢复"
		}
		bar := el.Div().Row().Items(el.Center).Gap(10).Child(
			el.Text(title).TextSize(16).Bold().MaxLines(1).NoShrink().TextColor(theme.Text),
			p.renderMarketSwitchPill(),
			el.Text(closedNote).TextSize(12).MaxLines(1).TextColor(theme.Muted), el.Div().Grow())
		if p.openSettings != nil && !cfg.IsLongbridgeConfigured() {
			bar.Child(kit.Button("配置长桥", func() { p.openSettings("livetrade") }).Variant(kit.ButtonGhost).Size(28).Render(cx))
		}
		if p.openSettings != nil && !cfg.IsAIConfigured() {
			bar.Child(kit.Button("配置 AI", func() { p.openSettings("ai") }).Variant(kit.ButtonGhost).Size(28).Render(cx))
		}
		if p.snap.AutoRunning {
			bar.Child(kit.Button("取消开盘自动", p.toggleAuto).Variant(kit.ButtonSecondary).Size(28).Render(cx))
		} else {
			bar.Child(kit.Button("预约开盘自动", p.toggleAuto).Variant(kit.ButtonPrimary).Size(28).Render(cx))
		}
		return bar.Child(kit.Button("打烊详情", func() { p.archiveOpen = time.Time{} }).Variant(kit.ButtonSecondary).Size(28).Render(cx))
	}
	dotCol := theme.Muted
	meta := "长桥未连接 · " + cfg.FastModel
	if p.snap.FeedStatus.Connected {
		dotCol = theme.Success
		meta = fmt.Sprintf("长桥实时 (%d只) · %s", p.snap.FeedStatus.Subscribed, cfg.FastModel)
	}
	if !p.snap.SessionClose.IsZero() {
		if toClose := time.Until(p.snap.SessionClose); toClose > 0 {
			meta += fmt.Sprintf(" · 距收盘 %02d:%02d", int(toClose.Hours()), int(toClose.Minutes())%60)
		}
	}
	if p.snap.AutoRunning && !p.snap.NextRunAt.IsZero() {
		rem := time.Until(p.snap.NextRunAt)
		if rem < 0 {
			rem = 0
		}
		meta += fmt.Sprintf(" · 下轮 %02d:%02d", int(rem.Minutes()), int(rem.Seconds())%60)
	}

	modeBadgeLabel := fmt.Sprintf("本地模拟 %s%.0f", cs, cfg.InitialCashFor(p.snap.Market))
	modeBadgeCol := theme.Muted
	if cfg.IsLongbridgeExecution() {
		modeBadgeLabel = fmt.Sprintf("长桥下单 · 上限 %s%.0f", cs, cfg.BudgetFor(p.snap.Market))
		modeBadgeCol = theme.PrimaryText
	}
	modeBadge := el.Div().Px(8).Py(2).Rounded(theme.RadiusSm).Bg(theme.Subtle).Border(1, theme.Border).Focusable(false).Child(
		el.Text(modeBadgeLabel).TextSize(11).Mono().Bold().MaxLines(1).NoShrink().TextColor(modeBadgeCol),
	)
	if p.openSettings != nil {
		modeBadge.OnClick(func() { p.openSettings("livetrade") })
	}

	left := el.Div().Grow().MinW(el.Dp(0)).Row().Items(el.Center).Gap(8).Child(
		el.Div().W(el.Dp(8)).H(el.Dp(8)).Rounded(theme.RadiusFull).Bg(dotCol).NoShrink(),
		el.Text(title).TextSize(15).Bold().MaxLines(1).NoShrink().TextColor(theme.Text),
		p.renderMarketSwitchPill(),
		modeBadge,
		el.Text(meta).TextSize(11).MaxLines(1).TextColor(theme.Muted),
	)
	if p.snap.CircuitBreakerActive {
		left.Child(el.Div().Px(8).Py(2).Rounded(theme.RadiusSm).Bg(theme.Subtle).Border(1, theme.Warning).NoShrink().Child(
			el.Text(fmt.Sprintf("日内熔断 -%.1f%% · 禁开新仓", p.snap.DailyDrawdownPct)).TextSize(11).Bold().MaxLines(1).NoShrink().TextColor(theme.Warning),
		))
	}

	autoLabel := fmt.Sprintf("启动 %dm 自动", max(cfg.LiveIntervalMinutes, 1))
	autoVariant := kit.ButtonPrimary
	if p.snap.AutoRunning {
		autoLabel = "暂停自动"
		autoVariant = kit.ButtonSecondary
	}
	resetLabel := "重置"
	resetVariant := kit.ButtonGhost
	if !p.confirmResetUntil.IsZero() && time.Now().Before(p.confirmResetUntil) {
		resetLabel = "确认重置"
		resetVariant = kit.ButtonSecondary
	}

	right := el.Div().Row().Items(el.Center).Gap(6).NoShrink()
	if p.openSettings != nil && !cfg.IsLongbridgeConfigured() {
		right.Child(kit.Button("配置长桥", func() { p.openSettings("livetrade") }).Variant(kit.ButtonSecondary).Size(28).Render(cx))
	} else {
		right.Child(kit.Button("连接长桥", p.connectFeed).Loading(p.connecting).Variant(kit.ButtonSecondary).Size(28).Render(cx))
	}
	if p.openSettings != nil && !cfg.IsAIConfigured() {
		right.Child(kit.Button("配置 AI", func() { p.openSettings("ai") }).Variant(kit.ButtonGhost).Size(28).Render(cx))
	}
	right.Child(
		kit.Button(autoLabel, p.toggleAuto).Variant(autoVariant).Size(28).Render(cx),
		kit.Button("立即决策", p.runDecisionNow).Loading(p.snap.Deciding).Variant(kit.ButtonSecondary).Size(28).Render(cx),
		kit.Button(resetLabel, p.resetLedger).Variant(resetVariant).Size(28).Render(cx),
	)

	return el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Child(left, right)
}

func (p *LiveTradePage) renderSummaryStrip(mc ui.MarketColors) el.Element {
	cs := p.currSym()
	bench := p.benchLabel()
	retCol := mc.DeltaColor(p.snap.TotalReturnPct)
	alphaCol := mc.DeltaColor(p.snap.AlphaPct)

	// Card 1: Equity & Cash (in Longbridge mode, shows real broker account balance + AI buying-power cap pool)
	privacy := p.cfgMgr.Get().PrivacyMode
	card1Title := fmt.Sprintf("总净值 (%s)", p.snap.Currency)
	card1Main := cs + p.snap.TotalEquity.StringFixed(2)
	card1Foot := fmt.Sprintf("现金 %s%s · 持仓 %s%s · 仓位 %.0f%%",
		cs, p.snap.Cash.StringFixed(2), cs, p.snap.MarketValue.StringFixed(2), p.snap.PositionWeightPct)
	if p.snap.ExecutionMode == config.LiveModeLongbridge {
		if p.snap.BrokerInfo.Connected && p.snap.BrokerInfo.AvailableCash.IsPositive() {
			card1Title = fmt.Sprintf("长桥账户可用 (%s)", p.snap.Currency)
			card1Main = formatGroupedMoney(cs, p.snap.BrokerInfo.AvailableCash)
			card1Foot = fmt.Sprintf("购买力池 %s%s / 上限 %s%s · AI持仓 %s%s",
				cs, p.snap.BudgetRemainingUSD.StringFixed(2),
				cs, p.snap.BudgetCapUSD.StringFixed(0),
				cs, p.snap.MarketValue.StringFixed(2))
		} else {
			card1Title = fmt.Sprintf("长桥购买力池（上限 %s%s）", cs, p.snap.BudgetCapUSD.StringFixed(0))
			card1Main = cs + p.snap.BudgetRemainingUSD.StringFixed(2)
			card1Foot = fmt.Sprintf("AI持仓 %s%s · 连接长桥后同步真实账户余额", cs, p.snap.MarketValue.StringFixed(2))
		}
	}
	if privacy {
		card1Main = cs + "****"
	}
	card1 := el.Div().Grow().MinW(el.Dp(0)).Px(12).Py(9).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Gap(3).Items(el.Stretch).Child(
		el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Gap(6).Child(
			el.Text(card1Title).TextSize(11).MaxLines(1).TextColor(theme.Muted),
			el.Text(fmt.Sprintf("%s (%+.2f%%)", signedMoney(cs, p.snap.TotalPnL.StringFixed(2)), p.snap.TotalReturnPct)).TextSize(11).Mono().Bold().MaxLines(1).NoShrink().TextColor(retCol),
		),
		el.Text(card1Main).TextSize(21).Mono().Bold().MaxLines(1).TextColor(theme.Text),
		el.Text(card1Foot).TextSize(10).Mono().MaxLines(1).TextColor(theme.Muted),
	)

	// Card 2: Mini Equity vs Benchmark
	benchStr := bench + " --"
	benchCol := theme.Muted
	if bq, ok := p.snap.Quotes[p.snap.BenchmarkSymbol]; ok && bq.Last.IsPositive() {
		chg := bq.ChangePct()
		benchStr = fmt.Sprintf("%s %s%s %+.2f%%", bench, cs, bq.Last.StringFixed(2), chg)
		benchCol = mc.DeltaColor(chg)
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
			el.Text(fmt.Sprintf("相对 %s  %+.2f%%", bench, p.snap.AlphaPct)).TextSize(11).Bold().TextColor(alphaCol),
			el.Text(benchStr).TextSize(11).Mono().TextColor(benchCol),
		),
		el.Div().H(el.Dp(48)).Items(el.Stretch).Child(chart.MiniEquityCurve(eqPts, retCol)),
	)

	// Card 3: Stats & Stance
	statsMeta := fmt.Sprintf("胜率 %.0f%% · 回撤 %.2f%% · 费 %s%s", p.snap.WinRatePct, p.snap.MaxDrawdownPct, cs, p.snap.TotalFeesUSD.StringFixed(2))
	statsCol := theme.Text
	if p.snap.CircuitBreakerActive {
		statsMeta = fmt.Sprintf("日内回撤 %.2f%% (已熔断) · 胜率 %.0f%%", p.snap.DailyDrawdownPct, p.snap.WinRatePct)
		statsCol = theme.Warning
	}
	card3 := el.Div().Grow().MinW(el.Dp(0)).Px(14).Py(10).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Gap(4).Items(el.Stretch).Child(
		el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Gap(6).Child(
			el.Text("实盘统计").TextSize(11).MaxLines(1).NoShrink().TextColor(theme.Muted),
			el.Text(statsMeta).TextSize(11).Mono().MaxLines(1).TextColor(statsCol),
		),
		el.Text(p.snap.LatestStance).TextSize(12).MaxLines(2).TextColor(theme.Text),
	)

	return el.Div().H(el.Dp(84)).Row().Gap(10).Items(el.Stretch).Child(card1, card2, card3)
}

func (p *LiveTradePage) renderChartCard(cx *el.Context, mc ui.MarketColors) el.Element {
	cs := p.currSym()
	qbAmt, qbLabel := p.quickBuySpec()
	// Row 1: Selected symbol live quote readout + add-symbol input + chart view toggle + zoom button
	selCode := market.DisplayCode(p.selectedSymbol)
	tickerHeader := el.Div().Grow().MinW(el.Dp(0)).Row().Items(el.Center).Gap(6).Child(
		el.Text(selCode).TextSize(14).Bold().Mono().MaxLines(1).NoShrink().TextColor(theme.Text),
	)
	if selName := p.symName(p.selectedSymbol); selName != "" {
		tickerHeader.Child(
			el.Text(selName).TextSize(13).Bold().MaxLines(1).TextColor(theme.Muted),
		)
	}
	if sq, ok := p.snap.Quotes[p.selectedSymbol]; ok && sq.Last.IsPositive() {
		chg := sq.ChangePct()
		col := mc.DeltaColor(chg)
		tickerHeader.Child(
			el.Text(cs+sq.Last.StringFixed(2)).TextSize(13).Bold().Mono().MaxLines(1).NoShrink().TextColor(col),
			el.Text(fmt.Sprintf("%+.2f%%", chg)).TextSize(11).Mono().MaxLines(1).NoShrink().TextColor(col),
		)
		if p.expandedPane == "chart" && sq.Bid1.IsPositive() && sq.Ask1.IsPositive() {
			tickerHeader.Child(
				el.Text(fmt.Sprintf("Bid %s / Ask %s", sq.Bid1.StringFixed(2), sq.Ask1.StringFixed(2))).
					TextSize(11).Mono().MaxLines(1).NoShrink().TextColor(theme.Muted),
			)
		}
	}

	controls := el.Div().Row().Items(el.Center).Gap(5).NoShrink()
	if !p.snap.MarketClosed {
		controls.Child(
			kit.Button(qbLabel, func() { p.quickBuy(p.selectedSymbol, qbAmt) }).Variant(kit.ButtonSecondary).Size(26).Render(cx),
			el.Div().W(el.Dp(96)).Child(p.addSymInput.Render(cx)),
		)
	}
	if p.onOpenKLine != nil && p.selectedSymbol != "" {
		selSym := p.selectedSymbol
		selName := p.symName(selSym)
		controls.Child(
			el.Div().W(el.Dp(26)).H(el.Dp(26)).Rounded(theme.RadiusMd).Bg(theme.Subtle).Border(1, theme.Border).
				NoShrink().Focusable(false).Items(el.Center).Justify(el.Center).
				Hover(func(st *el.Style) { st.Bg(theme.Highlight) }).
				OnClick(func() { p.onOpenKLine(selSym, selName) }).
				Child(kit.Icon(kit.IconExternalLink).Size(14).Color(theme.Muted).Render(cx)),
		)
	}
	controls.Child(p.chartToggle.Render(cx), p.renderZoomButton(cx, "chart"))

	headerRow := el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Gap(8).Child(tickerHeader, controls)

	// Row 2: Clean wrapping watchlist + held positions pill strip (zero scrollbar overlap)
	heldMap := make(map[string]bool, len(p.snap.Positions))
	for _, pos := range p.snap.Positions {
		heldMap[pos.Symbol] = true
	}
	chipSymbols := make([]string, 0, len(p.snap.Watchlist)+len(p.snap.Positions))
	seen := make(map[string]bool)
	for _, sym := range p.snap.Watchlist {
		if !seen[sym] {
			seen[sym] = true
			chipSymbols = append(chipSymbols, sym)
		}
	}
	for _, pos := range p.snap.Positions {
		if !seen[pos.Symbol] {
			seen[pos.Symbol] = true
			chipSymbols = append(chipSymbols, pos.Symbol)
		}
	}

	pills := el.Div().MaxH(el.Dp(54)).ScrollY().Row().Wrap().Items(el.Center).Gap(5)
	for _, sym := range chipSymbols {
		canon := sym
		code := market.DisplayCode(canon)
		q, hasQ := p.snap.Quotes[canon]
		selected := canon == p.selectedSymbol

		bg := theme.Subtle
		codeCol := theme.Text
		pctCol := theme.Muted
		if selected {
			bg = theme.Primary
			codeCol = theme.RGB(0xFFFFFF)
			pctCol = theme.RGB(0xFFFFFF)
		} else if hasQ && q.Last.IsPositive() {
			pctCol = mc.DeltaColor(q.ChangePct())
		}

		chip := el.Div().Px(7).Py(3).Rounded(theme.RadiusMd).Bg(bg).Focusable(false).NoShrink().Row().Items(el.Center).Gap(4).OnClick(func() {
			p.selectSymbol(canon)
		})
		if heldMap[canon] {
			dotCol := theme.Success
			if selected {
				dotCol = theme.RGB(0xFFFFFF)
			}
			chip.Child(el.Div().W(el.Dp(5)).H(el.Dp(5)).Rounded(theme.RadiusFull).Bg(dotCol))
		}
		chip.Child(el.Text(code).TextSize(11).Mono().Bold().MaxLines(1).NoShrink().TextColor(codeCol))
		if short := livetrade.ShortSymbolName(canon); short != "" && p.isHK() {
			nameCol := theme.Muted
			if selected {
				nameCol = theme.RGB(0xFFFFFF)
			}
			chip.Child(el.Text(short).TextSize(10).MaxLines(1).NoShrink().TextColor(nameCol))
		}
		if hasQ && q.Last.IsPositive() {
			chip.Child(el.Text(fmt.Sprintf("%+.1f%%", q.ChangePct())).TextSize(10).Mono().MaxLines(1).NoShrink().TextColor(pctCol))
		}
		pills.Child(chip)
	}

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
				el.Text(fmt.Sprintf("运行至少 2 轮 AI 决策后显示「账户净值 vs %s 基准」对比曲线", p.benchLabel())).TextSize(12).TextColor(theme.Muted),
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
			hint := fmt.Sprintf("点击右上角「连接长桥」后自动订阅%s实时行情与 5m K 线", p.marketTitle())
			if p.snap.MarketClosed {
				hint = fmt.Sprintf("当前为%s休市留存模式，点击上方其他标的查看历史 5m K 线", p.marketTitle())
			}
			body = el.Div().Grow().Items(el.Center).Justify(el.Center).Gap(6).Child(
				el.Text("K 线提示："+p.chartErr).TextSize(12).TextColor(theme.Muted),
				el.Text(hint).TextSize(11).TextColor(theme.Muted),
			)
		} else {
			body = el.Div().Grow().MinH(el.Dp(0)).Items(el.Stretch).Child(p.chartView.Render(cx))
		}
	}

	return el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).P(10).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Gap(6).Items(el.Stretch).Child(
		headerRow,
		pills,
		body,
	)
}

func (p *LiveTradePage) renderLedgerCard(cx *el.Context, mc ui.MarketColors, leftW, vpH float32) el.Element {
	cs := p.currSym()
	bench := p.benchLabel()
	qbAmt, qbLabel := p.quickBuySpec()
	compact := p.expandedPane != "ledger" && leftW < 840

	rightCtrl := el.Div().Row().Items(el.Center).Gap(6).NoShrink()
	if p.ledgerTab == "discover" && !compact {
		rightCtrl.Child(
			kit.Button("舆情选股", p.runSentimentScan).Loading(p.sentimentScanning).Variant(kit.ButtonSecondary).Size(24).Render(cx),
			kit.Button("行情扫描", p.runDiscover).Loading(p.discovering).Variant(kit.ButtonGhost).Size(24).Render(cx),
		)
	}
	rightCtrl.Child(p.ledgerToggle.Render(cx), p.renderZoomButton(cx, "ledger"))
	ledgerTitle := fmt.Sprintf("模拟账本 (%s)", p.snap.Currency)
	if p.snap.ExecutionMode == config.LiveModeLongbridge {
		ledgerTitle = fmt.Sprintf("长桥限额账本 (%s)", p.snap.Currency)
	}
	if !compact {
		ledgerTitle += " · SQLite"
	}
	header := el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Gap(8).Child(
		el.Text(ledgerTitle).TextSize(13).Bold().MaxLines(1).NoShrink().TextColor(theme.Text),
		rightCtrl,
	)

	var content el.Element
	if p.ledgerTab == "discover" {
		actW := el.Dp(72)
		if !p.snap.MarketClosed {
			actW = el.Dp(152)
		}
		list := el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).ScrollY().Pr(10).Gap(5).Items(el.Stretch)
		if compact {
			subBar := el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Gap(8).Child(
				el.Div().Row().Items(el.Center).Gap(6).NoShrink().Child(
					kit.Button("舆情选股", p.runSentimentScan).Loading(p.sentimentScanning).Variant(kit.ButtonSecondary).Size(22).Render(cx),
					kit.Button("行情扫描", p.runDiscover).Loading(p.discovering).Variant(kit.ButtonGhost).Size(22).Render(cx),
				),
			)
			if p.snap.Sentiment.Summary != "" {
				subBar.Child(el.Text("主线："+p.snap.Sentiment.Summary).TextSize(10).MaxLines(1).Grow().MinW(el.Dp(0)).TextColor(theme.Muted))
			} else {
				subBar.Child(el.Text("点击右上角图标可全屏查看完整逻辑").TextSize(10).MaxLines(1).TextColor(theme.Muted))
			}
			list.Child(subBar)
		} else if p.snap.Sentiment.Summary != "" {
			list.Child(el.Div().Px(10).Py(6).Rounded(theme.RadiusMd).Bg(theme.Bg).Border(1, theme.Border).Row().Items(el.Center).Gap(8).Child(
				el.Text("舆情主线").TextSize(10).Bold().MaxLines(1).NoShrink().TextColor(theme.PrimaryText),
				el.Text(p.snap.Sentiment.Summary).TextSize(11).MaxLines(1).Grow().MinW(el.Dp(0)).TextColor(theme.Text),
			))
		}
		if len(p.snap.Discoveries) == 0 {
			msg := fmt.Sprintf("点击「舆情选股」从 7x24 快讯自动提炼催化并选股，或点击「行情扫描」筛选强势%s", p.marketTitle())
			if p.discovering || p.sentimentScanning {
				msg = fmt.Sprintf("正在扫描 7x24 舆情快讯与%s行情…", p.marketTitle())
			}
			list.Child(el.Div().Py(20).Items(el.Center).Child(
				el.Text(msg).TextSize(12).TextColor(theme.Muted),
			))
		} else {
			// Responsive fixed-width tabular header row
			hdrRow := el.Div().Px(10).Py(3).Row().Items(el.Center).Gap(8).Child(
				el.Div().W(el.Dp(72)).NoShrink().Child(el.Text("代码").TextSize(10).MaxLines(1).TextColor(theme.Muted)),
			)
			if compact {
				hdrRow.Child(el.Div().Grow().MinW(el.Dp(64)).Child(el.Text("名称").TextSize(10).MaxLines(1).TextColor(theme.Muted)))
			} else {
				hdrRow.Child(el.Div().W(el.Dp(96)).NoShrink().Child(el.Text("名称").TextSize(10).MaxLines(1).TextColor(theme.Muted)))
			}
			hdrRow.Child(
				el.Div().W(el.Dp(62)).NoShrink().Items(el.Center).Child(el.Text("标签").TextSize(10).MaxLines(1).TextColor(theme.Muted)),
				el.Div().W(el.Dp(78)).NoShrink().Row().Justify(el.End).Child(el.Text("现价").TextSize(10).MaxLines(1).TextColor(theme.Muted)),
				el.Div().W(el.Dp(60)).NoShrink().Row().Justify(el.End).Child(el.Text("涨跌幅").TextSize(10).MaxLines(1).TextColor(theme.Muted)),
				el.Div().W(el.Dp(64)).NoShrink().Row().Justify(el.End).Child(el.Text("相对"+bench).TextSize(10).MaxLines(1).TextColor(theme.Muted)),
			)
			if !compact {
				hdrRow.Child(el.Div().Grow().MinW(el.Dp(0)).Child(el.Text("入选逻辑").TextSize(10).MaxLines(1).TextColor(theme.Muted)))
			}
			hdrRow.Child(el.Div().W(actW).NoShrink().Items(el.Center).Child(el.Text("操作").TextSize(10).MaxLines(1).TextColor(theme.Muted)))
			list.Child(hdrRow)

			accentBorder := color.NRGBA{R: theme.Primary.R, G: theme.Primary.G, B: theme.Primary.B, A: 0x66}
			accentHover := color.NRGBA{R: theme.Primary.R, G: theme.Primary.G, B: theme.Primary.B, A: 0x52}
			for _, d := range p.snap.Discoveries {
				item := d
				chgCol := mc.DeltaColor(item.ChangePct)
				relCol := mc.DeltaColor(item.RelVsQQQ)
				itemName := item.Name
				if itemName == "" {
					itemName = p.symName(item.Symbol)
				}
				if itemName == "" {
					itemName = "—"
				}
				actions := el.Div().W(actW).NoShrink().Row().Items(el.Center).Justify(el.Center).Gap(6)
				if !item.InWatchlist {
					actions.Child(
						el.Div().W(el.Dp(72)).H(el.Dp(24)).Rounded(theme.RadiusMd).Bg(theme.Highlight).Border(1, accentBorder).
							Focusable(false).Row().Items(el.Center).Justify(el.Center).Gap(3).
							Hover(func(st *el.Style) { st.Bg(accentHover) }).
							OnClick(func() { p.addSymbol(item.Symbol) }).Child(
							kit.Icon(kit.IconPlus).Size(12).Color(theme.PrimaryText).Render(cx),
							el.Text("观察").TextSize(11).Bold().MaxLines(1).NoShrink().TextColor(theme.PrimaryText),
						),
					)
				} else {
					actions.Child(
						el.Div().W(el.Dp(72)).H(el.Dp(24)).Rounded(theme.RadiusMd).Bg(theme.Surface).Border(1, theme.Border).
							Row().Items(el.Center).Justify(el.Center).Gap(3).Child(
							kit.Icon(kit.IconDone).Size(11).Color(theme.Muted).Render(cx),
							el.Text("已观察").TextSize(11).MaxLines(1).NoShrink().TextColor(theme.Muted),
						),
					)
				}
				if !p.snap.MarketClosed {
					actions.Child(
						el.Div().W(el.Dp(74)).H(el.Dp(24)).Rounded(theme.RadiusMd).Bg(theme.Surface).Border(1, theme.Outline).
							Focusable(false).Row().Items(el.Center).Justify(el.Center).
							Hover(func(st *el.Style) { st.Bg(theme.Highlight) }).
							OnClick(func() { p.quickBuy(item.Symbol, qbAmt) }).Child(
							el.Text(qbLabel).TextSize(11).Bold().MaxLines(1).NoShrink().TextColor(theme.Text),
						),
					)
				}
				rowEl := el.Div().Px(10).Py(6).Rounded(theme.RadiusMd).Bg(theme.Subtle).Focusable(false).Row().Items(el.Center).Gap(8).
					Hover(func(st *el.Style) { st.Bg(theme.SubtleHover) }).
					OnClick(func() {
						p.selectSymbol(item.Symbol)
					}).Child(
					el.Div().W(el.Dp(72)).NoShrink().Child(
						el.Text(market.DisplayCode(item.Symbol)).TextSize(12).Bold().Mono().MaxLines(1).TextColor(theme.Text),
					),
				)
				if compact {
					rowEl.Child(el.Div().Grow().MinW(el.Dp(64)).Child(
						el.Text(itemName).TextSize(12).Bold().MaxLines(1).TextColor(theme.Text),
					))
				} else {
					rowEl.Child(el.Div().W(el.Dp(96)).NoShrink().Child(
						el.Text(itemName).TextSize(12).Bold().MaxLines(1).TextColor(theme.Text),
					))
				}
				rowEl.Child(
					el.Div().W(el.Dp(62)).NoShrink().Items(el.Center).Child(
						el.Div().Px(6).Py(2).Rounded(theme.RadiusSm).Bg(theme.Surface).Border(1, theme.Border).Child(
							el.Text(item.Tag).TextSize(10).MaxLines(1).TextColor(theme.PrimaryText),
						),
					),
					el.Div().W(el.Dp(78)).NoShrink().Row().Justify(el.End).Child(
						el.Text(cs+item.Last.StringFixed(2)).TextSize(11).Mono().MaxLines(1).TextColor(theme.Text),
					),
					el.Div().W(el.Dp(60)).NoShrink().Row().Justify(el.End).Child(
						el.Text(fmt.Sprintf("%+.2f%%", item.ChangePct)).TextSize(11).Mono().Bold().MaxLines(1).TextColor(chgCol),
					),
					el.Div().W(el.Dp(64)).NoShrink().Row().Justify(el.End).Child(
						el.Text(fmt.Sprintf("%+.2f%%", item.RelVsQQQ)).TextSize(11).Mono().MaxLines(1).TextColor(relCol),
					),
				)
				if !compact {
					rowEl.Child(el.Div().Grow().MinW(el.Dp(0)).Child(
						el.Text(item.Reason).TextSize(10).MaxLines(1).TextColor(theme.Muted),
					))
				}
				rowEl.Child(actions)
				list.Child(rowEl)
			}
		}
		content = list
	} else if p.ledgerTab == "positions" {
		slices := make([]chart.DonutSlice, 0, len(p.snap.Positions)+1)
		rows := el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).ScrollY().Pr(10).Gap(5).Items(el.Stretch)

		for i, pos := range p.snap.Positions {
			posCopy := pos
			col := allocationPalette[i%len(allocationPalette)]
			mvF, _ := posCopy.MarketValue.Float64()
			slices = append(slices, chart.DonutSlice{
				Label: market.DisplayCode(posCopy.Symbol),
				Value: mvF,
				Color: col,
			})
			pnlCol := mc.DeltaColor(posCopy.UnrealizedPct)
			sharesTxt := posCopy.Shares.StringFixed(4)
			if p.isHK() {
				sharesTxt = posCopy.Shares.StringFixed(0)
			}
			posName := p.symName(posCopy.Symbol)
			if posName == "" {
				posName = "—"
			}
			detailMeta := sharesTxt + "股 @ " + cs + posCopy.AvgCost.StringFixed(2)
			if posCopy.Stale {
				detailMeta += " · 过期"
			}
			row := el.Div().Px(10).Py(7).Rounded(theme.RadiusMd).Bg(theme.Subtle).Focusable(false).Row().Items(el.Center).Gap(8).OnClick(func() {
				p.selectSymbol(posCopy.Symbol)
			}).Child(
				el.Div().W(el.Dp(82)).NoShrink().Row().Items(el.Center).Gap(6).Child(
					el.Div().W(el.Dp(7)).H(el.Dp(7)).Rounded(theme.RadiusFull).Bg(col).NoShrink(),
					el.Text(market.DisplayCode(posCopy.Symbol)).TextSize(12).Bold().Mono().MaxLines(1).TextColor(theme.Text),
				),
				el.Div().W(el.Dp(82)).NoShrink().Child(
					el.Text(posName).TextSize(12).Bold().MaxLines(1).TextColor(theme.Text),
				),
				el.Div().Grow().MinW(el.Dp(0)).Child(
					el.Text(detailMeta).TextSize(11).Mono().MaxLines(1).TextColor(theme.Muted),
				),
				el.Div().W(el.Dp(88)).NoShrink().Row().Justify(el.End).Child(
					el.Text(cs+posCopy.MarketValue.StringFixed(2)).TextSize(12).Mono().Bold().MaxLines(1).TextColor(theme.Text),
				),
				el.Div().W(el.Dp(58)).NoShrink().Row().Justify(el.End).Child(
					el.Text(fmt.Sprintf("%+.2f%%", posCopy.UnrealizedPct)).TextSize(11).Mono().Bold().MaxLines(1).TextColor(pnlCol),
				),
			)
			if !p.snap.MarketClosed {
				row.Child(el.Div().W(el.Dp(48)).NoShrink().Row().Justify(el.End).Child(
					kit.Button("平仓", func() { p.flattenPosition(posCopy.Symbol) }).Variant(kit.ButtonGhost).Size(22).Render(cx),
				))
			}
			rows.Child(row)
		}
		cashVal := p.snap.Cash
		cashLabel := "可用现金"
		if p.snap.ExecutionMode == config.LiveModeLongbridge {
			cashVal = p.snap.BudgetRemainingUSD
			cashLabel = fmt.Sprintf("购买力池剩余 (上限 %s%s)", cs, p.snap.BudgetCapUSD.StringFixed(0))
		}
		cashF, _ := cashVal.Float64()
		cashCol := theme.RGB(0x94A3B8)
		slices = append(slices, chart.DonutSlice{Label: "可用", Value: cashF, Color: cashCol})
		cashRow := el.Div().Px(10).Py(7).Rounded(theme.RadiusMd).Bg(theme.Subtle).Row().Items(el.Center).Gap(8).Child(
			el.Div().Grow().MinW(el.Dp(0)).Row().Items(el.Center).Gap(6).Child(
				el.Div().W(el.Dp(7)).H(el.Dp(7)).Rounded(theme.RadiusFull).Bg(cashCol).NoShrink(),
				el.Text(cashLabel).TextSize(12).Bold().MaxLines(1).TextColor(theme.Text),
			),
			el.Div().W(el.Dp(88)).NoShrink().Row().Justify(el.End).Child(
				el.Text(cs+cashVal.StringFixed(2)).TextSize(12).Mono().MaxLines(1).TextColor(theme.Muted),
			),
			el.Div().W(el.Dp(58)).NoShrink().Row().Justify(el.End).Child(
				el.Text(fmt.Sprintf("%.0f%%", 100-p.snap.PositionWeightPct)).TextSize(11).Mono().MaxLines(1).TextColor(theme.Muted),
			),
		)
		if !p.snap.MarketClosed {
			cashRow.Child(el.Div().W(el.Dp(48)).NoShrink())
		}
		rows.Child(cashRow)

		donutSize := el.Dp(104)
		if p.expandedPane == "ledger" {
			donutSize = el.Dp(180)
		} else if compact {
			donutSize = el.Dp(92)
		}
		donut := el.Div().W(donutSize).H(donutSize).NoShrink().Child(
			chart.DonutChart(slices, fmt.Sprintf("%.0f%%", p.snap.PositionWeightPct), fmt.Sprintf("持仓 %d 只", len(p.snap.Positions))),
		)
		content = el.Div().Grow().MinH(el.Dp(0)).Row().Gap(12).Items(el.Center).Child(rows, donut)
	} else {
		list := el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).ScrollY().Pr(10).Gap(5).Items(el.Stretch)
		if len(p.snap.Trades) == 0 {
			list.Child(el.Div().Py(24).Items(el.Center).Child(
				el.Text("暂无成交记录，点击任意成交可追溯当时的行情快照与 AI 决策").TextSize(12).TextColor(theme.Muted),
			))
		} else {
			nameColW := el.Dp(92)
			if compact {
				nameColW = el.Dp(74)
			}
			list.Child(el.Div().Px(10).Py(3).Row().Items(el.Center).Gap(8).Child(
				el.Div().W(el.Dp(78)).NoShrink().Child(el.Text("成交时间").TextSize(10).MaxLines(1).TextColor(theme.Muted)),
				el.Div().W(el.Dp(34)).NoShrink().Child(el.Text("方向").TextSize(10).MaxLines(1).TextColor(theme.Muted)),
				el.Div().W(el.Dp(70)).NoShrink().Child(el.Text("代码").TextSize(10).MaxLines(1).TextColor(theme.Muted)),
				el.Div().W(nameColW).NoShrink().Child(el.Text("名称").TextSize(10).MaxLines(1).TextColor(theme.Muted)),
				el.Div().Grow().MinW(el.Dp(0)).Child(el.Text("成交明细").TextSize(10).MaxLines(1).TextColor(theme.Muted)),
				el.Div().W(el.Dp(78)).NoShrink().Row().Justify(el.End).Child(el.Text("实现盈亏").TextSize(10).MaxLines(1).TextColor(theme.Muted)),
				el.Div().W(el.Dp(76)).NoShrink().Row().Justify(el.End).Child(el.Text("决策溯源").TextSize(10).MaxLines(1).TextColor(theme.Muted)),
			))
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
				shPlaces := int32(4)
				if p.isHK() {
					shPlaces = 0
				}
				trName := p.symName(tCopy.Symbol)
				if trName == "" {
					trName = "—"
				}
				rpnlTxt := "—"
				rpnlCol := theme.Muted
				if tCopy.Side == "SELL" {
					rpnl, _ := decimal.NewFromString(tCopy.RealizedPnL)
					rpnlF, _ := rpnl.Float64()
					rpnlTxt = signedMoney(cs, rpnl.StringFixed(2))
					rpnlCol = mc.DeltaColor(rpnlF)
				}
				list.Child(el.Div().Px(10).Py(7).Rounded(theme.RadiusMd).Bg(bg).Focusable(false).Row().Items(el.Center).Gap(8).
					Hover(func(st *el.Style) { st.Bg(theme.SubtleHover) }).
					OnClick(func() {
						p.inspectTrade(tCopy.ID)
					}).Child(
					el.Div().W(el.Dp(78)).NoShrink().Child(
						el.Text(tCopy.ExecutedAt.Local().Format("01-02 15:04")).TextSize(11).Mono().MaxLines(1).TextColor(theme.Muted),
					),
					el.Div().W(el.Dp(34)).NoShrink().Child(
						el.Text(tCopy.Side).TextSize(11).Bold().MaxLines(1).TextColor(sideCol),
					),
					el.Div().W(el.Dp(70)).NoShrink().Child(
						el.Text(market.DisplayCode(tCopy.Symbol)).TextSize(12).Bold().Mono().MaxLines(1).TextColor(theme.Text),
					),
					el.Div().W(nameColW).NoShrink().Child(
						el.Text(trName).TextSize(12).Bold().MaxLines(1).TextColor(theme.Text),
					),
					el.Div().Grow().MinW(el.Dp(0)).Child(
						el.Text(fmt.Sprintf("%s 股 @ %s%s", formatLiveDecimal(tCopy.Shares, shPlaces), cs, formatLiveDecimal(tCopy.FillPrice, 2))).TextSize(11).Mono().MaxLines(1).TextColor(theme.Text),
					),
					el.Div().W(el.Dp(78)).NoShrink().Row().Justify(el.End).Child(
						el.Text(rpnlTxt).TextSize(11).Mono().Bold().MaxLines(1).TextColor(rpnlCol),
					),
					el.Div().W(el.Dp(76)).NoShrink().Row().Items(el.Center).Justify(el.End).Gap(3).Child(
						el.Text(fmt.Sprintf("决策 #%d", tCopy.DecisionID)).TextSize(11).MaxLines(1).TextColor(theme.PrimaryText),
						kit.Icon(kit.IconChevronRight).Size(12).Color(theme.PrimaryText).Render(cx),
					),
				))
			}
		}
		if p.selectedAud != nil {
			list.Child(p.renderAuditDrawer(p.selectedAud))
		}
		content = list
	}

	card := el.Div().MinW(el.Dp(0)).P(10).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Gap(6).Items(el.Stretch).Child(
		header,
		content,
	)
	if p.expandedPane == "ledger" {
		card.Grow().MinH(el.Dp(0))
	} else {
		cardH := el.Dp(192)
		if vpH >= 900 {
			cardH = el.Dp(224)
		}
		if p.ledgerTab == "trades" && p.selectedAud != nil {
			cardH = el.Dp(232)
		}
		card.H(cardH).NoShrink()
	}
	return card
}

func (p *LiveTradePage) renderAIPanel(cx *el.Context, panelW float32) el.Element {
	aiTitle := "AI 交易员思考流"
	if panelW < 348 {
		aiTitle = "AI 思考流"
	}
	header := el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Gap(6).Child(
		el.Text(aiTitle).TextSize(13).Bold().MaxLines(1).NoShrink().TextColor(theme.Text),
		el.Div().Row().Items(el.Center).Gap(6).NoShrink().Child(
			p.aiToggle.Render(cx),
			p.renderZoomButton(cx, "ai"),
		),
	)

	var body el.Element
	if p.aiTab == "history" {
		// Collect unique trading dates (newest first) for quick historical monologue review
		var dates []string
		seenDate := make(map[string]bool)
		for _, dec := range p.snap.Decisions {
			d := decisionDateKey(dec)
			if d != "" && !seenDate[d] {
				seenDate[d] = true
				dates = append(dates, d)
			}
		}
		if p.historyDate != "" && !seenDate[p.historyDate] {
			p.historyDate = ""
		}

		filterRow := el.Div().Row().Wrap().Items(el.Center).Gap(4)
		mkFilterPill := func(label string, active bool, onClick func()) el.Element {
			bg := theme.Subtle
			fg := theme.Muted
			if active {
				bg = theme.Primary
				fg = theme.RGB(0xFFFFFF)
			}
			pill := el.Div().Px(7).Py(2).Rounded(theme.RadiusSm).Bg(bg).Focusable(false).NoShrink().
				OnClick(onClick).Child(el.Text(label).TextSize(10).Bold().MaxLines(1).NoShrink().TextColor(fg))
			if !active {
				pill.Hover(func(st *el.Style) { st.Bg(theme.Highlight) })
			}
			return pill
		}
		filterRow.Child(mkFilterPill(fmt.Sprintf("全部(%d)", len(p.snap.Decisions)), p.historyDate == "", func() {
			p.historyDate = ""
		}))
		for i, d := range dates {
			if i >= 6 {
				break
			}
			day := d
			short := day
			if len(day) == 10 {
				short = day[5:]
			}
			filterRow.Child(mkFilterPill(short, p.historyDate == day, func() {
				p.historyDate = day
			}))
		}
		filterRow.Child(mkFilterPill("仅买卖", p.historyOnlyTrades, func() {
			p.historyOnlyTrades = !p.historyOnlyTrades
		}))

		tl := el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).ScrollY().Pr(10).Gap(8).Items(el.Stretch)
		shown := 0
		for _, dec := range p.snap.Decisions {
			if p.historyDate != "" && decisionDateKey(dec) != p.historyDate {
				continue
			}
			if p.historyOnlyTrades && dec.Action == "HOLD" {
				continue
			}
			tl.Child(renderDecisionCard(dec))
			shown++
		}
		if shown == 0 {
			tl.Child(el.Div().Py(28).Items(el.Center).Child(
				el.Text("该筛选条件下暂无历史决策与独白记录").TextSize(12).TextColor(theme.Muted),
			))
		}
		body = el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).Gap(8).Items(el.Stretch).Child(filterRow, tl)
	} else {
		// Recessed monologue well (theme.Subtle gives crisp gray-white contrast on Surface)
		conf := int(p.snap.LatestConfidence * 100)
		monoTitle := fmt.Sprintf("实时独白 · 信心 %d%%", conf)
		if p.snap.MarketClosed {
			monoTitle = "上次研判"
		}
		monoText := p.snap.LatestStance
		if p.snap.Deciding {
			monoTitle = "● 流式思考输出中…"
			if p.snap.StreamingText != "" {
				monoText = p.snap.StreamingText
			}
		} else if len(p.snap.Decisions) > 0 && p.snap.Decisions[0].Monologue != "" {
			monoText = p.snap.Decisions[0].Monologue
		}

		monoBox := el.Div().MinW(el.Dp(0)).P(12).Rounded(theme.RadiusMd).Bg(theme.Subtle).Gap(6).Items(el.Stretch).Child(
			el.Text(monoTitle).TextSize(11).Bold().TextColor(theme.PrimaryText),
			el.Text(monoText).TextSize(12).TextColor(theme.Text),
			el.Text("下轮计划："+p.snap.LatestPlanNote).TextSize(11).TextColor(theme.Muted),
		)
		if p.snap.LastError != "" {
			monoBox.Child(el.Text("提示：" + p.snap.LastError).TextSize(11).TextColor(theme.Warning))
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
		radarTitle := "全市场 · 六维决策雷达"
		if p.snap.LatestDecisionSymbol != "" {
			radarTitle = market.DisplayCode(p.snap.LatestDecisionSymbol)
			if rn := p.symName(p.snap.LatestDecisionSymbol); rn != "" {
				radarTitle += " " + rn
			}
			radarTitle += " · 最新六维雷达"
		}
		radarBox := el.Div().Grow().MinH(el.Dp(230)).P(12).Rounded(theme.RadiusMd).Bg(theme.Subtle).Gap(6).Items(el.Stretch).Child(
			el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Child(
				el.Text(radarTitle).TextSize(12).Bold().TextColor(theme.Text),
				el.Text(fmt.Sprintf("综合 %.0f 分", avgScore)).TextSize(11).Mono().Bold().TextColor(theme.PrimaryText),
			),
			chart.RadarChart(axes, fmt.Sprintf("%.0f", avgScore), theme.Primary),
		)

		if p.expandedPane == "ai" {
			monoBox.Grow().ScrollY().Pr(10)
			body = el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).Row().Gap(12).Items(el.Stretch).Child(monoBox, radarBox)
		} else {
			monoBox.MaxH(el.Dp(176)).ScrollY().Pr(10)
			body = el.Div().Grow().MinH(el.Dp(0)).Gap(10).Items(el.Stretch).Child(monoBox, radarBox)
		}
	}

	return el.Div().HFull().P(12).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Gap(10).Items(el.Stretch).Child(
		header,
		body,
	)
}

func (p *LiveTradePage) renderAuditDrawer(aud *livetrade.TradeAudit) el.Element {
	cs := p.currSym()
	latency := "--"
	if !aud.Trade.QuoteTime.IsZero() && !aud.Trade.ExecutedAt.IsZero() {
		d := aud.Trade.ExecutedAt.Sub(aud.Trade.QuoteTime)
		if d < 0 {
			d = 0
		}
		latency = fmt.Sprintf("%.1fs", d.Seconds())
	}
	shPlaces := int32(4)
	if p.isHK() {
		shPlaces = 0
	}
	metrics := el.Div().MinW(el.Dp(0)).Row().Wrap().Items(el.Center).Gap(8).Child(
		el.Text(fmt.Sprintf("成交 %s%s", cs, formatLiveDecimal(aud.Trade.FillPrice, 2))).TextSize(11).Mono().Bold().MaxLines(1).NoShrink().TextColor(theme.Text),
		el.Text(fmt.Sprintf("%s 股 (%s%s)", formatLiveDecimal(aud.Trade.Shares, shPlaces), cs, formatLiveDecimal(aud.Trade.NotionalUSD, 2))).TextSize(10).Mono().MaxLines(1).NoShrink().TextColor(theme.Text),
		el.Text(fmt.Sprintf("最新 %s%s", cs, formatLiveDecimal(aud.Trade.QuotePrice, 2))).TextSize(10).Mono().MaxLines(1).NoShrink().TextColor(theme.Muted),
		el.Text(fmt.Sprintf("Bid %s%s / Ask %s%s", cs, formatLiveDecimal(aud.Trade.BidPrice, 2), cs, formatLiveDecimal(aud.Trade.AskPrice, 2))).TextSize(10).Mono().MaxLines(1).NoShrink().TextColor(theme.Muted),
		el.Text(fmt.Sprintf("滑点 %.0fbps · 费 %s%s · 延迟 %s", aud.Trade.SlippageBps, cs, formatLiveDecimal(aud.Trade.FeeUSD, 4), latency)).TextSize(10).Mono().MaxLines(1).NoShrink().TextColor(theme.Muted),
	)
	if aud.Trade.Side == "SELL" {
		metrics.Child(el.Text("实现盈亏 " + signedMoney(cs, formatLiveDecimal(aud.Trade.RealizedPnL, 2))).TextSize(10).Mono().Bold().MaxLines(1).NoShrink().TextColor(theme.PrimaryText))
	}

	drawer := el.Div().MinW(el.Dp(0)).P(10).Rounded(theme.RadiusMd).Bg(theme.Subtle).Border(1, theme.Primary).Gap(6).Items(el.Stretch).Child(
		el.Div().MinW(el.Dp(0)).Row().Items(el.Center).Justify(el.SpaceBetween).Gap(8).Child(
			el.Text(fmt.Sprintf("成交 #%d 溯源 · 决策 #%d (%s)", aud.Trade.ID, aud.Decision.ID, aud.Decision.Model)).TextSize(12).Bold().MaxLines(1).TextColor(theme.PrimaryText),
			el.Text("关闭").TextSize(11).MaxLines(1).NoShrink().TextColor(theme.Muted).Focusable(false).OnClick(func() { p.selectedAud = nil }),
		),
		metrics,
	)
	if strings.TrimSpace(aud.Decision.Reason) != "" {
		drawer.Child(el.Text("理由："+aud.Decision.Reason).TextSize(11).TextColor(theme.Text))
	}
	if strings.TrimSpace(aud.Decision.Monologue) != "" {
		drawer.Child(
			el.Div().P(8).Rounded(theme.RadiusSm).Bg(theme.Bg).Border(1, theme.Border).Gap(3).Items(el.Stretch).Child(
				el.Text("当时交易员独白").TextSize(10).Bold().TextColor(theme.PrimaryText),
				el.Text(aud.Decision.Monologue).TextSize(11).TextColor(theme.Text),
			),
		)
	}
	if snapPreview := truncateRunes(aud.Decision.SnapshotJSON, 120); snapPreview != "" {
		drawer.Child(el.Text("快照已存证（" + fmt.Sprintf("%d 字节", len(aud.Decision.SnapshotJSON)) + "）").TextSize(10).Mono().TextColor(theme.Muted))
	}
	return drawer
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
		if name := livetrade.LookupSymbolName(dec.Symbol); name != "" {
			title += " " + name
		}
	}
	card := el.Div().P(10).Rounded(theme.RadiusMd).Bg(theme.Subtle).Gap(5).Items(el.Stretch).Child(
		el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Gap(6).Child(
			el.Text(title+" · "+statusLabel).TextSize(12).Bold().MaxLines(1).TextColor(badgeCol),
			el.Text(dec.BarTime).TextSize(10).Mono().MaxLines(1).NoShrink().TextColor(theme.Muted),
		),
	)
	if strings.TrimSpace(dec.Monologue) != "" {
		card.Child(
			el.Div().P(8).Rounded(theme.RadiusSm).Bg(theme.Surface).Border(1, theme.Border).Gap(3).Items(el.Stretch).Child(
				el.Text("交易员独白").TextSize(10).Bold().TextColor(theme.PrimaryText),
				el.Text(dec.Monologue).TextSize(11).TextColor(theme.Text),
			),
		)
	}
	if dec.Reason != "" && strings.TrimSpace(dec.Reason) != strings.TrimSpace(dec.Monologue) {
		card.Child(el.Text("结论：" + dec.Reason).TextSize(11).TextColor(theme.Muted))
	}
	if dec.RejectReason != "" {
		card.Child(el.Text("拦截：" + dec.RejectReason).TextSize(10).TextColor(theme.Warning))
	}
	return card
}

func decisionDateKey(dec storage.LiveDecision) string {
	if len(dec.BarTime) >= 10 {
		return dec.BarTime[:10]
	}
	if !dec.CreatedAt.IsZero() {
		return dec.CreatedAt.Local().Format("2006-01-02")
	}
	return ""
}

func signedMoney(currSym, s string) string {
	if currSym == "" {
		currSym = "$"
	}
	if strings.HasPrefix(s, "-") {
		return "-" + currSym + s[1:]
	}
	return "+" + currSym + s
}

func formatLiveDecimal(raw string, places int32) string {
	d, err := decimal.NewFromString(strings.TrimSpace(raw))
	if err != nil {
		return raw
	}
	return d.StringFixed(places)
}

func truncateRunes(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "…"
}

func formatGroupedMoney(currSym string, v decimal.Decimal) string {
	neg := v.IsNegative()
	abs := v.Abs().StringFixed(2)
	parts := strings.SplitN(abs, ".", 2)
	intPart := parts[0]
	n := len(intPart)
	if n > 3 {
		var b strings.Builder
		rem := n % 3
		if rem > 0 {
			b.WriteString(intPart[:rem])
		}
		for i := rem; i < n; i += 3 {
			if b.Len() > 0 {
				b.WriteByte(',')
			}
			b.WriteString(intPart[i : i+3])
		}
		intPart = b.String()
	}
	out := currSym + intPart + "." + parts[1]
	if neg {
		return "-" + out
	}
	return out
}

func formatCompactCash(currSym string, v decimal.Decimal) string {
	f, _ := v.Float64()
	switch {
	case f >= 1_000_000:
		return fmt.Sprintf("%s%.2fM", currSym, f/1_000_000)
	case f >= 10_000:
		return fmt.Sprintf("%s%.1f万", currSym, f/10_000)
	default:
		return currSym + v.StringFixed(0)
	}
}
