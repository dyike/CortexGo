package main

import (
	"fmt"
	"image"
	"image/color"
	"log"
	"runtime"
	"sync"
	"time"

	"github.com/dyike/keel/native/tray"
	"github.com/dyike/keel/ui/core"
	"github.com/dyike/keel/ui/window"

	"github.com/dyike/CortexGo/internal/app"
	"github.com/dyike/CortexGo/internal/config"
)

type trayController struct {
	application *app.App
	openWindow  func(pageID string)
	icon        *tray.Tray

	mu          sync.Mutex
	lastSummary string
	lastAuto    bool
	lastPriv    bool
	lastClosed  bool
	lastPushAt  time.Time
	stopCh      chan struct{}
	closed      bool
}

func startSystemTray(application *app.App, openWindow func(pageID string)) (*trayController, error) {
	isTemplate := runtime.GOOS == "darwin"
	art := buildTrayIcon(isTemplate)

	tc := &trayController{
		application: application,
		openWindow:  openWindow,
		stopCh:      make(chan struct{}),
	}

	t, err := tray.New(tray.Options{
		Icon:       art,
		Template:   isTemplate,
		Tooltip:    tc.tooltipText(),
		Menu:       tc.buildMenu(),
		OnActivate: func() { core.Update(func() { openWindow("") }) },
	})
	if err != nil {
		return nil, err
	}
	tc.icon = t

	if eng := application.LiveEngine(); eng != nil {
		eng.OnChange(func() {
			tc.refresh(false)
		})
	}
	go tc.periodicRefresh()
	return tc, nil
}

func (tc *trayController) Close() {
	tc.mu.Lock()
	if tc.closed {
		tc.mu.Unlock()
		return
	}
	tc.closed = true
	close(tc.stopCh)
	icon := tc.icon
	tc.mu.Unlock()

	if icon != nil {
		if err := icon.Close(); err != nil {
			log.Printf("close tray: %v", err)
		}
	}
}

func (tc *trayController) periodicRefresh() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-tc.stopCh:
			return
		case <-ticker.C:
			tc.refresh(true)
		}
	}
}

func (tc *trayController) refresh(force bool) {
	tc.mu.Lock()
	if tc.closed || tc.icon == nil {
		tc.mu.Unlock()
		return
	}
	summary, autoOn, priv, closed := tc.currentStatus()
	now := time.Now()
	changed := summary != tc.lastSummary || autoOn != tc.lastAuto || priv != tc.lastPriv || closed != tc.lastClosed
	if !force && (!changed || now.Sub(tc.lastPushAt) < 5*time.Second) {
		tc.mu.Unlock()
		return
	}
	tc.lastSummary = summary
	tc.lastAuto = autoOn
	tc.lastPriv = priv
	tc.lastClosed = closed
	tc.lastPushAt = now
	icon := tc.icon
	tc.mu.Unlock()

	_ = icon.SetTooltip(tc.tooltipText())
	_ = icon.SetMenu(tc.buildMenu())
}

func (tc *trayController) currentStatus() (summary string, autoOn, priv, marketClosed bool) {
	priv = tc.application.PrivacyMode()
	eng := tc.application.LiveEngine()
	if eng == nil {
		return "CortexGo · 待命", false, priv, true
	}
	snap := eng.SnapshotState()
	mkt := "美股"
	if snap.Market == config.LiveMarketHK {
		mkt = "港股"
	}
	autoOn = snap.AutoRunning
	marketClosed = snap.MarketClosed

	if snap.MarketClosed {
		if snap.SessionPhase == "lunch_break" {
			return fmt.Sprintf("%s午休 · 13:00 自动恢复", mkt), autoOn, priv, true
		}
		if autoOn {
			return fmt.Sprintf("%s休市 · 已预约 %s 自动开盘", mkt, snap.SessionOpen.Local().Format("01-02 15:04")), autoOn, priv, true
		}
		return fmt.Sprintf("%s休市 · 下次开盘 %s", mkt, snap.SessionOpen.Local().Format("01-02 15:04")), autoOn, priv, true
	}
	state := "盘中待命"
	if snap.AutoRunning {
		state = "AI 自动运行中"
	}
	if priv {
		return fmt.Sprintf("%s · %s · 净值 ****", mkt, state), autoOn, priv, false
	}
	cs := snap.CurrencySymbol
	if cs == "" {
		cs = "$"
	}
	return fmt.Sprintf("%s · %s · %s%s (%+.2f%%)", mkt, state, cs, snap.TotalEquity.StringFixed(2), snap.TotalReturnPct), autoOn, priv, false
}

func (tc *trayController) tooltipText() string {
	summary, _, _, _ := tc.currentStatus()
	return "CortexGo · " + summary
}

