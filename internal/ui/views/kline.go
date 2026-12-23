package views

import (
	"context"
	"fmt"
	"time"

	"github.com/dyike/keel/ui/core"
	"github.com/dyike/keel/ui/el"
	"github.com/dyike/keel/ui/kit"
	"github.com/dyike/keel/ui/theme"

	"github.com/dyike/CortexGo/internal/config"
	"github.com/dyike/CortexGo/internal/market"
	"github.com/dyike/CortexGo/internal/ui"
	"github.com/dyike/CortexGo/internal/ui/chart"
)

// KLinePage hosts the interactive K-line chart with period/adjust/indicator toolbars.
type KLinePage struct {
	marketSvc    *market.Service
	cfgMgr       *config.Manager
	onOpenSearch    func()
	onToggleStar    func(symbol, name, mkt string) bool
	isStarred       func(symbol string) bool
	onOpenAgent     func(symbol, name string)
	isLiveSub       func(symbol string) bool
	onToggleLiveSub func(symbol string) (bool, error)
	isListOpen      func() bool
	onToggleList    func()
	collapseListIc  *kit.IconView
	expandListIc    *kit.IconView

	symbol string
	name   string
	mkt    string
	quote  market.Quote

	period market.Period
	adjust market.Adjust

	periodGroup  *kit.ToggleGroupView
	adjustSelect *kit.SelectView
	overlayGroup *kit.ToggleGroupView
	subGroup     *kit.ToggleGroupView
	drawSelect   *kit.SelectView
	signalSwitch *kit.SwitchView
	vpvrSwitch   *kit.SwitchView
	chartView    *chart.KLineView

	loading bool
	toast   ToastFunc
}

// NewKLinePage creates the K-line analysis page.
func NewKLinePage(
	marketSvc *market.Service,
	cfgMgr *config.Manager,
	onOpenSearch func(),
	onToggleStar func(symbol, name, mkt string) bool,
	isStarred func(symbol string) bool,
	onOpenAgent func(symbol, name string),
	toast ToastFunc,
) *KLinePage {
	p := &KLinePage{
		marketSvc:    marketSvc,
		cfgMgr:       cfgMgr,
		onOpenSearch: onOpenSearch,
		onToggleStar: onToggleStar,
		isStarred:    isStarred,
		onOpenAgent:  onOpenAgent,
		symbol:       "sh600519",
		name:         "贵州茅台",
		mkt:          market.MarketCN,
		period:         market.PeriodDay,
		adjust:         market.AdjustQFQ,
		chartView:      chart.NewKLineView(),
		collapseListIc: mustSVGIcon(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path fill="currentColor" d="M3 4h18v2H3V4zm0 14h18v2H3v-2zm8-7h10v2H11v-2zm-8 1 4-4v8l-4-4z"/></svg>`),
		expandListIc:   mustSVGIcon(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path fill="currentColor" d="M3 4h18v2H3V4zm0 14h18v2H3v-2zm8-7h10v2H11v-2zm-4 1-4-4v8l4-4z"/></svg>`),
		toast:          toast,
	}

	p.periodGroup = kit.ToggleGroup("分时", "5m", "15m", "60m", "日K", "周K", "月K").OnChange(func(vals []string) {
		if len(vals) == 0 {
			return
		}
		switch vals[0] {
		case "分时":
			p.period = market.PeriodIntraday
		case "5m":
			p.period = market.Period5m
		case "15m":
			p.period = market.Period15m
		case "60m":
			p.period = market.Period60m
		case "周K":
			p.period = market.PeriodWeek
		case "月K":
			p.period = market.PeriodMonth
		default:
			p.period = market.PeriodDay
		}
		p.loadChart()
	})
	p.periodGroup.SetValue("日K")

	p.adjustSelect = kit.Select("", "前复权", "后复权", "不复权").OnChange(func(v string) {
		switch v {
		case "后复权":
			p.adjust = market.AdjustHFQ
		case "不复权":
			p.adjust = market.AdjustNone
		default:
			p.adjust = market.AdjustQFQ
		}
		p.loadChart()
	})
	p.adjustSelect.SetValue("前复权")

	p.overlayGroup = kit.ToggleGroup("MA", "BOLL", "隐藏").OnChange(func(vals []string) {
		if len(vals) == 0 {
			return
		}
		switch vals[0] {
		case "BOLL":
			p.chartView.SetOverlay(chart.OverlayBOLL)
		case "隐藏":
			p.chartView.SetOverlay(chart.OverlayNone)
		default:
			p.chartView.SetOverlay(chart.OverlayMA)
		}
	})
	p.overlayGroup.SetValue("MA")

	p.subGroup = kit.ToggleGroup("MACD", "KDJ", "RSI").OnChange(func(vals []string) {
		if len(vals) == 0 {
			return
		}
		switch vals[0] {
		case "KDJ":
			p.chartView.SetSubPane(chart.SubKDJ)
		case "RSI":
			p.chartView.SetSubPane(chart.SubRSI)
		default:
			p.chartView.SetSubPane(chart.SubMACD)
		}
	})
	p.subGroup.SetValue("MACD")

	p.drawSelect = kit.Select("", "浏览模式", "画趋势线", "测量画框").OnChange(func(v string) {
		switch v {
		case "画趋势线":
			p.chartView.SetDrawTool(chart.DrawTrendLine)
		case "测量画框":
			p.chartView.SetDrawTool(chart.DrawMeasureBox)
		default:
			p.chartView.SetDrawTool(chart.DrawNone)
		}
	})
	p.drawSelect.SetValue("浏览模式")

	p.signalSwitch = kit.Switch("B/S·9转·背离", true).OnChange(func(on bool) {
		p.chartView.SetShowSignals(on)
		p.chartView.SetShowNineTurn(on)
		p.chartView.SetShowDivergence(on)
	})
	p.vpvrSwitch = kit.Switch("VPVR", false).OnChange(func(on bool) {
		p.chartView.SetShowVPVR(on)
	})

	p.LoadSymbol(p.symbol, p.name)
	return p
}

