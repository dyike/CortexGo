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
	onOpenSearch func()
	onToggleStar func(symbol, name, mkt string) bool
	isStarred    func(symbol string) bool
	onOpenAgent  func(symbol, name string)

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
		period:       market.PeriodDay,
		adjust:       market.AdjustQFQ,
		chartView:    chart.NewKLineView(),
		toast:        toast,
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
	starLabel := "加自选"
	starIcon := kit.IconStarOutline
	if starred {
		starLabel = "已自选"
		starIcon = kit.IconStar
	}

	headerLeft := el.Div().Row().Items(el.Center).Gap(12).Child(
		el.Text(p.name).TextSize(18).Bold(),
		el.Text(market.DisplayCode(p.symbol)).TextSize(13).Mono().TextColor(theme.Muted),
		el.Text(formatPriceOrDash(p.quote.Price)).TextSize(20).Mono().Bold().TextColor(deltaCol),
		el.Div().Px(8).Py(2).Rounded(theme.RadiusSm).Bg(mc.DeltaBg(p.quote.ChangePct)).Child(
			el.Text(fmt.Sprintf("%+.2f%%", p.quote.ChangePct)).TextSize(12).Mono().Bold().TextColor(deltaCol),
		),
	)

	headerRight := el.Div().Row().Items(el.Center).Gap(8).Child(
		kit.Button("刷新", func() {
			p.loadQuote()
			p.loadChart()
		}).Variant(kit.ButtonGhost).Size(30).Render(cx),
		kit.Button("切换标的 ⌘K", func() {
			if p.onOpenSearch != nil {
				p.onOpenSearch()
			}
		}).Icon(kit.IconSearch).Variant(kit.ButtonSecondary).Size(30).Render(cx),
		kit.Button(starLabel, func() {
			if p.onToggleStar != nil {
				p.onToggleStar(p.symbol, p.name, p.mkt)
			}
		}).Icon(starIcon).Variant(kit.ButtonSecondary).Size(30).Render(cx),
		kit.Button("AI 诊股", func() {
			if p.onOpenAgent != nil {
				p.onOpenAgent(p.symbol, p.name)
			}
		}).Size(30).Render(cx),
	)

	header := el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Child(headerLeft, headerRight)

	// Compact live quote metrics strip (Open / High / Low / Amount / Turnover / PE)
	q := p.quote
	metric := func(k, v string) el.Element {
		return el.Div().Row().Items(el.Center).Gap(4).Child(
			el.Text(k).TextSize(11).TextColor(theme.Muted),
			el.Text(v).TextSize(11).Mono(),
		)
	}
	turnTxt := "—"
	if q.Turnover > 0 {
		turnTxt = fmt.Sprintf("%.2f%%", q.Turnover)
	}
	quoteStrip := el.Div().Row().Items(el.Center).Gap(16).Child(
		metric("今开", formatPriceOrDash(q.Open)),
		metric("最高", formatPriceOrDash(q.High)),
		metric("最低", formatPriceOrDash(q.Low)),
		metric("昨收", formatPriceOrDash(q.PrevClose)),
		metric("成交额", formatAmount(q.Amount, p.mkt)),
		metric("换手", turnTxt),
		metric("市盈率", formatFloatOrDash(q.PE)),
	)

	controlRow1 := el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Gap(8).Child(
		p.periodGroup.Render(cx),
		el.Div().Row().Items(el.Center).Gap(8).Child(
			el.Div().W(el.Dp(96)).Child(p.adjustSelect.Render(cx)),
			el.Div().W(el.Dp(112)).Child(p.drawSelect.Render(cx)),
			kit.Button("清画线", p.chartView.ClearDrawings).Variant(kit.ButtonGhost).Size(28).Render(cx),
		),
	)
	controlRow2 := el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Gap(8).Child(
		el.Div().Row().Items(el.Center).Gap(10).Child(
			p.overlayGroup.Render(cx),
			p.subGroup.Render(cx),
		),
		el.Div().Row().Items(el.Center).Gap(14).Child(
			p.vpvrSwitch.Render(cx),
			p.signalSwitch.Render(cx),
		),
	)

	body := el.Div().HFull().Items(el.Stretch).P(16).Gap(8).Child(header, quoteStrip, controlRow1, controlRow2)
	if p.loading {
		body.Child(el.Text("正在加载行情与 K 线数据…").TextSize(12).TextColor(theme.Muted))
	}
	body.Child(p.chartView.Render(cx))
	return body
}
