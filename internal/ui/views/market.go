package views

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/dyike/keel/ui/core"
	"github.com/dyike/keel/ui/el"
	"github.com/dyike/keel/ui/kit"
	"github.com/dyike/keel/ui/theme"
	"github.com/openmodu/modu/pkg/market_sentiment"

	"github.com/dyike/CortexGo/internal/config"
	"github.com/dyike/CortexGo/internal/market"
	"github.com/dyike/CortexGo/internal/scanner"
	"github.com/dyike/CortexGo/internal/storage"
	"github.com/dyike/CortexGo/internal/ui"
)

// MarketPage provides A-share 9-component sentiment (openmodu/modu), 7x24 CLS news,
// sector/concept fund flow, LongHuBang, ETF/OTC funds, index futures/policy calendar, and market signal scanner.
type MarketPage struct {
	cfgMgr    *config.Manager
	db        *storage.DB
	marketSvc *market.Service
	sentSvc   *market_sentiment.Service

	onOpenKLine   func(symbol, name string)
	onAddWatch    func(symbol, name, mkt string)
	onAskDeepSeek func(prompt string)

	tabGroup     *kit.ToggleGroupView
	activeTab    string // "news" | "flow" | "lhb" | "etf" | "macro" | "scan"
	newsFilter   *kit.InputView
	flowKindGrp  *kit.ToggleGroupView
	flowKind     string // "industry" | "concept"
	etfTable     *kit.TableView
	etfItems     []market.ETFRankItem

	fundCodeIn   *kit.InputView
	fundEsts     []market.FundEstimate
	futuresList  []market.FuturesSnapshot
	policyEvents []market.CalendarEvent
	scanModeGrp   *kit.ToggleGroupView
	scanPoolGrp   *kit.ToggleGroupView
	scanMode      scanner.ScanMode
	scanPool      scanner.ScanPool
	scanFundCheck bool
	scanHits      []scanner.ScanHit
	scanning      bool

	sentiment    *market_sentiment.Snapshot
	sentLoading  bool
	newsItems    []market.TelegraphItem
	newsLoading  bool
	sectorFlows  []market.SectorFlow
	flowLoading  bool
	etfLoading   bool
	toast        ToastFunc
}

