package app

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/dyike/keel/ui/core"
	"github.com/dyike/keel/ui/el"
	"github.com/dyike/keel/ui/kit"
	"github.com/dyike/keel/ui/theme"

	"github.com/dyike/CortexGo/internal/ai"
	"github.com/dyike/CortexGo/internal/config"
	"github.com/dyike/CortexGo/internal/livetrade"
	"github.com/dyike/CortexGo/internal/market"
	"github.com/dyike/CortexGo/internal/monitor"
	"github.com/dyike/CortexGo/internal/notify"
	"github.com/dyike/CortexGo/internal/storage"
	"github.com/dyike/CortexGo/internal/ui"
	"github.com/dyike/CortexGo/internal/ui/views"
)

// App is the top-level Keel desktop application view.
type App struct {
	cfgMgr     *config.Manager
	db         *storage.DB
	marketSvc  *market.Service
	aiSvc      *ai.Service
	monitorEng *monitor.Engine
	liveEng    *livetrade.Engine

	shell       *kit.AppShellView
	palette     *kit.CommandView
	settingsDlg *kit.DialogView
	notifier    *kit.NotifierView
	statusBar   *kit.StatusBarView

	watchDesk  *views.WatchKLinePage
	marketPage *views.MarketPage
	agent      *views.AgentPage
	monitorPg  *views.MonitorPage
	tradingPg  *views.TradingPage
	livePg     *views.LiveTradePage
	settings   *views.SettingsPage

	indices []market.Quote
	stopCh  chan struct{}
}

