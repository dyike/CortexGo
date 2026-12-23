package views

import (
	"context"
	"fmt"
	"image/color"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dyike/keel/ui/core"
	"github.com/dyike/keel/ui/el"
	"github.com/dyike/keel/ui/kit"
	"github.com/dyike/keel/ui/theme"

	"github.com/dyike/CortexGo/internal/config"
	"github.com/dyike/CortexGo/internal/livetrade"
	"github.com/dyike/CortexGo/internal/market"
	"github.com/dyike/CortexGo/internal/storage"
	"github.com/dyike/CortexGo/internal/ui"
)

type watchDeskEntry struct {
	Symbol    string
	Name      string
	Market    string
	GroupName string
	CostPrice float64
	Shares    float64
	Starred   bool
	LiveSub   bool
}

// WatchKLinePage unifies the user's watchlist, AI Live Room subscribed pool, and full
// multi-period interactive K-line analysis into one cohesive desktop trading workspace.
type WatchKLinePage struct {
	db        *storage.DB
	marketSvc *market.Service
	cfgMgr    *config.Manager
	liveEng   *livetrade.Engine

	onOpenSearch func()
	onOpenAgent  func(symbol, name string)
	toast        ToastFunc

	kline      *KLinePage
	listOpen   bool
	showPosBox bool

	activeFilter string // "all" | "live" | "CN" | "HK" | "US" | "ETF"
	sortSelect   *kit.SelectView
	sortMode     string // "default" | "pct_desc" | "pct_asc" | "amt_desc"

	groupInput  *kit.InputView
	costInput   *kit.InputView
	sharesInput *kit.InputView

	items       []storage.WatchItem
	entries     []watchDeskEntry
	quotes      map[string]market.Quote
	selectedSym string
	loading     bool
}

// NewWatchKLinePage constructs the unified Watchlist + AI Subscription Pool + K-Line workspace.
func NewWatchKLinePage(
	db *storage.DB,
	marketSvc *market.Service,
	cfgMgr *config.Manager,
	liveEng *livetrade.Engine,
	onOpenSearch func(),
	onOpenAgent func(symbol, name string),
	toast ToastFunc,
) *WatchKLinePage {
	p := &WatchKLinePage{
		db:           db,
		marketSvc:    marketSvc,
		cfgMgr:       cfgMgr,
		liveEng:      liveEng,
		onOpenSearch: onOpenSearch,
		onOpenAgent:  onOpenAgent,
		toast:        toast,
		listOpen:     true,
		activeFilter: "all",
		sortMode:     "default",
		quotes:       make(map[string]market.Quote),
		groupInput:   kit.Input("").Placeholder("分组名"),
		costInput:    kit.Input("").Placeholder("成本价"),
		sharesInput:  kit.Input("").Placeholder("持股数"),
	}

	p.groupInput.OnSubmit(func(string) { p.saveSelectedPosition() })
	p.costInput.OnSubmit(func(string) { p.saveSelectedPosition() })
	p.sharesInput.OnSubmit(func(string) { p.saveSelectedPosition() })

	p.sortSelect = kit.Select("", "默认排序", "涨幅↓", "涨幅↑", "成交额↓").OnChange(func(s string) {
		switch s {
		case "涨幅↓":
			p.sortMode = "pct_desc"
		case "涨幅↑":
			p.sortMode = "pct_asc"
		case "成交额↓":
			p.sortMode = "amt_desc"
		default:
			p.sortMode = "default"
		}
		p.rebuildEntries()
	})
	p.sortSelect.SetValue("默认排序")

	p.kline = NewKLinePage(
		marketSvc,
		cfgMgr,
		onOpenSearch,
		func(symbol, name, mkt string) bool {
			if p.HasSymbol(symbol) {
				p.RemoveSymbol(symbol)
				return false
			}
			p.AddSymbol(symbol, name, mkt)
			return true
		},
		p.HasSymbol,
		onOpenAgent,
		toast,
	)
	p.kline.SetListToggle(
		func() bool { return p.listOpen },
		func() { p.listOpen = !p.listOpen },
	)
	if liveEng != nil {
		p.kline.SetLiveSubscriptionCallbacks(
			liveEng.IsLiveSubscribed,
			func(symbol string) (bool, error) {
				added, err := liveEng.ToggleLiveSubscription(symbol)
				if err == nil {
					p.rebuildEntries()
					p.RefreshQuotes()
				}
				return added, err
			},
		)
		liveEng.OnChange(func() {
			core.Update(func() {
				p.rebuildEntries()
			})
		})
	}

	p.reloadFromDB()
	if len(p.entries) > 0 {
		p.selectEntry(p.entries[0])
	}
	p.RefreshQuotes()
	return p
}