// NewMarketPage creates the Market Intelligence view.
func NewMarketPage(
	cfgMgr *config.Manager,
	db *storage.DB,
	marketSvc *market.Service,
	onOpenKLine func(symbol, name string),
	onAddWatch func(symbol, name, mkt string),
	onAskDeepSeek func(prompt string),
	toast ToastFunc,
) *MarketPage {
	histPath := filepath.Join(cfgMgr.Get().DataDir, "market_sentiment_history.json")
	collector := market_sentiment.NewDefaultCollector(&http.Client{Timeout: 15 * time.Second})
	store := market_sentiment.NewFileStore(histPath)
	sentSvc := market_sentiment.NewService(collector, store, market_sentiment.RuleExplainer{})

	p := &MarketPage{
		cfgMgr:        cfgMgr,
		db:            db,
		marketSvc:     marketSvc,
		sentSvc:       sentSvc,
		onOpenKLine:   onOpenKLine,
		onAddWatch:    onAddWatch,
		onAskDeepSeek: onAskDeepSeek,
		activeTab:     "news",
		flowKind:      "industry",
		scanMode:      scanner.ModeResonance,
		scanPool:      scanner.PoolLeaders,
		scanFundCheck: true,
		newsFilter:    kit.Input("").Placeholder("关键词过滤快讯…").Clearable(),
		fundCodeIn:    kit.Input("").Placeholder("公募基金代码 (如 110011)"),
		toast:         toast,
	}

	p.fundCodeIn.OnSubmit(func(string) { p.addFundWatch() })

	// Load cached sentiment snapshot immediately (zero network on startup)
	if snap, ok, err := store.Latest(); err == nil && ok {
		s := snap
		p.sentiment = &s
	}

	p.tabGroup = kit.ToggleGroup("快讯与情绪", "板块资金", "龙虎榜", "ETF与基金", "期指与政策", "全市场扫描").OnChange(func(vals []string) {
		if len(vals) == 0 {
			return
		}
		switch vals[0] {
		case "板块资金":
			p.activeTab = "flow"
			if len(p.sectorFlows) == 0 {
				p.refreshSectorFlow()
			}
		case "龙虎榜":
			p.activeTab = "lhb"
			if p.sentiment == nil {
				p.refreshSentiment()
			}
		case "ETF与基金":
			p.activeTab = "etf"
			if len(p.etfItems) == 0 {
				p.refreshETF()
			}
			p.refreshFunds()
		case "期指与政策":
			p.activeTab = "macro"
			if len(p.futuresList) == 0 {
				p.refreshMacro()
			}
		case "全市场扫描":
			p.activeTab = "scan"
		default:
			p.activeTab = "news"
		}
	})
	p.tabGroup.SetValue("快讯与情绪")

	p.scanModeGrp = kit.ToggleGroup("多指标共振/九转/背离", "放量趋势突破", "MASS 反转预警").OnChange(func(vals []string) {
		if len(vals) == 0 {
			return
		}
		switch vals[0] {
		case "MASS 反转预警":
			p.scanMode = scanner.ModeMass
		case "放量趋势突破":
			p.scanMode = scanner.ModeBreakout
		default:
			p.scanMode = scanner.ModeResonance
		}
	})
	p.scanModeGrp.SetValue("多指标共振/九转/背离")

	p.scanPoolGrp = kit.ToggleGroup("核心龙头", "自选股", "活跃Top50").OnChange(func(vals []string) {
		if len(vals) == 0 {
			return
		}
		switch vals[0] {
		case "自选股":
			p.scanPool = scanner.PoolWatchlist
		case "活跃Top50":
			p.scanPool = scanner.PoolActiveTop
		default:
			p.scanPool = scanner.PoolLeaders
		}
	})
	p.scanPoolGrp.SetValue("核心龙头")

	p.flowKindGrp = kit.ToggleGroup("行业板块", "概念板块").OnChange(func(vals []string) {
		if len(vals) == 0 {
			return
		}
		if vals[0] == "概念板块" {
			p.flowKind = "concept"
		} else {
			p.flowKind = "industry"
		}
		p.refreshSectorFlow()
	})
	p.flowKindGrp.SetValue("行业板块")

	p.etfTable = kit.Table(
		kit.Col("ETF 名称 / 代码").Flex(1.4).Cell(func(_ *el.Context, row int) el.Element {
			if row < 0 || row >= len(p.etfItems) {
				return el.Text("—")
			}
			it := p.etfItems[row]
			return el.Div().Gap(2).Child(
				el.Text(it.Name).TextSize(13).Bold(),
				el.Text(market.DisplayCode(it.Symbol)).TextSize(11).Mono().TextColor(theme.Muted),
			)
		}),
		kit.Col("现价").Width(90).Numeric().Cell(func(_ *el.Context, row int) el.Element {
			if row < 0 || row >= len(p.etfItems) {
				return el.Text("—")
			}
			mc := ui.GetMarketColors(p.cfgMgr.Get().ColorScheme)
			it := p.etfItems[row]
			return el.Text(fmt.Sprintf("%.3f", it.Price)).TextSize(13).Mono().Bold().TextColor(mc.DeltaColor(it.ChangePct))
		}),
		kit.Col("涨跌幅").Width(96).Numeric().Cell(func(_ *el.Context, row int) el.Element {
			if row < 0 || row >= len(p.etfItems) {
				return el.Text("—")
			}
			mc := ui.GetMarketColors(p.cfgMgr.Get().ColorScheme)
			it := p.etfItems[row]
			return el.Div().Px(8).Py(2).Rounded(theme.RadiusSm).Bg(mc.DeltaBg(it.ChangePct)).Child(
				el.Text(fmt.Sprintf("%+.2f%%", it.ChangePct)).TextSize(12).Mono().Bold().TextColor(mc.DeltaColor(it.ChangePct)),
			)
		}),
		kit.Col("成交额(亿)").Width(100).Numeric().Cell(func(_ *el.Context, row int) el.Element {
			if row < 0 || row >= len(p.etfItems) {
				return el.Text("—")
			}
			return el.Text(fmt.Sprintf("%.2f亿", p.etfItems[row].Amount)).TextSize(12).Mono().TextColor(theme.Muted)
		}),
		kit.Col("换手%").Width(80).Numeric().Cell(func(_ *el.Context, row int) el.Element {
			if row < 0 || row >= len(p.etfItems) {
				return el.Text("—")
			}
			return el.Text(fmt.Sprintf("%.2f%%", p.etfItems[row].Turnover)).TextSize(12).Mono().TextColor(theme.Muted)
		}),
	).Fill().Stripe(true).RowHeight(46).Empty("点击右上角刷新加载场内 ETF 排行")

	p.etfTable.OnActivate(func(row int) {
		if row >= 0 && row < len(p.etfItems) && p.onOpenKLine != nil {
			it := p.etfItems[row]
			p.onOpenKLine(it.Symbol, it.Name)
		}
	})
	p.etfTable.RowMenu(func(row int) *kit.MenuView {
		if row < 0 || row >= len(p.etfItems) {
			return nil
		}
		it := p.etfItems[row]
		return kit.Menu().
			Item("查看 K 线", "", func() {
				if p.onOpenKLine != nil {
					p.onOpenKLine(it.Symbol, it.Name)
				}
			}).
			Item("加入自选股", "", func() {
				if p.onAddWatch != nil {
					p.onAddWatch(it.Symbol, it.Name, market.MarketETF)
				}
			})
	})

	p.refreshNews()
	return p
}