// SetLiveSubscriptionCallbacks wires AI Live Room subscription status & toggle into the K-line header.
func (p *KLinePage) SetLiveSubscriptionCallbacks(isSub func(string) bool, toggle func(string) (bool, error)) {
	p.isLiveSub = isSub
	p.onToggleLiveSub = toggle
}

// SetListToggle wires an optional left-rail collapse/expand button into the K-line header.
func (p *KLinePage) SetListToggle(isOpen func() bool, toggle func()) {
	p.isListOpen = isOpen
	p.onToggleList = toggle
}

// Symbol returns the canonical symbol currently loaded in the K-line page.
func (p *KLinePage) Symbol() string {
	return p.symbol
}

// LoadSymbol switches the active stock/ETF and loads fresh quote + chart data.
func (p *KLinePage) LoadSymbol(symbol, name string) {
	canon, mkt := market.NormalizeSymbol(symbol)
	changed := canon != p.symbol
	p.symbol = canon
	p.mkt = mkt
	if name != "" {
		p.name = name
	} else {
		p.name = market.DisplayCode(canon)
	}
	if changed {
		// Clear stale quote & candles immediately so previous stock's chart is never shown under new symbol
		p.quote = market.Quote{}
		p.chartView.SetBars(nil)
	}
	p.loadQuote()
	p.loadChart()
}

// RefreshLive refreshes the current symbol's live quote (and intraday curve if active).
func (p *KLinePage) RefreshLive() {
	if p.symbol == "" {
		return
	}
	p.loadQuote()
	if p.period == market.PeriodIntraday && !p.loading {
		p.loadChart()
	}
}

func (p *KLinePage) loadQuote() {
	target := p.symbol
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		quotes, err := p.marketSvc.Quotes(ctx, []string{target})
		if err != nil {
			return
		}
		q, ok := quotes[target]
		if !ok {
			return
		}
		core.Update(func() {
			if p.symbol == target {
				p.quote = q
				if q.Name != "" {
					p.name = q.Name
				}
			}
		})
	}()
}