// HasSymbol reports whether a canonical symbol is starred in the user's SQLite watchlist.
func (p *WatchKLinePage) HasSymbol(symbol string) bool {
	canon, _ := market.NormalizeSymbol(symbol)
	for _, it := range p.items {
		if it.Symbol == canon {
			return true
		}
	}
	return false
}

// AddSymbol stars a symbol in the SQLite watchlist and immediately focuses it in K-line.
func (p *WatchKLinePage) AddSymbol(symbol, name, mkt string) {
	canon, normMkt := market.NormalizeSymbol(symbol)
	if canon == "" {
		return
	}
	if mkt == "" {
		mkt = normMkt
	}
	if name == "" {
		if n := livetrade.LookupSymbolName(canon); n != "" {
			name = n
		} else {
			name = market.DisplayCode(canon)
		}
	}
	_ = p.db.UpsertWatchItem(storage.WatchItem{
		Symbol: canon,
		Name:   name,
		Market: mkt,
	})
	p.reloadFromDB()
	p.LoadSymbol(canon, name)
	p.RefreshQuotes()
	emitToast(p.toast, kit.ToneSuccess, "已加入自选", fmt.Sprintf("%s (%s)", name, market.DisplayCode(canon)))
}

// RemoveSymbol removes a symbol from the SQLite watchlist.
func (p *WatchKLinePage) RemoveSymbol(symbol string) {
	canon, _ := market.NormalizeSymbol(symbol)
	_ = p.db.DeleteWatchItem(canon)
	p.reloadFromDB()
	emitToast(p.toast, kit.ToneInfo, "已移出自选", market.DisplayCode(canon))
}

// LoadSymbol switches the active symbol in the unified workspace and loads its full K-line.
func (p *WatchKLinePage) LoadSymbol(symbol, name string) {
	canon, _ := market.NormalizeSymbol(symbol)
	if canon == "" {
		return
	}
	if name == "" {
		name = p.resolveName(canon)
	}
	p.selectedSym = canon
	p.syncPositionInputs(canon)
	p.kline.LoadSymbol(canon, name)
}

// RefreshLive refreshes the currently focused K-line symbol and watchlist quotes.
func (p *WatchKLinePage) RefreshLive() {
	p.kline.RefreshLive()
}

// RefreshQuotes refreshes live quotes for all starred and AI-subscribed symbols.
func (p *WatchKLinePage) RefreshQuotes() {
	syms := p.allQuoteSymbols()
	if len(syms) == 0 || p.loading {
		return
	}
	p.loading = true
	go func(targets []string) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		quotes, err := p.marketSvc.Quotes(ctx, targets)
		core.Update(func() {
			p.loading = false
			if err != nil {
				return
			}
			for k, q := range quotes {
				p.quotes[k] = q
				if q.Name != "" {
					livetrade.RegisterSymbolName(k, q.Name)
				}
			}
			p.rebuildEntries()
		})
	}(syms)
}

func (p *WatchKLinePage) reloadFromDB() {
	items, _ := p.db.ListWatchlist()
	p.items = items
	p.rebuildEntries()
}