func (p *MarketPage) showAlert(tone kit.Tone, title, desc string) {
	emitToast(p.toast, tone, title, desc)
}

func (p *MarketPage) clearAlert() {}

func (p *MarketPage) refreshNews() {
	p.refreshNewsWithToast(true)
}

// RefreshNewsSilent silently refreshes 7x24 breaking financial news in the background.
func (p *MarketPage) RefreshNewsSilent() {
	p.refreshNewsWithToast(false)
}

func (p *MarketPage) refreshNewsWithToast(showErr bool) {
	if p.newsLoading {
		return
	}
	p.newsLoading = true
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		items, err := p.marketSvc.Telegraph(ctx, 30)
		core.Update(func() {
			p.newsLoading = false
			if err != nil {
				if showErr {
					p.showAlert(kit.ToneDanger, "快讯加载失败", err.Error())
				}
				return
			}
			p.clearAlert()
			p.newsItems = items
		})
	}()
}

func (p *MarketPage) refreshSentiment() {
	if p.sentLoading {
		return
	}
	p.sentLoading = true
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		snap, err := p.sentSvc.Refresh(ctx)
		core.Update(func() {
			p.sentLoading = false
			if err != nil {
				p.showAlert(kit.ToneDanger, "情绪指数更新失败", err.Error())
				return
			}
			p.clearAlert()
			s := snap
			p.sentiment = &s
		})
	}()
}

func (p *MarketPage) refreshSectorFlow() {
	if p.flowLoading {
		return
	}
	kind := p.flowKind
	p.flowLoading = true
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		items, err := p.marketSvc.SectorFlow(ctx, kind)
		core.Update(func() {
			p.flowLoading = false
			if err != nil {
				p.showAlert(kit.ToneDanger, "板块资金加载失败", err.Error())
				return
			}
			p.clearAlert()
			p.sectorFlows = items
		})
	}()
}

func (p *MarketPage) refreshETF() {
	if p.etfLoading {
		return
	}
	p.etfLoading = true
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		items, err := p.marketSvc.ETFRanking(ctx, 40)
		core.Update(func() {
			p.etfLoading = false
			if err != nil {
				p.showAlert(kit.ToneDanger, "ETF 排行加载失败", err.Error())
				return
			}
			p.clearAlert()
			p.etfItems = items
			rows := make([][]string, len(items))
			for i, it := range items {
				rows[i] = []string{
					it.Name + " " + market.DisplayCode(it.Symbol),
					fmt.Sprintf("%.3f", it.Price),
					fmt.Sprintf("%+.2f%%", it.ChangePct),
					fmt.Sprintf("%.2f", it.Amount),
					fmt.Sprintf("%.2f%%", it.Turnover),
				}
			}
			p.etfTable.SetRows(rows)
		})
	}()
}

func (p *MarketPage) refreshCurrent() {
	switch p.activeTab {
	case "news":
		p.refreshNews()
		p.refreshSentiment()
	case "flow":
		p.refreshSectorFlow()
	case "lhb":
		p.refreshSentiment()
	case "etf":
		p.refreshETF()
		p.refreshFunds()
	case "macro":
		p.refreshMacro()
	case "scan":
		p.runMarketScan()
	}
}

func (p *MarketPage) addFundWatch() {
	code := strings.TrimSpace(p.fundCodeIn.Value())
	if code == "" || p.db == nil {
		return
	}
	if err := p.db.AddFundWatch(code, "基金 "+code); err != nil {
		p.showAlert(kit.ToneDanger, "添加基金失败", err.Error())
		return
	}
	p.fundCodeIn.SetValue("")
	p.showAlert(kit.ToneSuccess, "已添加基金自选", code)
	p.refreshFunds()
}

func (p *MarketPage) refreshFunds() {
	if p.db == nil {
		return
	}
	items, err := p.db.ListFundWatchlist()
	if err != nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		var out []market.FundEstimate
		for _, f := range items {
			est, err := p.marketSvc.FundEstimate(ctx, f.Code)
			if err != nil {
				est = market.FundEstimate{Code: f.Code, Name: f.Name}
			}
			out = append(out, est)
		}
		core.Update(func() {
			p.fundEsts = out
		})
	}()
}

