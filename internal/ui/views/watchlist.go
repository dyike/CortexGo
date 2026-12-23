package views

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dyike/keel/ui/core"
	"github.com/dyike/keel/ui/el"
	"github.com/dyike/keel/ui/kit"
	"github.com/dyike/keel/ui/theme"

	"github.com/dyike/CortexGo/internal/config"
	"github.com/dyike/CortexGo/internal/market"
	"github.com/dyike/CortexGo/internal/storage"
	"github.com/dyike/CortexGo/internal/ui"
	"github.com/dyike/CortexGo/internal/ui/chart"
)

// WatchlistView displays the user's followed stocks/ETFs with a live detail drawer.
type WatchlistView struct {
	db        *storage.DB
	marketSvc *market.Service
	cfgMgr    *config.Manager

	onOpenKLine  func(symbol, name string)
	onOpenSearch func()
	onOpenAgent  func(symbol, name string)

	filterGroup *kit.ToggleGroupView
	activeMkt   string // "全部" | "CN" | "HK" | "US" | "ETF"
	groupSelect *kit.SelectView
	activeGroup string
	sortSelect  *kit.SelectView
	sortMode    string // "default" | "pct_desc" | "pct_asc" | "amt_desc"
	groupInput  *kit.InputView
	costInput   *kit.InputView
	sharesInput *kit.InputView
	table       *kit.TableView

	items         []storage.WatchItem
	filtered      []storage.WatchItem
	quotes        map[string]market.Quote
	chipsCache    map[string]market.ShareholderInfo
	selectedSym   string
	intradayPts   []market.IntradayPoint
	intradayPrev  float64
	intradaySym   string
	lastRefreshed time.Time
	loading       bool
	toast         ToastFunc
}