func (p *WatchKLinePage) allQuoteSymbols() []string {
	seen := make(map[string]bool, len(p.items)+16)
	out := make([]string, 0, len(p.items)+16)
	for _, it := range p.items {
		if it.Symbol != "" && !seen[it.Symbol] {
			seen[it.Symbol] = true
			out = append(out, it.Symbol)
		}
	}
	if p.liveEng != nil {
		for _, s := range p.liveEng.AllLiveSubscribedSymbols() {
			if s != "" && !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	return out
}

func (p *WatchKLinePage) resolveName(canon string) string {
	if q, ok := p.quotes[canon]; ok && q.Name != "" {
		return q.Name
	}
	for _, it := range p.items {
		if it.Symbol == canon && it.Name != "" {
			return it.Name
		}
	}
	if n := livetrade.LookupSymbolName(canon); n != "" {
		return n
	}
	return market.DisplayCode(canon)
}

func (p *WatchKLinePage) rebuildEntries() {
	liveSet := make(map[string]bool)
	var liveSyms []string
	if p.liveEng != nil {
		liveSyms = p.liveEng.AllLiveSubscribedSymbols()
		for _, s := range liveSyms {
			liveSet[s] = true
		}
	}

	starMap := make(map[string]storage.WatchItem, len(p.items))
	for _, it := range p.items {
		starMap[it.Symbol] = it
	}

	entries := make([]watchDeskEntry, 0, len(p.items)+len(liveSyms))
	added := make(map[string]bool)

	if p.activeFilter == "live" {
		for _, sym := range liveSyms {
			_, mkt := market.NormalizeSymbol(sym)
			e := watchDeskEntry{
				Symbol:  sym,
				Name:    p.resolveName(sym),
				Market:  mkt,
				LiveSub: true,
			}
			if it, ok := starMap[sym]; ok {
				e.Starred = true
				e.GroupName = it.GroupName
				e.CostPrice = it.CostPrice
				e.Shares = it.Shares
				if it.Market != "" {
					e.Market = it.Market
				}
			}
			entries = append(entries, e)
			added[sym] = true
		}
	} else {
		for _, it := range p.items {
			if p.activeFilter != "all" && it.Market != p.activeFilter {
				continue
			}
			entries = append(entries, watchDeskEntry{
				Symbol:    it.Symbol,
				Name:      p.resolveName(it.Symbol),
				Market:    it.Market,
				GroupName: it.GroupName,
				CostPrice: it.CostPrice,
				Shares:    it.Shares,
				Starred:   true,
				LiveSub:   liveSet[it.Symbol],
			})
			added[it.Symbol] = true
		}
		// Include AI-subscribed symbols in matching market filters ("all", "US", "HK") so nothing is hidden
		for _, sym := range liveSyms {
			if added[sym] {
				continue
			}
			_, mkt := market.NormalizeSymbol(sym)
			if p.activeFilter != "all" && mkt != p.activeFilter {
				continue
			}
			entries = append(entries, watchDeskEntry{
				Symbol:  sym,
				Name:    p.resolveName(sym),
				Market:  mkt,
				LiveSub: true,
			})
			added[sym] = true
		}
	}

	switch p.sortMode {
	case "pct_desc":
		sort.SliceStable(entries, func(i, j int) bool {
			return p.quoteFor(entries[i].Symbol).ChangePct > p.quoteFor(entries[j].Symbol).ChangePct
		})
	case "pct_asc":
		sort.SliceStable(entries, func(i, j int) bool {
			return p.quoteFor(entries[i].Symbol).ChangePct < p.quoteFor(entries[j].Symbol).ChangePct
		})
	case "amt_desc":
		sort.SliceStable(entries, func(i, j int) bool {
			return p.quoteFor(entries[i].Symbol).Amount > p.quoteFor(entries[j].Symbol).Amount
		})
	}
	p.entries = entries
}

func (p *WatchKLinePage) quoteFor(canon string) market.Quote {
	if q, ok := p.quotes[canon]; ok && q.Price > 0 {
		return q
	}
	if p.liveEng != nil {
		snap := p.liveEng.SnapshotState()
		if lq, ok := snap.Quotes[canon]; ok && lq.Last.IsPositive() {
			lastF, _ := lq.Last.Float64()
			prevF, _ := lq.PrevClose.Float64()
			return market.Quote{
				Symbol:    canon,
				Price:     lastF,
				PrevClose: prevF,
				Change:    lastF - prevF,
				ChangePct: lq.ChangePct(),
			}
		}
	}
	return market.Quote{}
}

func (p *WatchKLinePage) selectEntry(e watchDeskEntry) {
	p.LoadSymbol(e.Symbol, e.Name)
}

func (p *WatchKLinePage) syncPositionInputs(canon string) {
	for _, it := range p.items {
		if it.Symbol == canon {
			p.groupInput.SetValue(it.GroupName)
			if it.CostPrice > 0 {
				p.costInput.SetValue(strconv.FormatFloat(it.CostPrice, 'f', -1, 64))
			} else {
				p.costInput.SetValue("")
			}
			if it.Shares > 0 {
				p.sharesInput.SetValue(strconv.FormatFloat(it.Shares, 'f', -1, 64))
			} else {
				p.sharesInput.SetValue("")
			}
			return
		}
	}
	p.groupInput.SetValue("")
	p.costInput.SetValue("")
	p.sharesInput.SetValue("")
}

func (p *WatchKLinePage) saveSelectedPosition() {
	if p.selectedSym == "" || !p.HasSymbol(p.selectedSym) {
		return
	}
	cost, _ := strconv.ParseFloat(strings.TrimSpace(p.costInput.Value()), 64)
	shares, _ := strconv.ParseFloat(strings.TrimSpace(p.sharesInput.Value()), 64)
	grp := strings.TrimSpace(p.groupInput.Value())
	if cost < 0 {
		cost = 0
	}
	if shares < 0 {
		shares = 0
	}
	if err := p.db.UpdateWatchPosition(p.selectedSym, grp, cost, shares); err != nil {
		emitToast(p.toast, kit.ToneDanger, "保存持仓失败", err.Error())
		return
	}
	p.reloadFromDB()
	emitToast(p.toast, kit.ToneSuccess, "已更新持仓与分组", market.DisplayCode(p.selectedSym))
}

// Render renders the unified two-pane Watchlist + AI Subscription Pool + K-Line workspace.
func (p *WatchKLinePage) Render(cx *el.Context) el.Element {
	rightPane := el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch).Child(
		p.kline.Render(cx),
	)

	root := el.Div().HFull().Bg(theme.Bg).P(12).Row().Gap(10).Items(el.Stretch)
	if p.listOpen {
		root.Child(p.renderLeftRail(cx))
	}
	root.Child(rightPane)
	return root
}

func (p *WatchKLinePage) renderLeftRail(cx *el.Context) el.Element {
	scheme := p.cfgMgr.Get().ColorScheme
	mc := ui.GetMarketColors(scheme)
	privacy := p.cfgMgr.Get().PrivacyMode

	liveCount := 0
	if p.liveEng != nil {
		liveCount = len(p.liveEng.AllLiveSubscribedSymbols())
	}

	topHeader := el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Gap(6).Child(
		el.Div().Row().Items(el.Center).Gap(6).Child(
			el.Text("标的池").TextSize(14).Bold().MaxLines(1).NoShrink().TextColor(theme.Text),
			el.Text(fmt.Sprintf("%d", len(p.entries))).TextSize(11).Mono().MaxLines(1).TextColor(theme.Muted),
		),
		el.Div().Row().Items(el.Center).Gap(4).NoShrink().Child(
			kit.Button("刷新", p.RefreshQuotes).Loading(p.loading).Variant(kit.ButtonGhost).Size(24).Render(cx),
			kit.Button("+ 标的", func() {
				if p.onOpenSearch != nil {
					p.onOpenSearch()
				}
			}).Variant(kit.ButtonSecondary).Size(24).Render(cx),
		),
	)

	// Compact filter pills including unified "AI订阅" pool
	filterDefs := []struct {
		id    string
		label string
	}{
		{"all", "全部"},
		{"live", fmt.Sprintf("AI订阅(%d)", liveCount)},
		{market.MarketCN, "A股"},
		{market.MarketHK, "港股"},
		{market.MarketUS, "美股"},
		{market.MarketETF, "ETF"},
	}
	filterStrip := el.Div().Row().Wrap().Items(el.Center).Gap(4)
	for _, f := range filterDefs {
		fid := f.id
		active := p.activeFilter == fid
		bg := theme.Subtle
		fg := theme.Muted
		if active {
			bg = theme.Primary
			fg = theme.RGB(0xFFFFFF)
		}
		pill := el.Div().Px(7).Py(3).Rounded(theme.RadiusSm).Bg(bg).Focusable(false).NoShrink().
			OnClick(func() {
				p.activeFilter = fid
				p.rebuildEntries()
			}).Child(el.Text(f.label).TextSize(10).Bold().MaxLines(1).NoShrink().TextColor(fg))
		if !active {
			pill.Hover(func(st *el.Style) { st.Bg(theme.Highlight) })
		}
		filterStrip.Child(pill)
	}

	sortBar := el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Gap(6).Child(
		el.Div().W(el.Dp(108)).Child(p.sortSelect.Render(cx)),
		el.Text("点击即看K线").TextSize(10).MaxLines(1).TextColor(theme.Muted),
	)

	list := el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).ScrollY().Pr(6).Gap(4).Items(el.Stretch)
	accentBorder := color.NRGBA{R: theme.Primary.R, G: theme.Primary.G, B: theme.Primary.B, A: 0x70}
	if len(p.entries) == 0 {
		list.Child(el.Div().Py(28).Items(el.Center).Child(
			el.Text("当前筛选下暂无标的").TextSize(12).TextColor(theme.Muted),
		))
	} else {
		for _, entry := range p.entries {
			ent := entry
			q := p.quoteFor(ent.Symbol)
			selected := ent.Symbol == p.selectedSym
			deltaCol := mc.DeltaColor(q.Change)

			bg := theme.Subtle
			rowBorder := theme.Border
			if selected {
				bg = theme.Highlight
				rowBorder = accentBorder
			}

			metaRow := el.Div().Row().Items(el.Center).Gap(4).Child(
				el.Text(market.DisplayCode(ent.Symbol)).TextSize(10).Mono().MaxLines(1).NoShrink().TextColor(theme.Muted),
			)
			if ent.LiveSub {
				metaRow.Child(
					el.Div().Px(4).Py(1).Rounded(theme.RadiusSm).Bg(theme.Highlight).NoShrink().Child(
						el.Text("AI").TextSize(9).Bold().MaxLines(1).NoShrink().TextColor(theme.PrimaryText),
					),
				)
			}
			if ent.Shares > 0 && !privacy {
				metaRow.Child(
					el.Text("持仓").TextSize(9).MaxLines(1).NoShrink().TextColor(theme.Muted),
				)
			}

			pctTxt := "—"
			if q.Price > 0 {
				pctTxt = fmt.Sprintf("%+.2f%%", q.ChangePct)
			}

			row := el.Div().Px(9).Py(7).Rounded(theme.RadiusMd).Bg(bg).Border(1, rowBorder).
				Focusable(false).Row().Items(el.Center).Justify(el.SpaceBetween).Gap(6).
				OnClick(func() { p.selectEntry(ent) }).Child(
				el.Div().Grow().MinW(el.Dp(0)).Gap(2).Child(
					el.Text(ent.Name).TextSize(12).Bold().MaxLines(1).TextColor(theme.Text),
					metaRow,
				),
				el.Div().NoShrink().Items(el.End).Gap(2).Child(
					el.Text(formatPriceOrDash(q.Price)).TextSize(12).Mono().Bold().MaxLines(1).TextColor(deltaCol),
					el.Text(pctTxt).TextSize(10).Mono().Bold().MaxLines(1).TextColor(deltaCol),
				),
			)
			if !selected {
				row.Hover(func(st *el.Style) { st.Bg(theme.SubtleHover) })
			}
			list.Child(row)
		}
	}

	rail := el.Div().W(el.Dp(274)).NoShrink().MinH(el.Dp(0)).P(10).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Gap(8).Items(el.Stretch).Child(
		topHeader,
		filterStrip,
		sortBar,
		list,
	)

	// Collapsible compact position/group editor for the currently selected starred symbol
	if p.selectedSym != "" && p.HasSymbol(p.selectedSym) {
		chev := kit.IconChevronRight
		if p.showPosBox {
			chev = kit.IconChevronDown
		}
		rail.Child(
			el.Div().H(el.Dp(1)).Bg(theme.Border),
			el.Div().Pt(2).Row().Items(el.Center).Justify(el.SpaceBetween).Focusable(false).OnClick(func() {
				p.showPosBox = !p.showPosBox
			}).Child(
				el.Div().Row().Items(el.Center).Gap(4).Child(
					kit.Icon(chev).Size(12).Color(theme.Muted).Render(cx),
					el.Text("持仓成本与分组").TextSize(11).Bold().TextColor(theme.Muted),
				),
				el.Text(market.DisplayCode(p.selectedSym)).TextSize(10).Mono().TextColor(theme.Muted),
			),
		)
		if p.showPosBox {
			if privacy {
				rail.Child(el.Text("隐私模式已开启 (⌘⇧H)").TextSize(11).TextColor(theme.Muted))
			} else {
				rail.Child(
					el.Div().Row().Gap(6).Items(el.Center).Child(
						el.Div().Grow().MinW(el.Dp(0)).Child(p.costInput.Render(cx)),
						el.Div().Grow().MinW(el.Dp(0)).Child(p.sharesInput.Render(cx)),
					),
					el.Div().Row().Gap(6).Items(el.Center).Child(
						el.Div().Grow().MinW(el.Dp(0)).Child(p.groupInput.Render(cx)),
						kit.Button("保存", p.saveSelectedPosition).Variant(kit.ButtonSecondary).Size(26).Render(cx),
					),
				)
			}
		}
	}

	return rail
}