func (p *MarketPage) refreshMacro() {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		futs, _ := p.marketSvc.IndexFutures(ctx)
		pols, _ := p.marketSvc.PolicyAndCalendar(ctx)
		core.Update(func() {
			p.futuresList = futs
			p.policyEvents = pols
		})
	}()
}

func (p *MarketPage) runMarketScan() {
	if p.scanning {
		return
	}
	mode := p.scanMode
	pool := p.scanPool
	fundFilter := p.scanFundCheck
	var wl []scanner.PoolItem
	if pool == scanner.PoolWatchlist && p.db != nil {
		if items, err := p.db.ListWatchlist(); err == nil {
			for _, it := range items {
				wl = append(wl, scanner.PoolItem{Symbol: it.Symbol, Name: it.Name})
			}
		}
	}
	p.scanning = true
	p.showAlert(kit.ToneInfo, "全市场扫描中", "正在并发拉取 K 线、技术指标与基本面排雷…")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		hits := scanner.ScanWithOptions(ctx, p.marketSvc, scanner.ScanOptions{
			Mode:               mode,
			Pool:               pool,
			Watchlist:          wl,
			FilterFundamentals: fundFilter,
			ActiveCount:        50,
		})
		core.Update(func() {
			p.scanning = false
			p.scanHits = hits
			p.showAlert(kit.ToneSuccess, "扫描完成", fmt.Sprintf("本次共命中 %d 只标的", len(hits)))
		})
	}()
}

func (p *MarketPage) Render(cx *el.Context) el.Element {
	topBar := el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Child(
		p.tabGroup.Render(cx),
		kit.Button("刷新数据", p.refreshCurrent).Variant(kit.ButtonSecondary).Size(30).Render(cx),
	)

	var content el.Element
	switch p.activeTab {
	case "flow":
		content = p.renderSectorFlow(cx)
	case "lhb":
		content = p.renderLHB(cx)
	case "etf":
		content = p.renderETF(cx)
	case "macro":
		content = p.renderMacro(cx)
	case "scan":
		content = p.renderScanner(cx)
	default:
		content = p.renderNewsAndSentiment(cx)
	}

	return el.Div().HFull().Items(el.Stretch).P(16).Gap(12).Child(
		topBar,
		el.Div().Grow().MinH(el.Dp(0)).Items(el.Stretch).Child(content),
	)
}