func (tc *trayController) buildMenu() []tray.MenuItem {
	summary, autoOn, priv, marketClosed := tc.currentStatus()
	autoTitle := "开启 AI 自动交易"
	if autoOn && marketClosed {
		autoTitle = "AI 自动交易（已预约开盘）"
	} else if autoOn {
		autoTitle = "AI 自动交易运行中"
	} else if marketClosed {
		autoTitle = "预约开盘自动交易"
	}

	return []tray.MenuItem{
		{ID: "status", Title: summary, Disabled: true},
		{Separator: true},
		{ID: "show", Title: "显示主窗口", OnSelect: func() {
			core.Update(func() { tc.openWindow("") })
		}},
		{ID: "pages", Title: "快速切换页面", Children: []tray.MenuItem{
			{ID: "page.livetrade", Title: "AI 直播间", OnSelect: func() {
				core.Update(func() { tc.openWindow("livetrade") })
			}},
			{ID: "page.watchlist", Title: "看盘与K线", OnSelect: func() {
				core.Update(func() { tc.openWindow("watchlist") })
			}},
			{ID: "page.market", Title: "市场资金", OnSelect: func() {
				core.Update(func() { tc.openWindow("market") })
			}},
			{ID: "page.agent", Title: "AI 投研", OnSelect: func() {
				core.Update(func() { tc.openWindow("agent") })
			}},
			{ID: "page.monitor", Title: "监控复盘", OnSelect: func() {
				core.Update(func() { tc.openWindow("monitor") })
			}},
			{ID: "page.trading", Title: "模拟风控", OnSelect: func() {
				core.Update(func() { tc.openWindow("trading") })
			}},
		}},
		{Separator: true},
		{ID: "live.auto", Title: autoTitle, Checked: autoOn, OnSelect: func() {
			eng := tc.application.LiveEngine()
			if eng == nil {
				return
			}
			if eng.SnapshotState().AutoRunning {
				eng.DisarmAuto()
			} else {
				_ = eng.ArmAuto()
			}
			tc.refresh(true)
		}},
		{ID: "privacy", Title: "隐私保护模式", Checked: priv, OnSelect: func() {
			core.Update(func() {
				tc.application.TogglePrivacyMode()
			})
			tc.refresh(true)
		}},
		{ID: "settings", Title: "偏好设置…", OnSelect: func() {
			core.Update(func() { tc.openWindow("settings") })
		}},
		{Separator: true},
		{ID: "quit", Title: "退出 CortexGo", OnSelect: window.Quit},
	}
}

// buildTrayIcon draws a crisp 64x64 rising 3-bar candlestick emblem in pure Go.
// On macOS (template=true) it renders an alpha-only monochrome mask; on Linux/Windows
// it renders a dark obsidian rounded badge with vivid emerald/cobalt bars.
func buildTrayIcon(template bool) image.Image {
	const size = 64
	img := image.NewNRGBA(image.Rect(0, 0, size, size))

	fillRect := func(x0, y0, x1, y1 int, col color.NRGBA) {
		for y := max(0, y0); y < min(size, y1); y++ {
			for x := max(0, x0); x < min(size, x1); x++ {
				img.SetNRGBA(x, y, col)
			}
		}
	}

	if !template {
		// Rounded obsidian badge background
		bg := color.NRGBA{R: 22, G: 24, B: 30, A: 255}
		border := color.NRGBA{R: 58, G: 66, B: 82, A: 255}
		const pad, r = 4, 14
		for y := pad; y < size-pad; y++ {
			for x := pad; x < size-pad; x++ {
				dx := 0
				if x < pad+r {
					dx = pad + r - x
				} else if x >= size-pad-r {
					dx = x - (size - pad - r - 1)
				}
				dy := 0
				if y < pad+r {
					dy = pad + r - y
				} else if y >= size-pad-r {
					dy = y - (size - pad - r - 1)
				}
				d2 := dx*dx + dy*dy
				if d2 <= r*r {
					if d2 >= (r-2)*(r-2) || x <= pad+1 || x >= size-pad-2 || y <= pad+1 || y >= size-pad-2 {
						img.SetNRGBA(x, y, border)
					} else {
						img.SetNRGBA(x, y, bg)
					}
				}
			}
		}
	}

	bar1 := color.NRGBA{R: 96, G: 165, B: 250, A: 255}  // cobalt blue
	bar2 := color.NRGBA{R: 148, G: 163, B: 184, A: 255} // slate
	bar3 := color.NRGBA{R: 16, G: 185, B: 129, A: 255}  // emerald up-candle
	if template {
		mono := color.NRGBA{R: 0, G: 0, B: 0, A: 255}
		bar1, bar2, bar3 = mono, mono, mono
	}

	// Bar 1 (left): wick + body
	fillRect(17, 26, 21, 50, bar1)
	fillRect(14, 32, 24, 46, bar1)
	// Bar 2 (middle): wick + body
	fillRect(30, 20, 34, 48, bar2)
	fillRect(27, 26, 37, 41, bar2)
	// Bar 3 (right, rising breakout candle): wick + body
	fillRect(43, 12, 47, 42, bar3)
	fillRect(40, 17, 50, 35, bar3)

	return img
}