// NewWatchlistView constructs the WatchlistView.
func NewWatchlistView(
	db *storage.DB,
	marketSvc *market.Service,
	cfgMgr *config.Manager,
	onOpenKLine func(symbol, name string),
	onOpenSearch func(),
	onOpenAgent func(symbol, name string),
	toast ToastFunc,
) *WatchlistView {
	v := &WatchlistView{
		db:           db,
		marketSvc:    marketSvc,
		cfgMgr:       cfgMgr,
		onOpenKLine:  onOpenKLine,
		onOpenSearch: onOpenSearch,
		onOpenAgent:  onOpenAgent,
		activeMkt:    "全部",
		activeGroup:  "全部分组",
		sortMode:     "default",
		quotes:       make(map[string]market.Quote),
		chipsCache:   make(map[string]market.ShareholderInfo),
		groupInput:   kit.Input("").Placeholder("分组名 (如 核心持仓)"),
		costInput:    kit.Input("").Placeholder("成本价"),
		sharesInput:  kit.Input("").Placeholder("持股数"),
		toast:        toast,
	}

	v.groupInput.OnSubmit(func(string) { v.saveSelectedPosition() })
	v.costInput.OnSubmit(func(string) { v.saveSelectedPosition() })
	v.sharesInput.OnSubmit(func(string) { v.saveSelectedPosition() })

	groups, _ := db.ListWatchGroups()
	groupOpts := append([]string{"全部分组"}, groups...)
	v.groupSelect = kit.Select("", groupOpts...).OnChange(func(g string) {
		v.activeGroup = g
		v.rebuildRows()
	})
	v.groupSelect.SetValue("全部分组")

	v.sortSelect = kit.Select("", "默认排序", "涨幅↓", "涨幅↑", "成交额↓").OnChange(func(s string) {
		switch s {
		case "涨幅↓":
			v.sortMode = "pct_desc"
		case "涨幅↑":
			v.sortMode = "pct_asc"
		case "成交额↓":
			v.sortMode = "amt_desc"
		default:
			v.sortMode = "default"
		}
		v.rebuildRows()
	})
	v.sortSelect.SetValue("默认排序")

	v.filterGroup = kit.ToggleGroup("全部", "A股", "港股", "美股", "ETF").OnChange(func(vals []string) {
		if len(vals) == 0 {
			return
		}
		switch vals[0] {
		case "A股":
			v.activeMkt = market.MarketCN
		case "港股":
			v.activeMkt = market.MarketHK
		case "美股":
			v.activeMkt = market.MarketUS
		case "ETF":
			v.activeMkt = market.MarketETF
		default:
			v.activeMkt = "全部"
		}
		v.rebuildRows()
	})
	v.filterGroup.SetValue("全部")

	v.table = kit.Table(
		kit.Col("名称 / 代码").Flex(1.8).Cell(func(_ *el.Context, row int) el.Element {
			if row < 0 || row >= len(v.filtered) {
				return el.Text("—")
			}
			it := v.filtered[row]
			name := it.Name
			if q, ok := v.quotes[it.Symbol]; ok && q.Name != "" {
				name = q.Name
			}
			return el.Div().Gap(2).Child(
				el.Text(name).TextSize(13).Bold(),
				el.Text(market.DisplayCode(it.Symbol)).TextSize(11).Mono().TextColor(theme.Muted),
			)
		}),
		kit.Col("现价").Width(96).Numeric().Cell(func(_ *el.Context, row int) el.Element {
			mc := ui.GetMarketColors(v.cfgMgr.Get().ColorScheme)
			if row < 0 || row >= len(v.filtered) {
				return el.Text("—")
			}
			q := v.quotes[v.filtered[row].Symbol]
			return el.Text(formatPriceOrDash(q.Price)).TextSize(13).Mono().Bold().TextColor(mc.DeltaColor(q.Change))
		}),
		kit.Col("涨跌幅").Width(96).Numeric().Cell(func(_ *el.Context, row int) el.Element {
			mc := ui.GetMarketColors(v.cfgMgr.Get().ColorScheme)
			if row < 0 || row >= len(v.filtered) {
				return el.Text("—")
			}
			q := v.quotes[v.filtered[row].Symbol]
			txt := "—"
			if q.Price > 0 {
				txt = fmt.Sprintf("%+.2f%%", q.ChangePct)
			}
			return el.Div().Px(8).Py(2).Rounded(theme.RadiusSm).Bg(mc.DeltaBg(q.ChangePct)).Child(
				el.Text(txt).TextSize(12).Mono().Bold().TextColor(mc.DeltaColor(q.ChangePct)),
			)
		}),
		kit.Col("成交额").Width(96).Numeric().Cell(func(_ *el.Context, row int) el.Element {
			if row < 0 || row >= len(v.filtered) {
				return el.Text("—")
			}
			it := v.filtered[row]
			q := v.quotes[it.Symbol]
			return el.Text(formatAmount(q.Amount, it.Market)).TextSize(12).Mono().TextColor(theme.Muted)
		}),
		kit.Col("换手%").Width(76).Numeric().Cell(func(_ *el.Context, row int) el.Element {
			if row < 0 || row >= len(v.filtered) {
				return el.Text("—")
			}
			q := v.quotes[v.filtered[row].Symbol]
			txt := "—"
			if q.Turnover > 0 {
				txt = fmt.Sprintf("%.2f%%", q.Turnover)
			}
			return el.Text(txt).TextSize(12).Mono().TextColor(theme.Muted)
		}),
	).Fill().RowHeight(50).Empty("暂无自选股，按 ⌘K 搜索添加")

	v.table.OnChange(func(row int) {
		if row >= 0 && row < len(v.filtered) {
			v.selectSymbol(v.filtered[row].Symbol)
		}
	})
	v.table.OnActivate(func(row int) {
		if row >= 0 && row < len(v.filtered) && v.onOpenKLine != nil {
			it := v.filtered[row]
			name := it.Name
			if q, ok := v.quotes[it.Symbol]; ok && q.Name != "" {
				name = q.Name
			}
			v.onOpenKLine(it.Symbol, name)
		}
	})
	v.table.RowMenu(func(row int) *kit.MenuView {
		if row < 0 || row >= len(v.filtered) {
			return nil
		}
		it := v.filtered[row]
		name := it.Name
		if q, ok := v.quotes[it.Symbol]; ok && q.Name != "" {
			name = q.Name
		}
		return kit.Menu().
			Item("查看 K 线分析", "", func() {
				if v.onOpenKLine != nil {
					v.onOpenKLine(it.Symbol, name)
				}
			}).
			Item("AI 诊股", "", func() {
				if v.onOpenAgent != nil {
					v.onOpenAgent(it.Symbol, name)
				}
			}).
			Separator().
			Item("移出自选", "", func() {
				v.RemoveSymbol(it.Symbol)
			})
	})

	v.ReloadFromDB()
	return v
}