func (p *MarketPage) renderNewsAndSentiment(cx *el.Context) el.Element {
	mc := ui.GetMarketColors(p.cfgMgr.Get().ColorScheme)

	// Top sentiment card (openmodu/modu/pkg/market_sentiment)
	sentCard := el.Div().P(16).Gap(10).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch)
	if p.sentiment == nil {
		lbl := "点击获取 A 股九分项市场情绪指数 (0-100)"
		if p.sentLoading {
			lbl = "正在采集九分项市场情绪数据…"
		}
		sentCard.Child(el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Child(
			el.Div().Gap(2).Child(
				el.Text("A 股市场情绪指数 · modu/market_sentiment").TextSize(14).Bold(),
				el.Text(lbl).TextSize(12).TextColor(theme.Muted),
			),
			kit.Button("计算情绪指数", p.refreshSentiment).Variant(kit.ButtonSecondary).Size(28).Render(cx),
		))
	} else {
		s := p.sentiment
		scoreCol := mc.Up
		if s.Score < 40 {
			scoreCol = mc.Down
		} else if s.Score < 60 {
			scoreCol = theme.PrimaryText
		}
		header := el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Child(
			el.Div().Row().Items(el.Center).Gap(12).Child(
				el.Text("A 股情绪指数").TextSize(14).Bold(),
				el.Text(fmt.Sprintf("%.1f", s.Score)).TextSize(24).Mono().Bold().TextColor(scoreCol),
				el.Div().Px(8).Py(2).Rounded(theme.RadiusSm).Bg(theme.Subtle).Child(
					el.Text(s.State).TextSize(12).Bold().TextColor(scoreCol),
				),
				el.Text("交易日 "+s.TradeDate).TextSize(11).Mono().TextColor(theme.Muted),
			),
			kit.Button("刷新情绪", p.refreshSentiment).Variant(kit.ButtonGhost).Size(26).Render(cx),
		)
		compRow := el.Div().Row().Gap(6)
		for i, c := range s.Components {
			if i >= 6 {
				break
			}
			compRow.Child(el.Div().Grow().P(6).Rounded(theme.RadiusSm).Bg(theme.Subtle).Gap(2).Child(
				el.Text(c.Name).TextSize(10).TextColor(theme.Muted),
				el.Text(fmt.Sprintf("%.0f", c.Score)).TextSize(13).Mono().Bold(),
			))
		}
		sentCard.Child(header, compRow)
	}

	// News filter + scrollable CLS telegraph list
	kw := strings.ToLower(strings.TrimSpace(p.newsFilter.Value()))
	newsList := el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).ScrollY().Pr(10).Gap(8).Items(el.Stretch)
	if len(p.newsItems) == 0 {
		msg := "暂无快讯数据，请点击「刷新数据」"
		if p.newsLoading {
			msg = "正在拉取财联社 7×24 实时电报…"
		}
		newsList.Child(el.Text(msg).TextSize(13).TextColor(theme.Muted).P(12))
	} else {
		matched := 0
		for _, item := range p.newsItems {
			it := item
			if kw != "" && !strings.Contains(strings.ToLower(it.Title+it.Content), kw) {
				continue
			}
			matched++
			isHot := it.Level == "A" || it.Level == "B"
			titleCol := theme.Text
			if isHot {
				titleCol = mc.Up
			}
			card := el.Div().P(14).Gap(6).Rounded(theme.RadiusMd).Bg(theme.Surface).Items(el.Stretch).Child(
				el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Gap(8).Child(
					el.Div().Row().Items(el.Center).Gap(8).Child(
						el.Text(it.Time).TextSize(11).Mono().TextColor(theme.PrimaryText),
						el.Text(it.Title).TextSize(13).Bold().TextColor(titleCol),
					),
					kit.Button("AI 解读", func() {
						if p.onAskDeepSeek != nil {
							p.onAskDeepSeek("请聚焦以下财经快讯本身，深度解读其核心要点、对相关行业/板块的传导逻辑、关注方向与主要风险点（无需查询我的自选股列表）：\n\n" + it.Content)
						}
					}).Variant(kit.ButtonGhost).Size(24).Render(cx),
				),
				el.Text(it.Content).TextSize(12).TextColor(theme.Muted),
			)
			newsList.Child(card)
		}
		if matched == 0 && kw != "" {
			newsList.Child(el.Text(fmt.Sprintf("未找到包含「%s」的快讯", kw)).TextSize(13).TextColor(theme.Muted).P(12))
		}
	}

	return el.Div().Grow().MinH(el.Dp(0)).Gap(10).Items(el.Stretch).Child(
		sentCard,
		el.Div().Row().Items(el.Center).Gap(10).Child(
			el.Text("财联社 7×24 快讯").TextSize(14).Bold(),
			el.Div().W(el.Dp(260)).Child(p.newsFilter.Render(cx)),
		),
		newsList,
	)
}

func (p *MarketPage) renderSectorFlow(cx *el.Context) el.Element {
	mc := ui.GetMarketColors(p.cfgMgr.Get().ColorScheme)

	bar := el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Child(
		p.flowKindGrp.Render(cx),
		el.Text("主力净流入 Top 10 vs 净流出 Top 10 (单位: 亿元)").TextSize(12).TextColor(theme.Muted),
	)

	if len(p.sectorFlows) == 0 {
		msg := "暂无板块资金流向数据"
		if p.flowLoading {
			msg = "正在拉取东方财富主力资金流向…"
		}
		return el.Div().Gap(12).Items(el.Stretch).Child(bar, el.Text(msg).TextSize(13).TextColor(theme.Muted).P(12))
	}

	topIn := p.sectorFlows[:min(10, len(p.sectorFlows))]
	var topOut []market.SectorFlow
	for i := len(p.sectorFlows) - 1; i >= max(0, len(p.sectorFlows)-10); i-- {
		if p.sectorFlows[i].NetInflow < 0 {
			topOut = append(topOut, p.sectorFlows[i])
		}
	}

	maxAbs := 1.0
	for _, s := range topIn {
		if a := math.Abs(s.NetInflow); a > maxAbs {
			maxAbs = a
		}
	}
	for _, s := range topOut {
		if a := math.Abs(s.NetInflow); a > maxAbs {
			maxAbs = a
		}
	}

	renderCol := func(title string, list []market.SectorFlow, inflow bool) el.Element {
		colBox := el.Div().Grow().P(16).Gap(8).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch).Child(
			el.Text(title).TextSize(14).Bold(),
		)
		barCol := mc.Up
		if !inflow {
			barCol = mc.Down
		}
		for _, s := range list {
			sec := s
			pctW := float32(math.Min(1.0, math.Abs(sec.NetInflow)/maxAbs)) * 140
			if pctW < 4 {
				pctW = 4
			}
			row := el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Py(4).Gap(8).OnClick(func() {
				if p.onAskDeepSeek != nil {
					p.onAskDeepSeek(fmt.Sprintf("请分析今日「%s」板块主力资金净流入 %+.2f 亿元、涨跌幅 %+.2f%%（领涨股 %s）背后的驱动逻辑与持续性。", sec.Name, sec.NetInflow, sec.ChangePct, sec.LeaderName))
				}
			}).Child(
				el.Div().W(el.Dp(120)).Child(el.Text(sec.Name).TextSize(12).Bold()),
				el.Div().W(el.Dp(145)).Row().Items(el.Center).Child(
					el.Div().W(el.Dp(pctW)).H(el.Dp(10)).Rounded(theme.RadiusSm).Bg(barCol),
				),
				el.Text(fmt.Sprintf("%+.2f亿", sec.NetInflow)).TextSize(12).Mono().Bold().TextColor(barCol),
				el.Text(fmt.Sprintf("%+.2f%%", sec.ChangePct)).TextSize(11).Mono().TextColor(mc.DeltaColor(sec.ChangePct)),
			)
			colBox.Child(row)
		}
		return colBox
	}

	return el.Div().Grow().MinH(el.Dp(0)).Gap(12).Items(el.Stretch).Child(
		bar,
		el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).ScrollY().Pr(10).Row().Gap(12).Items(el.Start).Child(
			renderCol("主力净流入 Top 10", topIn, true),
			renderCol("主力净流出 Top 10", topOut, false),
		),
	)
}