// New constructs and wires the CortexGo application.
func New(cfgMgr *config.Manager, db *storage.DB, marketSvc *market.Service) *App {
	el.SetScrollbarDefault(el.ScrollbarScrolling)
	ui.RegisterThemes()
	ui.ApplyTheme(cfgMgr.Get().Theme)

	a := &App{
		cfgMgr:     cfgMgr,
		db:         db,
		marketSvc:  marketSvc,
		aiSvc:      ai.NewService(cfgMgr, db, marketSvc),
		monitorEng: monitor.NewEngine(cfgMgr, db, marketSvc),
		liveEng:    livetrade.NewEngine(cfgMgr, db, marketSvc),
		notifier:   kit.Notifier().Placement(kit.NoticeBottomRight),
		stopCh:     make(chan struct{}),
	}

	toast := func(tone kit.Tone, title, body string) {
		timeout := 3500 * time.Millisecond
		if tone == kit.ToneDanger {
			timeout = 5 * time.Second
		}
		a.notifier.Notify(kit.Notice{
			Title:     title,
			Body:      body,
			Tone:      tone,
			Timeout:   timeout,
			Placement: kit.NoticeBottomRight,
		})
	}

	openKLine := func(symbol, name string) {
		a.watchDesk.LoadSymbol(symbol, name)
		a.shell.SetValue("watchlist")
	}
	openSearch := func() {
		a.palette.SetValue(true)
	}
	openAgent := func(symbol, name string) {
		a.shell.SetValue("agent")
		a.agent.DiagnoseStock(symbol, name)
	}
	askDeepSeek := func(prompt string) {
		a.shell.SetValue("agent")
		a.agent.AskPrompt(prompt)
	}

	a.watchDesk = views.NewWatchKLinePage(db, marketSvc, cfgMgr, a.liveEng, openSearch, openAgent, toast)
	a.marketPage = views.NewMarketPage(cfgMgr, db, marketSvc, openKLine, a.watchDesk.AddSymbol, askDeepSeek, toast)
	a.agent = views.NewAgentPage(cfgMgr, db, a.aiSvc, func() {
		a.OpenSettings()
	}, toast)
	a.monitorPg = views.NewMonitorPage(cfgMgr, db, marketSvc, a.monitorEng, openKLine, toast)
	a.tradingPg = views.NewTradingPage(cfgMgr, db, marketSvc, openKLine, toast)
	a.livePg = views.NewLiveTradePage(cfgMgr, a.liveEng, a.OpenSettingsSection, toast)
	a.livePg.SetOpenKLine(openKLine)
	a.settings = views.NewSettingsPage(cfgMgr, nil, func() {
		a.agent.RefreshModels()
		a.liveEng.RefreshMode()
	}, toast)
	a.settingsDlg = kit.Dialog("").
		Width(840).
		Overlay(true).
		OverlayClosable(true).
		CloseButton(false).
		Keyboard(true).
		Body(el.ViewFunc(func(cx *el.Context) el.Element {
			header := el.Div().Pb(10).Row().Items(el.Center).Justify(el.SpaceBetween).Child(
				el.Text("偏好设置").TextSize(16).Bold().TextColor(theme.Text),
				el.Div().W(el.Dp(28)).H(el.Dp(28)).Rounded(theme.RadiusMd).
					Focusable(false).
					Hover(func(s *el.Style) { s.Bg(theme.Highlight) }).
					Items(el.Center).Justify(el.Center).
					OnClick(func() { a.settingsDlg.SetValue(false) }).
					Child(kit.Icon(kit.IconClose).Size(15).Color(theme.Muted).Render(cx)),
			)
			return el.Div().H(el.Dp(510)).Items(el.Stretch).Child(
				el.Div().ID("settings-focus-anchor").Absolute().W(el.Dp(1)).H(el.Dp(1)).Opacity(0).Focusable(true).FocusStyle(func(s *el.Style) {}),
				header,
				el.Div().Grow().MinH(el.Dp(0)).Items(el.Stretch).Child(a.settings.Render(cx)),
			)
		}))

	a.monitorEng.OnSignal(func(sig storage.SignalLog) {
		core.Update(func() {
			a.monitorPg.RefreshLogs()
			if a.cfgMgr.Get().NotifyEnabled {
				a.notifier.Notify(kit.Notice{
					Title:   sig.Title,
					Body:    sig.Detail,
					Timeout: 8 * time.Second,
					OnClick: func() {
						openKLine(sig.Symbol, sig.Name)
					},
				})
			}
		})
	})
	a.monitorEng.Start()

	// Automatically archive daily (and Friday weekly / month-end monthly) trade reviews
	// whenever an active live trading session finishes inside the desktop client.
	a.liveEng.OnSessionClose(func(_ string, closedAt time.Time) {
		kinds := []string{"daily"}
		if closedAt.Weekday() == time.Friday {
			kinds = append(kinds, "weekly")
		}
		if monitor.IsLastWeekdayOfMonth(closedAt) {
			kinds = append(kinds, "monthly")
		}
		go func(ts time.Time, list []string) {
			for _, k := range list {
				rCtx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
				rep, err := a.monitorEng.GenerateTradeReview(rCtx, k, ts, nil)
				cancel()
				if err != nil {
					continue
				}
				notify.SendAll(context.Background(), a.cfgMgr.Get(), rep.Title, rep.Content)
				core.Update(func() {
					toast(kit.ToneSuccess, "已自动归档交易复盘", rep.Title)
				})
			}
		}(closedAt, kinds)
	})

	a.palette = a.buildCommandPalette()
	a.statusBar = kit.StatusBar()
	a.shell = a.buildShell()

	a.refreshIndices()
	go a.runMarketTicker()
	go a.runNewsSyncTicker()
	return a
}

// OpenSettings opens the in-window Preferences modal overlay.
func (a *App) OpenSettings() {
	if a.settingsDlg != nil {
		a.settingsDlg.SetValue(true)
	}
}

// OpenSettingsSection opens Preferences directly on the specified section.
func (a *App) OpenSettingsSection(section string) {
	if a.settings != nil && section != "" {
		a.settings.SelectSection(section)
	}
	a.OpenSettings()
}

// LiveEngine returns the underlying AI live trading engine for status/tray integration.
func (a *App) LiveEngine() *livetrade.Engine {
	return a.liveEng
}

// PrivacyMode reports whether sensitive holdings & balances are currently masked.
func (a *App) PrivacyMode() bool {
	return a.cfgMgr.Get().PrivacyMode
}

// ToggleSettings toggles the in-window Preferences modal overlay.
func (a *App) ToggleSettings() {
	if a.settingsDlg != nil {
		a.settingsDlg.SetValue(!a.settingsDlg.Value())
	}
}

// SelectPage switches the active AppShell page by ID (or opens the in-window Settings overlay).
func (a *App) SelectPage(id string) {
	if id == "settings" {
		a.OpenSettings()
		return
	}
	if id == "kline" {
		id = "watchlist"
	}
	if a.settingsDlg != nil && a.settingsDlg.Value() {
		a.settingsDlg.SetValue(false)
	}
	if a.shell != nil {
		a.shell.SetValue(id)
	}
}