// ReloadFromDB loads the watchlist items from SQLite and refreshes quotes.
func (v *WatchlistView) ReloadFromDB() {
	items, err := v.db.ListWatchlist()
	if err != nil {
		emitToast(v.toast, kit.ToneDanger, "读取自选失败", err.Error())
		return
	}
	v.items = items
	if groups, err := v.db.ListWatchGroups(); err == nil {
		groupOpts := append([]string{"全部分组"}, groups...)
		v.groupSelect.SetOptions(groupOpts...)
		if v.activeGroup != "全部分组" {
			found := false
			for _, g := range groups {
				if g == v.activeGroup {
					found = true
					break
				}
			}
			if !found {
				v.activeGroup = "全部分组"
			}
		}
		v.groupSelect.SetValue(v.activeGroup)
	}
	v.rebuildRows()
	if v.selectedSym == "" && len(v.filtered) > 0 {
		v.selectSymbol(v.filtered[0].Symbol)
	}
	v.RefreshQuotes()
}

// AddSymbol adds a stock/ETF to the watchlist and refreshes quotes.
func (v *WatchlistView) AddSymbol(sym, name, mkt string) {
	canon, inferred := market.NormalizeSymbol(sym)
	if mkt == "" {
		mkt = inferred
	}
	if name == "" {
		name = market.DisplayCode(canon)
	}
	_ = v.db.UpsertWatchItem(storage.WatchItem{
		Symbol:    canon,
		Name:      name,
		Market:    mkt,
		GroupName: "默认自选",
		SortOrder: len(v.items) + 1,
	})
	v.ReloadFromDB()
	v.selectSymbol(canon)
}

// RemoveSymbol deletes a symbol from the watchlist.
func (v *WatchlistView) RemoveSymbol(sym string) {
	_ = v.db.DeleteWatchItem(sym)
	if v.selectedSym == sym {
		v.selectedSym = ""
	}
	v.ReloadFromDB()
}

// HasSymbol reports whether the symbol is currently in the watchlist.
func (v *WatchlistView) HasSymbol(sym string) bool {
	canon, _ := market.NormalizeSymbol(sym)
	for _, it := range v.items {
		if it.Symbol == canon {
			return true
		}
	}
	return false
}

// RefreshQuotes fetches live quotes asynchronously and updates the UI via core.Update.
func (v *WatchlistView) RefreshQuotes() {
	if v.loading || len(v.items) == 0 {
		return
	}
	v.loading = true
	syms := make([]string, len(v.items))
	for i, it := range v.items {
		syms[i] = it.Symbol
	}

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		quotes, err := v.marketSvc.Quotes(ctx, syms)
		core.Update(func() {
			v.loading = false
			if err != nil {
				emitToast(v.toast, kit.ToneDanger, "行情刷新失败", err.Error())
				return
			}
			for sym, q := range quotes {
				v.quotes[sym] = q
			}
			v.lastRefreshed = time.Now()
			v.rebuildRows()
			if v.selectedSym != "" {
				v.refreshIntraday(v.selectedSym)
			}
		})
	}()
}