func (p *MarketPage) renderLHB(cx *el.Context) el.Element {
	mc := ui.GetMarketColors(p.cfgMgr.Get().ColorScheme)
	if p.sentiment == nil {
		return el.Div().P(20).Gap(10).Items(el.Start).Child(
			el.Text("龙虎榜与强势热点股").TextSize(16).Bold(),
			el.Text("点击下方按钮拉取当日龙虎榜席位与同花顺强势股数据。").TextSize(13).TextColor(theme.Muted),
			kit.Button("加载龙虎榜与热点", p.refreshSentiment).Size(30).Render(cx),
		)
	}

	lhbBox := el.Div().Grow().P(16).Gap(8).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch).Child(
		el.Text(fmt.Sprintf("龙虎榜明细 (%d 只)", len(p.sentiment.Dragon))).TextSize(14).Bold(),
	)
	for i, d := range p.sentiment.Dragon {
		if i >= 15 {
			break
		}
		item := d
		lhbBox.Child(el.Div().P(8).Rounded(theme.RadiusSm).Bg(theme.Bg).Row().Items(el.Center).Justify(el.SpaceBetween).OnClick(func() {
			if p.onOpenKLine != nil {
				p.onOpenKLine(item.Code, item.Name)
			}
		}).Child(
			el.Div().Gap(2).Child(
				el.Text(item.Name+" "+item.Code).TextSize(12).Bold(),
				el.Text(item.Reason).TextSize(11).TextColor(theme.Muted),
			),
			el.Div().Row().Items(el.Center).Gap(8).Child(
				el.Div().Items(el.End).Gap(2).Child(
					el.Text(fmt.Sprintf("%+.2f%%", item.ChangePct)).TextSize(12).Mono().Bold().TextColor(mc.DeltaColor(item.ChangePct)),
					el.Text(fmt.Sprintf("净买 %.0f万", item.NetBuyWan)).TextSize(11).Mono().TextColor(mc.DeltaColor(item.NetBuyWan)),
				),
				kit.Button("+自选", func() {
					if p.onAddWatch != nil {
						p.onAddWatch(item.Code, item.Name, market.MarketCN)
						p.showAlert(kit.ToneSuccess, "已加入自选", item.Name)
					}
				}).Variant(kit.ButtonGhost).Size(22).Render(cx),
			),
		))
	}

	hotBox := el.Div().Grow().P(16).Gap(8).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch).Child(
		el.Text(fmt.Sprintf("当日强势热点股 (%d 只)", len(p.sentiment.HotStocks))).TextSize(14).Bold(),
	)
	for i, h := range p.sentiment.HotStocks {
		if i >= 15 {
			break
		}
		item := h
		hotBox.Child(el.Div().P(8).Rounded(theme.RadiusSm).Bg(theme.Bg).Row().Items(el.Center).Justify(el.SpaceBetween).OnClick(func() {
			if p.onOpenKLine != nil {
				p.onOpenKLine(item.Code, item.Name)
			}
		}).Child(
			el.Div().Gap(2).Child(
				el.Text(item.Name+" "+item.Code).TextSize(12).Bold(),
				el.Text(item.Reason).TextSize(11).TextColor(theme.Muted),
			),
			el.Div().Row().Items(el.Center).Gap(8).Child(
				el.Text(fmt.Sprintf("%+.2f%%", item.ChangePct)).TextSize(12).Mono().Bold().TextColor(mc.DeltaColor(item.ChangePct)),
				kit.Button("+自选", func() {
					if p.onAddWatch != nil {
						p.onAddWatch(item.Code, item.Name, market.MarketCN)
						p.showAlert(kit.ToneSuccess, "已加入自选", item.Name)
					}
				}).Variant(kit.ButtonGhost).Size(22).Render(cx),
			),
		))
	}

	return el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).ScrollY().Pr(10).Row().Gap(12).Items(el.Start).Child(lhbBox, hotBox)
}