// Close stops background polling goroutines.
func (a *App) Close() {
	if a.liveEng != nil {
		a.liveEng.Close()
	}
	if a.monitorEng != nil {
		a.monitorEng.Stop()
	}
	select {
	case <-a.stopCh:
	default:
		close(a.stopCh)
	}
}

func (a *App) buildShell() *kit.AppShellView {
	shell := kit.AppShell("CortexGo").SidebarWidth(206)

	shell.Page(kit.AppPage{
		ID:     "watchlist",
		Title:  "看盘与K线",
		Icon:   kit.IconStar,
		Fill:   true,
		Create: func() el.View { return a.watchDesk },
	})
	shell.Page(kit.AppPage{
		ID:     "market",
		Title:  "市场资金",
		Icon:   kit.IconInbox,
		Fill:   true,
		Create: func() el.View { return a.marketPage },
	})
	shell.Page(kit.AppPage{
		ID:     "agent",
		Title:  "AI 投研",
		Icon:   kit.IconFile,
		Fill:   true,
		Create: func() el.View { return a.agent },
	})
	shell.Page(kit.AppPage{
		ID:     "monitor",
		Title:  "监控复盘",
		Icon:   kit.IconBell,
		Fill:   true,
		Create: func() el.View { return a.monitorPg },
	})
	shell.Page(kit.AppPage{
		ID:     "trading",
		Title:  "模拟风控",
		Icon:   kit.IconCheck,
		Fill:   true,
		Create: func() el.View { return a.tradingPg },
	})
	shell.Page(kit.AppPage{
		ID:     "livetrade",
		Title:  "AI 直播间",
		Icon:   kit.IconClock,
		Fill:   true,
		Create: func() el.View { return a.livePg },
	})

	shell.Footer(el.ViewFunc(func(cx *el.Context) el.Element {
		if a.shell != nil && a.shell.Collapsed() {
			return el.Div().Px(6).Pb(8).Gap(6).Items(el.Center).Child(
				el.Div().W(el.Dp(28)).H(el.Dp(1)).Bg(theme.Border),
				el.Div().W(el.Dp(34)).H(el.Dp(34)).Rounded(theme.RadiusMd).
					Focusable(false).
					Hover(func(s *el.Style) { s.Bg(theme.Highlight) }).
					Items(el.Center).Justify(el.Center).OnClick(a.OpenSettings).Child(
					kit.Icon(kit.IconSettings).Size(15).Color(theme.Muted).Render(cx),
				),
			)
		}
		return el.Div().Px(8).Pb(8).Gap(6).Items(el.Stretch).Child(
			el.Div().H(el.Dp(1)).Mx(4).Bg(theme.Border),
			el.Div().Px(12).Py(8).Rounded(theme.RadiusMd).
				Focusable(false).
				Hover(func(s *el.Style) { s.Bg(theme.Highlight) }).
				Row().Items(el.Center).Justify(el.SpaceBetween).OnClick(a.OpenSettings).Child(
				el.Div().Row().Items(el.Center).Gap(10).Child(
					kit.Icon(kit.IconSettings).Size(15).Color(theme.Muted).Render(cx),
					el.Text("偏好设置").TextSize(13).TextColor(theme.Muted),
				),
				el.Text("⌘,").TextSize(11).Mono().TextColor(theme.Muted),
			),
		)
	}))

	shell.ContentFooter(el.ViewFunc(func(cx *el.Context) el.Element {
		return el.Div().Items(el.Stretch).Child(
			el.Div().H(el.Dp(1)).Bg(theme.Border),
			a.renderStatusBar(cx),
		)
	}))

	// Title bar header: quiet market session indicator (no heavy pill box)
	shell.Header(el.ViewFunc(func(cx *el.Context) el.Element {
		open := market.IsAnyMarketOpen(time.Now())
		dotCol := theme.Muted
		if open {
			dotCol = theme.Success
		}
		return el.Div().Row().Items(el.Center).Gap(6).Child(
			el.Div().W(el.Dp(6)).H(el.Dp(6)).Rounded(theme.RadiusFull).Bg(dotCol),
			el.Text(market.MarketStatusSummary(time.Now())).TextSize(11).TextColor(theme.Muted),
		)
	}))

	// Title bar right actions: privacy toggle + minimal search + theme toggle
	shell.Actions(el.ViewFunc(func(cx *el.Context) el.Element {
		themeLabel := "亮色"
		if a.cfgMgr.Get().Theme == "light" {
			themeLabel = "暗色"
		}
		privLabel := "隐藏持仓"
		privBtn := kit.Button(privLabel, a.TogglePrivacyMode).Variant(kit.ButtonGhost).Size(28)
		if a.cfgMgr.Get().PrivacyMode {
			privBtn = kit.Button("显示持仓", a.TogglePrivacyMode).Icon(kit.IconLock).Variant(kit.ButtonGhost).Size(28)
		}
		return el.Div().Row().Items(el.Center).Gap(6).Child(
			privBtn.Render(cx),
			kit.Button("搜索 ⌘K", func() { a.palette.Toggle() }).Icon(kit.IconSearch).Variant(kit.ButtonGhost).Size(28).Render(cx),
			kit.Button(themeLabel, func() {
				next := "light"
				if a.cfgMgr.Get().Theme == "light" {
					next = "dark"
				}
				ui.ApplyTheme(next)
				_ = a.cfgMgr.Update(func(c *config.Config) { c.Theme = next })
				if a.settings != nil {
					a.settings.SyncTheme(next)
				}
			}).Variant(kit.ButtonGhost).Size(28).Render(cx),
		)
	}))

	return shell
}