func (p *KLinePage) loadChart() {
	target := p.symbol
	period := p.period
	adjust := p.adjust
	p.loading = true

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if period == market.PeriodIntraday {
			pts, prev, err := p.marketSvc.Intraday(ctx, target)
			core.Update(func() {
				if p.symbol != target || p.period != period {
					return
				}
				p.loading = false
				if err != nil {
					emitToast(p.toast, kit.ToneDanger, "加载分时失败", err.Error())
					return
				}
				p.chartView.SetIntraday(pts, prev)
			})
			return
		}

		bars, err := p.marketSvc.KLine(ctx, target, period, adjust, 240)
		core.Update(func() {
			if p.symbol != target || p.period != period {
				return
			}
			p.loading = false
			if err != nil {
				// Free minute K-line sources may be unavailable for US/HK; auto-fallback to daily K-line cleanly
				if period == market.Period5m || period == market.Period15m || period == market.Period60m {
					p.period = market.PeriodDay
					p.periodGroup.SetValue("日K")
					emitToast(p.toast, kit.ToneInfo, "分钟 K 线暂不可用", "当前标的免费分钟线受限，已自动切换至日 K 线")
					p.loadChart()
					return
				}
				emitToast(p.toast, kit.ToneDanger, "加载 K 线失败", "行情源暂时无响应，请稍后重试")
				return
			}
			p.chartView.SetBars(bars)
		})
	}()
}