func (p *MarketPage) renderETF(cx *el.Context) el.Element {
	mc := ui.GetMarketColors(p.cfgMgr.Get().ColorScheme)

	etfBox := el.Div().Grow().MinH(el.Dp(0)).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch).Child(
		p.etfTable.Render(cx),
	)

	fundBox := el.Div().W(el.Dp(320)).P(14).Gap(10).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch).Child(
		el.Text("场外公募基金自选估值").TextSize(14).Bold(),
		el.Div().Row().Gap(6).Child(
			el.Div().Grow().Child(p.fundCodeIn.Render(cx)),
			kit.Button("添加", p.addFundWatch).Variant(kit.ButtonSecondary).Size(30).Render(cx),
		),
	)
	fundList := el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).ScrollY().Pr(10).Gap(6).Items(el.Stretch)
	for _, f := range p.fundEsts {
		item := f
		col := mc.DeltaColor(item.EstPct)
		fundList.Child(el.Div().Px(10).Py(8).Rounded(theme.RadiusSm).Bg(theme.Bg).Row().Items(el.Center).Justify(el.SpaceBetween).Child(
			el.Div().Gap(2).Child(
				el.Text(item.Name).TextSize(12).Bold(),
				el.Text(item.Code+" · 净值 "+fmt.Sprintf("%.4f", item.Nav)).TextSize(10).Mono().TextColor(theme.Muted),
			),
			el.Div().Row().Items(el.Center).Gap(6).Child(
				el.Text(fmt.Sprintf("%+.2f%%", item.EstPct)).TextSize(12).Mono().Bold().TextColor(col),
				kit.Button("", func() {
					if p.db != nil {
						_ = p.db.DeleteFundWatch(item.Code)
						p.refreshFunds()
					}
				}).Icon(kit.IconTrash).Variant(kit.ButtonGhost).Size(20).Render(cx),
			),
		))
	}
	fundBox.Child(fundList)

	return el.Div().Grow().MinH(el.Dp(0)).Row().Gap(16).Items(el.Stretch).Child(etfBox, fundBox)
}

func (p *MarketPage) renderMacro(cx *el.Context) el.Element {
	mc := ui.GetMarketColors(p.cfgMgr.Get().ColorScheme)

	futCard := el.Div().P(16).Gap(10).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch).Child(
		el.Text("股指期货 vs 现货基差 (IF / IH / IC / IM)").TextSize(14).Bold(),
	)
	futRow := el.Div().Row().Gap(10)
	for _, f := range p.futuresList {
		col := mc.DeltaColor(f.ChangePct)
		basisCol := mc.DeltaColor(f.Basis)
		futRow.Child(el.Div().Grow().P(12).Gap(4).Rounded(theme.RadiusMd).Bg(theme.Bg).Items(el.Stretch).Child(
			el.Text(f.Name).TextSize(12).Bold(),
			el.Text(fmt.Sprintf("%.2f (%+.2f%%)", f.Price, f.ChangePct)).TextSize(14).Mono().Bold().TextColor(col),
			el.Text(fmt.Sprintf("现货 %.2f · 基差 %+.2f", f.SpotPrice, f.Basis)).TextSize(11).Mono().TextColor(basisCol),
		))
	}
	futCard.Child(futRow)

	polCard := el.Div().Grow().MinH(el.Dp(0)).P(16).Gap(10).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch).Child(
		el.Text("部委政策新闻与宏观投资日历").TextSize(14).Bold(),
	)
	polList := el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).ScrollY().Pr(10).Gap(6).Items(el.Stretch)
	for _, ev := range p.policyEvents {
		item := ev
		polList.Child(el.Div().Px(10).Py(8).Rounded(theme.RadiusSm).Bg(theme.Bg).Row().Items(el.Center).Justify(el.SpaceBetween).Gap(8).OnClick(func() {
			if p.onAskDeepSeek != nil {
				p.onAskDeepSeek("请聚焦以下政策/宏观事件本身，分析其对相关行业板块的潜在影响与风险点（无需查询我的自选股列表）：\n\n" + item.Title)
			}
		}).Child(
			el.Div().Row().Items(el.Center).Gap(8).Child(
				el.Text(item.Time).TextSize(11).Mono().TextColor(theme.PrimaryText),
				el.Text("["+item.Category+"]").TextSize(11).TextColor(theme.Muted),
				el.Text(item.Title).TextSize(12),
			),
			el.Text("解读 →").TextSize(11).TextColor(theme.Muted),
		))
	}
	polCard.Child(polList)

	return el.Div().Grow().MinH(el.Dp(0)).Gap(12).Items(el.Stretch).Child(futCard, polCard)
}