func (a *App) buildCommandPalette() *kit.CommandView {
	cmd := kit.Command().Placeholder("输入股票代码、中文名或拼音首字母（如 gzmt / 00700 / NVDA）…").MaxHeight(380)

	defaultNavItems := func() []kit.CommandItem {
		return []kit.CommandItem{
			{Title: "前往 · 看盘与K线", Group: "导航", Shortcut: "⌘1", Icon: kit.IconStar, Action: func() { a.shell.SetValue("watchlist") }},
			{Title: "前往 · 市场资金", Group: "导航", Shortcut: "⌘2", Icon: kit.IconInbox, Action: func() { a.shell.SetValue("market") }},
			{Title: "前往 · AI 投研", Group: "导航", Shortcut: "⌘3", Icon: kit.IconFile, Action: func() { a.shell.SetValue("agent") }},
			{Title: "前往 · 监控复盘", Group: "导航", Shortcut: "⌘4", Icon: kit.IconBell, Action: func() { a.shell.SetValue("monitor") }},
			{Title: "前往 · 模拟风控", Group: "导航", Shortcut: "⌘5", Icon: kit.IconCheck, Action: func() { a.shell.SetValue("trading") }},
			{Title: "前往 · AI 直播间", Group: "导航", Shortcut: "⌘6", Icon: kit.IconClock, Action: func() { a.shell.SetValue("livetrade") }},
			{Title: "打开偏好设置", Group: "导航", Shortcut: "⌘,", Icon: kit.IconSettings, Action: a.OpenSettings},
		}
	}

	cmd.OnSearch(func(query string, token uint64) {
		q := strings.TrimSpace(query)
		if q == "" {
			cmd.SetResults(token, defaultNavItems()...)
			return
		}
		go func(searchStr string, tok uint64) {
			ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
			defer cancel()
			results, err := a.marketSvc.Search(ctx, searchStr)
			core.Update(func() {
				if err != nil {
					cmd.SetSearchError(tok, "搜索失败: "+err.Error())
					return
				}
				items := make([]kit.CommandItem, 0, len(results)*2)
				for _, r := range results {
					res := r
					title := fmt.Sprintf("%s  (%s · %s)", res.Name, market.DisplayCode(res.Symbol), res.Market)
					items = append(items, kit.CommandItem{
						Title: title,
						Group: "查看 K 线",
						Icon:  kit.IconSearch,
						Action: func() {
							a.watchDesk.LoadSymbol(res.Symbol, res.Name)
							a.shell.SetValue("watchlist")
						},
					})
					items = append(items, kit.CommandItem{
						Title: "AI 诊股 · " + res.Name + " (" + market.DisplayCode(res.Symbol) + ")",
						Group: "AI 投研",
						Icon:  kit.IconFile,
						Action: func() {
							a.shell.SetValue("agent")
							a.agent.DiagnoseStock(res.Symbol, res.Name)
						},
					})
					if !a.watchDesk.HasSymbol(res.Symbol) {
						items = append(items, kit.CommandItem{
							Title: "+ 加入自选 · " + res.Name + " (" + market.DisplayCode(res.Symbol) + ")",
							Group: "加入自选",
							Icon:  kit.IconPlus,
							Action: func() {
								a.watchDesk.AddSymbol(res.Symbol, res.Name, res.Market)
								a.shell.SetValue("watchlist")
							},
						})
					}
				}
				cmd.SetResults(tok, items...)
			})
		}(q, token)
	})

	return cmd
}