func (v *WatchlistView) refreshIntraday(sym string) {
	go func(target string) {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		pts, prev, err := v.marketSvc.Intraday(ctx, target)
		if err != nil {
			return
		}
		core.Update(func() {
			if v.selectedSym == target {
				v.intradayPts = pts
				v.intradayPrev = prev
			}
		})
	}(sym)
}

func (v *WatchlistView) saveSelectedPosition() {
	if v.selectedSym == "" {
		return
	}
	grp := strings.TrimSpace(v.groupInput.Value())
	if grp == "" {
		grp = "默认自选"
	}
	var cost, shares float64
	if raw := strings.TrimSpace(v.costInput.Value()); raw != "" {
		val, err := strconv.ParseFloat(raw, 64)
		if err != nil || val < 0 {
			emitToast(v.toast, kit.ToneDanger, "成本价格式无效", "请输入非负数字")
			return
		}
		cost = val
	}
	if raw := strings.TrimSpace(v.sharesInput.Value()); raw != "" {
		val, err := strconv.ParseFloat(raw, 64)
		if err != nil || val < 0 {
			emitToast(v.toast, kit.ToneDanger, "持股数格式无效", "请输入非负数字")
			return
		}
		shares = val
	}
	if err := v.db.UpdateWatchPosition(v.selectedSym, grp, cost, shares); err != nil {
		emitToast(v.toast, kit.ToneDanger, "保存持仓失败", err.Error())
		return
	}
	v.ReloadFromDB()
	emitToast(v.toast, kit.ToneSuccess, "已保存持仓与分组", fmt.Sprintf("分组「%s」已更新", grp))
}

func (v *WatchlistView) selectSymbol(sym string) {
	v.selectedSym = sym
	for _, it := range v.items {
		if it.Symbol == sym {
			v.groupInput.SetValue(it.GroupName)
			if it.CostPrice > 0 {
				v.costInput.SetValue(fmt.Sprintf("%.2f", it.CostPrice))
			} else {
				v.costInput.SetValue("")
			}
			if it.Shares > 0 {
				v.sharesInput.SetValue(fmt.Sprintf("%.0f", it.Shares))
			} else {
				v.sharesInput.SetValue("")
			}
			break
		}
	}
	if _, ok := v.chipsCache[sym]; !ok {
		go func(target string) {
			ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
			defer cancel()
			info, err := v.marketSvc.ShareholderChips(ctx, target)
			if err != nil {
				return
			}
			core.Update(func() {
				v.chipsCache[target] = info
			})
		}(sym)
	}
	if v.intradaySym == sym && len(v.intradayPts) > 0 {
		return
	}
	v.intradaySym = sym
	v.intradayPts = nil
	go func(target string) {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		pts, prev, err := v.marketSvc.Intraday(ctx, target)
		if err != nil {
			return
		}
		core.Update(func() {
			if v.selectedSym == target {
				v.intradayPts = pts
				v.intradayPrev = prev
			}
		})
	}(sym)
}

func (v *WatchlistView) rebuildRows() {
	v.filtered = v.filtered[:0]
	for _, it := range v.items {
		if (v.activeMkt == "全部" || it.Market == v.activeMkt) &&
			(v.activeGroup == "全部分组" || it.GroupName == v.activeGroup) {
			v.filtered = append(v.filtered, it)
		}
	}
	switch v.sortMode {
	case "pct_desc":
		sort.SliceStable(v.filtered, func(i, j int) bool {
			return v.quotes[v.filtered[i].Symbol].ChangePct > v.quotes[v.filtered[j].Symbol].ChangePct
		})
	case "pct_asc":
		sort.SliceStable(v.filtered, func(i, j int) bool {
			return v.quotes[v.filtered[i].Symbol].ChangePct < v.quotes[v.filtered[j].Symbol].ChangePct
		})
	case "amt_desc":
		sort.SliceStable(v.filtered, func(i, j int) bool {
			return v.quotes[v.filtered[i].Symbol].Amount > v.quotes[v.filtered[j].Symbol].Amount
		})
	}
	rows := make([][]string, len(v.filtered))
	for i, it := range v.filtered {
		q, has := v.quotes[it.Symbol]
		name := it.Name
		if has && q.Name != "" {
			name = q.Name
		}
		priceStr, pctStr, amtStr, turnStr := "—", "—", "—", "—"
		if has && q.Price > 0 {
			priceStr = formatPrice(q.Price)
			pctStr = fmt.Sprintf("%+.2f%%", q.ChangePct)
			if q.Amount > 0 {
				amtStr = formatAmount(q.Amount, it.Market)
			}
			if q.Turnover > 0 {
				turnStr = fmt.Sprintf("%.2f%%", q.Turnover)
			}
		}
		rows[i] = []string{
			name + " " + market.DisplayCode(it.Symbol),
			priceStr,
			pctStr,
			amtStr,
			turnStr,
		}
	}
	v.table.SetRows(rows)
}