func (p *KLinePage) Render(cx *el.Context) el.Element {
	scheme := p.cfgMgr.Get().ColorScheme
	p.chartView.SetColorScheme(scheme)
	mc := ui.GetMarketColors(scheme)
	deltaCol := mc.DeltaColor(p.quote.Change)

	starred := p.isStarred != nil && p.isStarred(p.symbol)
	starLabel := "自选"
	starIcon := kit.IconStarOutline
	if starred {
		starLabel = "已自选"
		starIcon = kit.IconStar
	}

	headerLeft := el.Div().Grow().MinW(el.Dp(0)).Row().Items(el.Center).Gap(8)
	if p.onToggleList != nil {
		ic := p.collapseListIc
		if p.isListOpen != nil && !p.isListOpen() {
			ic = p.expandListIc
		}
		headerLeft.Child(
			el.Div().W(el.Dp(26)).H(el.Dp(26)).Rounded(theme.RadiusMd).Bg(theme.Subtle).Border(1, theme.Border).
				NoShrink().Focusable(false).Items(el.Center).Justify(el.Center).
				Hover(func(st *el.Style) { st.Bg(theme.Highlight) }).
				OnClick(p.onToggleList).
				Child(ic.Size(14).Color(theme.Muted).Render(cx)),
		)
	}
	headerLeft.Child(
		el.Text(p.name).TextSize(16).Bold().MaxLines(1).NoShrink(),
		el.Text(market.DisplayCode(p.symbol)).TextSize(12).Mono().MaxLines(1).NoShrink().TextColor(theme.Muted),
		el.Text(formatPriceOrDash(p.quote.Price)).TextSize(18).Mono().Bold().MaxLines(1).NoShrink().TextColor(deltaCol),
		el.Div().Px(6).Py(2).Rounded(theme.RadiusSm).Bg(mc.DeltaBg(p.quote.ChangePct)).NoShrink().Child(
			el.Text(fmt.Sprintf("%+.2f%%", p.quote.ChangePct)).TextSize(11).Mono().Bold().MaxLines(1).NoShrink().TextColor(deltaCol),
		),
	)

	headerRight := el.Div().Row().Items(el.Center).Gap(6).NoShrink().Child(
		el.Div().W(el.Dp(54)).Child(
			kit.Button("刷新", func() {
				p.loadQuote()
				p.loadChart()
			}).Loading(p.loading).Variant(kit.ButtonGhost).Size(28).Render(cx),
		),
	)
	if p.onToggleLiveSub != nil && (p.mkt == market.MarketUS || p.mkt == market.MarketHK) {
		subbed := p.isLiveSub != nil && p.isLiveSub(p.symbol)
		subBg := theme.Subtle
		subFg := theme.Muted
		subIcon := kit.IconPlus
		subLabel := "AI订阅"
		if subbed {
			subBg = theme.Highlight
			subFg = theme.PrimaryText
			subIcon = kit.IconDone
			subLabel = "AI订阅中"
		}
		headerRight.Child(
			el.Div().Px(8).H(el.Dp(28)).Rounded(theme.RadiusMd).Bg(subBg).Border(1, theme.Border).
				Focusable(false).NoShrink().Row().Items(el.Center).Justify(el.Center).Gap(4).
				Hover(func(st *el.Style) { st.Bg(theme.Highlight) }).
				OnClick(func() {
					added, err := p.onToggleLiveSub(p.symbol)
					if err != nil {
						emitToast(p.toast, kit.ToneDanger, "更新 AI 订阅失败", err.Error())
						return
					}
					if added {
						emitToast(p.toast, kit.ToneSuccess, "已加入 AI 直播间订阅池", fmt.Sprintf("%s (%s)", p.name, market.DisplayCode(p.symbol)))
					} else {
						emitToast(p.toast, kit.ToneInfo, "已移出 AI 直播间订阅池", fmt.Sprintf("%s (%s)", p.name, market.DisplayCode(p.symbol)))
					}
				}).Child(
				kit.Icon(subIcon).Size(12).Color(subFg).Render(cx),
				el.Text(subLabel).TextSize(11).Bold().MaxLines(1).NoShrink().TextColor(subFg),
			),
		)
	}
	headerRight.Child(
		kit.Button(starLabel, func() {
			if p.onToggleStar != nil {
				p.onToggleStar(p.symbol, p.name, p.mkt)
			}
		}).Icon(starIcon).Variant(kit.ButtonSecondary).Size(28).Render(cx),
		kit.Button("AI 诊股", func() {
			if p.onOpenAgent != nil {
				p.onOpenAgent(p.symbol, p.name)
			}
		}).Size(28).Render(cx),
	)

	header := el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Gap(8).Child(headerLeft, headerRight)

	// Compact live quote metrics strip (Open / High / Low / Amount / Turnover / PE)
	q := p.quote
	metric := func(k, v string) el.Element {
		return el.Div().Row().Items(el.Center).Gap(4).NoShrink().Child(
			el.Text(k).TextSize(11).MaxLines(1).TextColor(theme.Muted),
			el.Text(v).TextSize(11).Mono().MaxLines(1),
		)
	}
	turnTxt := "—"
	if q.Turnover > 0 {
		turnTxt = fmt.Sprintf("%.2f%%", q.Turnover)
	}
	quoteStrip := el.Div().Row().Wrap().Items(el.Center).Gap(12).Child(
		metric("今开", formatPriceOrDash(q.Open)),
		metric("最高", formatPriceOrDash(q.High)),
		metric("最低", formatPriceOrDash(q.Low)),
		metric("昨收", formatPriceOrDash(q.PrevClose)),
		metric("成交额", formatAmount(q.Amount, p.mkt)),
		metric("换手", turnTxt),
		metric("市盈率", formatFloatOrDash(q.PE)),
	)

	controlRow1 := el.Div().Row().Wrap().Items(el.Center).Justify(el.SpaceBetween).Gap(6).Child(
		p.periodGroup.Render(cx),
		el.Div().Row().Items(el.Center).Gap(6).NoShrink().Child(
			el.Div().W(el.Dp(98)).Child(p.adjustSelect.Render(cx)),
			el.Div().W(el.Dp(114)).Child(p.drawSelect.Render(cx)),
			kit.Button("清画线", p.chartView.ClearDrawings).Variant(kit.ButtonGhost).Size(26).Render(cx),
		),
	)
	controlRow2 := el.Div().Row().Wrap().Items(el.Center).Justify(el.SpaceBetween).Gap(6).Child(
		el.Div().Row().Items(el.Center).Gap(8).NoShrink().Child(
			p.overlayGroup.Render(cx),
			p.subGroup.Render(cx),
		),
		el.Div().Row().Items(el.Center).Gap(10).NoShrink().Child(
			p.vpvrSwitch.Render(cx),
			p.signalSwitch.Render(cx),
		),
	)

	body := el.Div().HFull().MinH(el.Dp(0)).Items(el.Stretch).P(12).Gap(8).Child(header, quoteStrip, controlRow1, controlRow2, p.chartView.Render(cx))
	return body
}