func (a *App) refreshIndices() {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		idx, err := a.marketSvc.Indices(ctx)
		if err != nil || len(idx) == 0 {
			return
		}
		core.Update(func() {
			a.indices = idx
		})
	}()
}

// TogglePrivacyMode switches masking of sensitive holdings/PnL on or off.
func (a *App) TogglePrivacyMode() {
	next := !a.cfgMgr.Get().PrivacyMode
	_ = a.cfgMgr.Update(func(c *config.Config) { c.PrivacyMode = next })
	if a.settings != nil {
		a.settings.SyncPrivacy(next)
	}
}

func (a *App) runNewsSyncTicker() {
	ticker := time.NewTicker(60 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-a.stopCh:
			return
		case <-ticker.C:
			if a.marketPage != nil {
				a.marketPage.RefreshNewsSilent()
			}
		}
	}
}

func (a *App) runMarketTicker() {
	for {
		sec := a.cfgMgr.Get().RefreshSeconds
		if sec < 3 {
			sec = 5
		}
		timer := time.NewTimer(time.Duration(sec) * time.Second)
		select {
		case <-a.stopCh:
			timer.Stop()
			return
		case <-timer.C:
			// Zero unnecessary network/UI wakeups when all markets are closed.
			if !market.IsAnyMarketOpen(time.Now()) {
				continue
			}
			a.watchDesk.RefreshQuotes()
			a.watchDesk.RefreshLive()
			a.refreshIndices()
		}
	}
}

func (a *App) renderStatusBar(cx *el.Context) el.Element {
	mc := ui.GetMarketColors(a.cfgMgr.Get().ColorScheme)
	left := el.Div().Row().Items(el.Center).Gap(14)
	if len(a.indices) == 0 {
		left.Child(el.Text("正在连接免费行情源…").TextSize(11).TextColor(theme.Muted))
	} else {
		for _, q := range a.indices {
			col := mc.DeltaColor(q.ChangePct)
			left.Child(el.Div().Row().Items(el.Center).Gap(4).Child(
				el.Text(q.Name).TextSize(11).TextColor(theme.Muted),
				el.Text(fmt.Sprintf("%.2f", q.Price)).TextSize(11).Mono().Bold().TextColor(col),
				el.Text(fmt.Sprintf("%+.2f%%", q.ChangePct)).TextSize(11).Mono().TextColor(col),
			))
		}
	}

	right := el.Div().Row().Items(el.Center).Gap(10).Child(
		el.Text(fmt.Sprintf("%s · Pure Go", a.cfgMgr.Get().AIProviderDisplayName())).TextSize(11).TextColor(theme.Muted),
	)

	return el.Div().H(el.Dp(26)).Px(16).Row().Items(el.Center).Justify(el.SpaceBetween).Bg(theme.Bg).Child(left, right)
}

// Render builds the full desktop frame including global shortcuts, shell, status bar, and command palette overlay.
func (a *App) Render(cx *el.Context) el.Element {
	cx.Shortcut("mod+k", a.palette.Toggle)
	cx.Shortcut("mod+1", func() { a.shell.SetValue("watchlist") })
	cx.Shortcut("mod+2", func() { a.shell.SetValue("market") })
	cx.Shortcut("mod+3", func() { a.shell.SetValue("agent") })
	cx.Shortcut("mod+4", func() { a.shell.SetValue("monitor") })
	cx.Shortcut("mod+5", func() { a.shell.SetValue("trading") })
	cx.Shortcut("mod+6", func() { a.shell.SetValue("livetrade") })
	cx.Shortcut("mod+,", a.ToggleSettings)
	cx.Shortcut("mod+shift+h", a.TogglePrivacyMode)

	return el.Div().HFull().Items(el.Stretch).Child(
		el.Div().Grow().MinH(el.Dp(0)).Items(el.Stretch).Child(a.shell.Render(cx)),
		a.palette.Render(cx),
		a.settingsDlg.Render(cx),
		a.notifier.Render(cx),
	)
}