func (v *WatchlistView) Render(cx *el.Context) el.Element {
	return el.Div().HFull().Items(el.Stretch).Px(20).Py(14).Gap(16).Child(
		v.renderToolbar(cx),
		el.Div().Grow().MinH(el.Dp(0)).Row().Gap(20).Items(el.Stretch).Child(
			v.renderTablePane(cx),
			v.renderDetailPane(cx),
		),
	)
}

func (v *WatchlistView) renderToolbar(cx *el.Context) el.Element {
	left := el.Div().Row().Items(el.Center).Gap(10).Child(
		v.filterGroup.Render(cx),
		el.Div().W(el.Dp(116)).Child(v.groupSelect.Render(cx)),
		el.Div().W(el.Dp(104)).Child(v.sortSelect.Render(cx)),
	)
	right := el.Div().Row().Items(el.Center).Gap(8)
	// Aggregate portfolio P/L across holdings when cost & shares are configured
	var totalCost, totalVal float64
	for _, it := range v.filtered {
		if it.CostPrice > 0 && it.Shares > 0 {
			if q, ok := v.quotes[it.Symbol]; ok && q.Price > 0 {
				totalCost += it.CostPrice * it.Shares
				totalVal += q.Price * it.Shares
			}
		}
	}
	if totalCost > 0 {
		if v.cfgMgr.Get().PrivacyMode {
			right.Child(el.Div().Px(8).Py(3).Rounded(theme.RadiusSm).Bg(theme.Surface).Border(1, theme.Border).Child(
				el.Text("持仓 ****").TextSize(11).Mono().TextColor(theme.Muted),
			))
		} else {
			pnl := totalVal - totalCost
			pnlPct := pnl / totalCost * 100
			mc := ui.GetMarketColors(v.cfgMgr.Get().ColorScheme)
			right.Child(el.Div().Px(8).Py(3).Rounded(theme.RadiusSm).Bg(mc.DeltaBg(pnl)).Child(
				el.Text(fmt.Sprintf("持仓浮盈 %+.0f (%+.2f%%)", pnl, pnlPct)).TextSize(11).Mono().Bold().TextColor(mc.DeltaColor(pnl)),
			))
		}
	}
	if !v.lastRefreshed.IsZero() {
		right.Child(el.Text("更新 " + v.lastRefreshed.Format("15:04:05")).TextSize(12).Mono().TextColor(theme.Muted))
	}
	right.Child(
		el.Div().W(el.Dp(72)).Child(
			kit.Button("刷新", v.RefreshQuotes).Loading(v.loading).Variant(kit.ButtonSecondary).Size(30).Render(cx),
		),
		kit.Button("添加自选", func() {
			if v.onOpenSearch != nil {
				v.onOpenSearch()
			}
		}).Icon(kit.IconPlus).Size(30).Render(cx),
	)
	return el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Child(left, right)
}

func (v *WatchlistView) renderTablePane(cx *el.Context) el.Element {
	return el.Div().Grow().MinH(el.Dp(0)).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch).Child(
		v.table.Render(cx),
	)
}