func (p *MarketPage) renderScanner(cx *el.Context) el.Element {
	mc := ui.GetMarketColors(p.cfgMgr.Get().ColorScheme)

	scanBtnLbl := "开始扫描"
	if p.scanning {
		scanBtnLbl = "扫描中…"
	}
	fundBtnLbl := "基本面排雷: 开"
	if !p.scanFundCheck {
		fundBtnLbl = "基本面排雷: 关"
	}
	bar := el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Gap(8).Child(
		el.Div().Row().Items(el.Center).Gap(8).Child(
			p.scanModeGrp.Render(cx),
			p.scanPoolGrp.Render(cx),
		),
		el.Div().Row().Items(el.Center).Gap(6).Child(
			kit.Button(fundBtnLbl, func() { p.scanFundCheck = !p.scanFundCheck }).Variant(kit.ButtonGhost).Size(30).Render(cx),
			kit.Button(scanBtnLbl, p.runMarketScan).Size(30).Render(cx),
		),
	)

	box := el.Div().Grow().MinH(el.Dp(0)).P(14).Gap(8).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch)
	list := el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).ScrollY().Pr(10).Gap(6).Items(el.Stretch)
	if len(p.scanHits) == 0 {
		msg := "点击「开始扫描」对核心活跃标的池执行多指标共振 / 神奇九转 / 背离 / MASS 反转扫描"
		if p.scanning {
			msg = "正在并发拉取 K 线并计算技术指标…"
		}
		list.Child(el.Text(msg).TextSize(13).TextColor(theme.Muted).P(12))
	} else {
		for _, h := range p.scanHits {
			hit := h
			col := mc.Up
			if hit.Direction == "sell" {
				col = mc.Down
			} else if hit.Direction == "mass" {
				col = theme.RGB(0xF59E0B)
			}
			list.Child(el.Div().Px(12).Py(8).Rounded(theme.RadiusSm).Bg(theme.Bg).Row().Items(el.Center).Justify(el.SpaceBetween).OnClick(func() {
				if p.onOpenKLine != nil {
					p.onOpenKLine(hit.Symbol, hit.Name)
				}
			}).Child(
				el.Div().Row().Items(el.Center).Gap(10).Child(
					el.Text(hit.Name).TextSize(13).Bold(),
					el.Text(market.DisplayCode(hit.Symbol)).TextSize(11).Mono().TextColor(theme.Muted),
					el.Text(hit.Signal).TextSize(12).TextColor(col),
					el.Text(func() string {
						if hit.FundamentalScore > 0 {
							if hit.RiskNote != "" {
								return fmt.Sprintf("基本面 %d分 · %s", hit.FundamentalScore, hit.RiskNote)
							}
							return fmt.Sprintf("基本面 %d分", hit.FundamentalScore)
						}
						return ""
					}()).TextSize(11).TextColor(theme.Muted),
				),
				el.Div().Row().Items(el.Center).Gap(10).Child(
					el.Text(fmt.Sprintf("%.2f", hit.Price)).TextSize(12).Mono().Bold(),
					el.Text(fmt.Sprintf("%+.2f%%", hit.ChangePct)).TextSize(12).Mono().TextColor(mc.DeltaColor(hit.ChangePct)),
					kit.Button("+自选", func() {
						if p.onAddWatch != nil {
							p.onAddWatch(hit.Symbol, hit.Name, "")
							p.showAlert(kit.ToneSuccess, "已加入自选", hit.Name)
						}
					}).Variant(kit.ButtonGhost).Size(22).Render(cx),
				),
			))
		}
	}
	box.Child(list)
	return el.Div().Grow().MinH(el.Dp(0)).Gap(12).Items(el.Stretch).Child(bar, box)
}