func (v *WatchlistView) renderDetailPane(cx *el.Context) el.Element {
	inner := el.Div().W(el.Dp(296)).P(20).Gap(18).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch)

	if v.selectedSym == "" {
		inner.Child(
			el.Text("个股详情").TextSize(15).Bold(),
			el.Text("选择左侧标的查看分时与盘口，双击进入 K 线。").TextSize(13).TextColor(theme.Muted),
		)
		return inner
	}

	var item storage.WatchItem
	for _, it := range v.items {
		if it.Symbol == v.selectedSym {
			item = it
			break
		}
	}
	q := v.quotes[v.selectedSym]
	name := item.Name
	if q.Name != "" {
		name = q.Name
	}
	scheme := v.cfgMgr.Get().ColorScheme
	mc := ui.GetMarketColors(scheme)
	deltaCol := mc.DeltaColor(q.Change)

	header := el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Child(
		el.Div().Gap(2).Child(
			el.Text(name).TextSize(18).Bold(),
			el.Text(market.DisplayCode(v.selectedSym)).TextSize(12).Mono().TextColor(theme.Muted),
		),
		el.Div().Px(8).Py(3).Rounded(theme.RadiusSm).Bg(mc.DeltaBg(q.ChangePct)).Child(
			el.Text(fmt.Sprintf("%+.2f%%", q.ChangePct)).TextSize(12).Mono().Bold().TextColor(deltaCol),
		),
	)

	priceRow := el.Div().Row().Items(el.End).Gap(8).Child(
		el.Text(formatPriceOrDash(q.Price)).TextSize(28).Mono().Bold().TextColor(deltaCol),
		el.Text(fmt.Sprintf("%+.2f", q.Change)).TextSize(13).Mono().TextColor(deltaCol),
	)

	kv := func(label, val string) el.Element {
		return el.Div().Grow().Row().Items(el.Center).Justify(el.SpaceBetween).Child(
			el.Text(label).TextSize(12).TextColor(theme.Muted),
			el.Text(val).TextSize(12).Mono(),
		)
	}
	stats := el.Div().Gap(8).Items(el.Stretch).Child(
		el.Div().Row().Gap(16).Child(kv("今开", formatPriceOrDash(q.Open)), kv("昨收", formatPriceOrDash(q.PrevClose))),
		el.Div().Row().Gap(16).Child(kv("最高", formatPriceOrDash(q.High)), kv("最低", formatPriceOrDash(q.Low))),
		el.Div().Row().Gap(16).Child(kv("成交额", formatAmount(q.Amount, item.Market)), kv("市盈率", formatFloatOrDash(q.PE))),
	)

	// Shareholder count & chip concentration (A-share)
	if chips, ok := v.chipsCache[v.selectedSym]; ok {
		chipCol := mc.DeltaColor(chips.ChangePct)
		stats.Child(el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Child(
			el.Text("股东户数 ("+chips.ReportDate+")").TextSize(11).TextColor(theme.Muted),
			el.Text(fmt.Sprintf("%d户 %+.1f%% · %s", chips.HolderCount, chips.ChangePct, chips.Concentration)).TextSize(11).Mono().TextColor(chipCol),
		))
	}

	// Position cost / shares & live P/L (fixed-height layout to prevent vertical jump when toggling PrivacyMode)
	privacy := v.cfgMgr.Get().PrivacyMode
	pnlLabel := "—"
	pnlCol := theme.Muted
	if privacy {
		pnlLabel = "**** (****)"
	} else if item.CostPrice > 0 && item.Shares > 0 && q.Price > 0 {
		pnl := (q.Price - item.CostPrice) * item.Shares
		pnlPct := (q.Price - item.CostPrice) / item.CostPrice * 100
		pnlLabel = fmt.Sprintf("%+.2f (%+.2f%%)", pnl, pnlPct)
		pnlCol = mc.DeltaColor(pnl)
	}
	pnlRow := el.Div().H(el.Dp(20)).Row().Items(el.Center).Justify(el.SpaceBetween).Child(
		el.Text("持仓盈亏").TextSize(11).TextColor(theme.Muted),
		el.Text(pnlLabel).TextSize(12).Mono().Bold().TextColor(pnlCol),
	)

	var editRow el.Element
	if privacy {
		editRow = el.Div().H(el.Dp(32)).Px(10).Rounded(theme.RadiusSm).Bg(theme.Bg).Row().Items(el.Center).Justify(el.SpaceBetween).Child(
			el.Text("成本 **** · 股数 ****").TextSize(11).Mono().TextColor(theme.Muted),
			el.Div().Row().Items(el.Center).Gap(4).Child(
				kit.Icon(kit.IconLock).Size(12).Color(theme.PrimaryText).Render(cx),
				el.Text("⌘⇧H").TextSize(10).Mono().TextColor(theme.PrimaryText),
			),
		)
	} else {
		editRow = el.Div().H(el.Dp(32)).Row().Items(el.Center).Gap(6).Child(
			el.Div().Grow().Child(v.costInput.Render(cx)),
			el.Div().Grow().Child(v.sharesInput.Render(cx)),
			kit.Button("保存", v.saveSelectedPosition).Variant(kit.ButtonSecondary).Size(30).Render(cx),
		)
	}
	groupRow := el.Div().Row().Items(el.Center).Gap(8).Child(
		el.Text("分组").TextSize(11).MaxLines(1).NoShrink().TextColor(theme.Muted),
		el.Div().Grow().MinW(el.Dp(0)).Child(v.groupInput.Render(cx)),
	)
	posBox := el.Div().Gap(8).Items(el.Stretch).Child(
		pnlRow,
		editRow,
		groupRow,
	)

	sparkBox := el.Div().Gap(6).Items(el.Stretch).Child(
		el.Text("分时走势").TextSize(11).TextColor(theme.Muted),
		el.Div().Rounded(theme.RadiusMd).Bg(theme.Bg).P(4).Child(
			chart.Sparkline(v.intradayPts, v.intradayPrev, scheme),
		),
	)

	actions := el.Div().Row().Gap(8).Child(
		el.Div().Grow().Child(kit.Button("K 线分析", func() {
			if v.onOpenKLine != nil {
				v.onOpenKLine(v.selectedSym, name)
			}
		}).Size(32).Render(cx)),
		el.Div().Grow().Child(kit.Button("AI 诊股", func() {
			if v.onOpenAgent != nil {
				v.onOpenAgent(v.selectedSym, name)
			}
		}).Variant(kit.ButtonSecondary).Size(32).Render(cx)),
	)

	return inner.Child(header, priceRow, stats, posBox, sparkBox, actions)
}

func formatPrice(p float64) string {
	if p == 0 {
		return "—"
	}
	if p < 1 {
		return strconv.FormatFloat(p, 'f', 4, 64)
	}
	return strconv.FormatFloat(p, 'f', 2, 64)
}

func formatPriceOrDash(p float64) string {
	if p <= 0 {
		return "—"
	}
	return formatPrice(p)
}

func formatFloatOrDash(v float64) string {
	if v == 0 {
		return "—"
	}
	return fmt.Sprintf("%.2f", v)
}

func formatAmount(amt float64, mkt string) string {
	if amt <= 0 {
		return "—"
	}
	// Tencent CN quotes report amount in 万元
	if mkt == market.MarketCN || mkt == market.MarketETF {
		if amt >= 10000 {
			return fmt.Sprintf("%.2f亿", amt/10000)
		}
		return fmt.Sprintf("%.0f万", amt)
	}
	if amt >= 1e8 {
		return fmt.Sprintf("%.2f亿", amt/1e8)
	}
	if amt >= 1e4 {
		return fmt.Sprintf("%.1f万", amt/1e4)
	}
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.2f", amt), "0"), ".")
}
