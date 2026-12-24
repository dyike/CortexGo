package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/dyike/keel/ui/core"
	"github.com/dyike/keel/ui/el"
	"github.com/dyike/keel/ui/kit"
	"github.com/dyike/keel/ui/window"

	"github.com/dyike/CortexGo/internal/app"
	"github.com/dyike/CortexGo/internal/config"
	"github.com/dyike/CortexGo/internal/livetrade"
	"github.com/dyike/CortexGo/internal/market"
	"github.com/dyike/CortexGo/internal/monitor"
	"github.com/dyike/CortexGo/internal/notify"
	"github.com/dyike/CortexGo/internal/storage"
)

func main() {
	screenshot := flag.String("screenshot", "", "render a headless screenshot PNG and exit")
	startPage := flag.String("page", "", "optional initial page ID to open")
	configPath := flag.String("config", "", "optional path to config.json")
	startInTray := flag.Bool("tray", false, "start minimized in the system tray without opening the main window")
	liveDaemon := flag.Bool("live-daemon", false, "run the AI live paper trading room headlessly")
	untilClose := flag.Bool("until-close", false, "with --live-daemon, exit cleanly after the current US/HK trading day closes (waits through HKEX lunch break)")
	reviewKind := flag.String("review", "", "generate and archive a trade review report (daily|weekly|monthly) and exit")
	flag.Parse()

	cfgMgr, err := config.NewManager(*configPath)
	if err != nil {
		log.Fatalf("init config: %v", err)
	}
	dbPath := filepath.Join(cfgMgr.Get().DataDir, "cortexgo.db")
	db, err := storage.Open(dbPath)
	if err != nil {
		log.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()

	marketSvc := market.NewService()
	if *reviewKind != "" {
		monEng := monitor.NewEngine(cfgMgr, db, marketSvc)
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		rep, err := monEng.GenerateTradeReview(ctx, *reviewKind, time.Now(), nil)
		cancel()
		if err != nil {
			log.Fatalf("generate %s review: %v", *reviewKind, err)
		}
		fmt.Printf("=== %s (%s · #%d · %s) ===\n\n%s\n", rep.Title, rep.ReportDate, rep.ID, rep.Model, rep.Content)
		return
	}
	if *liveDaemon {
		runLiveDaemon(cfgMgr, db, marketSvc, *untilClose)
		return
	}

	application := app.New(cfgMgr, db, marketSvc)
	defer application.Close()
	if *startPage != "" {
		application.SelectPage(*startPage)
	}

	root := el.Root(application)
	opts := window.Options{
		Title:               "CortexGo · AI 股票投研终端",
		Width:               1280,
		Height:              820,
		MinWidth:            820,
		MinHeight:           540,
		Frameless:           true,
		NativeTrafficLights: true,
		TrafficLightLayout: &window.TrafficLightLayout{
			Height:  kit.AppShellTitleBarHeight,
			Left:    16,
			Spacing: 20,
		},
		Content: root,
	}

	if *screenshot != "" {
		w := window.OpenHeadless(opts)
		defer w.Close()
		pngBytes, err := w.Screenshot()
		if err != nil {
			log.Fatalf("screenshot: %v", err)
		}
		if err := os.WriteFile(*screenshot, pngBytes, 0o644); err != nil {
			log.Fatalf("write screenshot: %v", err)
		}
		return
	}

	var (
		winMu sync.Mutex
		win   *window.Window
	)
	openWindow := func(pageID string) {
		if pageID != "" {
			application.SelectPage(pageID)
		}
		winMu.Lock()
		cur := win
		winMu.Unlock()
		if cur != nil && !cur.Closed() {
			raiseWindow(cur)
			return
		}
		winOpts := opts
		winOpts.OnClose = func() {
			winMu.Lock()
			win = nil
			winMu.Unlock()
		}
		opened := window.Open(winOpts)
		winMu.Lock()
		win = opened
		winMu.Unlock()
	}

	if window.NativeApplicationMenu() {
		_ = window.SetApplicationMenu(
			window.MenuItem{
				Title: "CortexGo",
				Role:  window.MenuApplication,
				Children: []window.MenuItem{
					{
						ID:       "app.settings",
						Title:    "设置…",
						Shortcut: "Cmd+,",
						OnSelect: func() { core.Update(func() { openWindow("settings") }) },
					},
					{Separator: true},
					{
						ID:       "app.quit",
						Title:    "退出 CortexGo",
						Shortcut: "Cmd+Q",
						OnSelect: window.Quit,
					},
				},
			},
			window.MenuItem{
				Title: "编辑",
				Role:  window.MenuEdit,
				Children: []window.MenuItem{
					{Title: "撤销", Shortcut: "Cmd+Z", Action: window.MenuUndo},
					{Title: "重做", Shortcut: "Shift+Cmd+Z", Action: window.MenuRedo},
					{Separator: true},
					{Title: "剪切", Shortcut: "Cmd+X", Action: window.MenuCut},
					{Title: "复制", Shortcut: "Cmd+C", Action: window.MenuCopy},
					{Title: "粘贴", Shortcut: "Cmd+V", Action: window.MenuPaste},
					{Title: "全选", Shortcut: "Cmd+A", Action: window.MenuSelectAll},
				},
			},
		)
	}

	tc, trayErr := startSystemTray(application, openWindow)
	if trayErr != nil {
		log.Printf("system tray unavailable (falling back to standard window mode): %v", trayErr)
		openWindow("")
		window.Main()
		return
	}

	if !*startInTray {
		openWindow("")
	}
	window.MainWithOptions(window.MainOptions{
		KeepAlive: true,
		OnQuit: func() {
			tc.Close()
		},
	})
}

func runLiveDaemon(cfgMgr *config.Manager, db *storage.DB, marketSvc *market.Service, untilClose bool) {
	eng := livetrade.NewEngine(cfgMgr, db, marketSvc)
	defer eng.Close()
	monEng := monitor.NewEngine(cfgMgr, db, marketSvc)

	triggerPeriodicReviews := func(now time.Time) {
		kinds := []string{"daily"}
		if now.Weekday() == time.Friday {
			kinds = append(kinds, "weekly")
		}
		if monitor.IsLastWeekdayOfMonth(now) {
			kinds = append(kinds, "monthly")
		}
		go func(ts time.Time, list []string) {
			for _, k := range list {
				rCtx, cancel := context.WithTimeout(context.Background(), 75*time.Second)
				rep, err := monEng.GenerateTradeReview(rCtx, k, ts, nil)
				cancel()
				if err != nil {
					log.Printf("[REVIEW] 自动生成 %s 复盘失败: %v", k, err)
					continue
				}
				log.Printf("[REVIEW] 已归档 %s (#%d · %s)", rep.Title, rep.ID, rep.Model)
				notify.SendAll(context.Background(), cfgMgr.Get(), rep.Title, rep.Content)
			}
		}(now, kinds)
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	snap0 := eng.SnapshotState()
	cfg := cfgMgr.Get()
	activeMkt := snap0.Market
	loc := livetrade.MarketLocation(activeMkt)
	currSym := snap0.CurrencySymbol
	mktLabelFor := func(m string) string {
		if config.IsHKMarket(m) {
			return "港股"
		}
		return "美股"
	}
	mktName := mktLabelFor(activeMkt)

	var (
		logMu           sync.Mutex
		lastDecID       int64
		lastTradeID     int64
		lastSentimentAt time.Time
	)
	if len(snap0.Decisions) > 0 {
		lastDecID = snap0.Decisions[0].ID
	}
	if len(snap0.Trades) > 0 {
		lastTradeID = snap0.Trades[0].ID
	}

	eng.OnChange(func() {
		s := eng.SnapshotState()
		cs := s.CurrencySymbol
		if cs == "" {
			cs = currSym
		}
		logMu.Lock()
		defer logMu.Unlock()
		if !s.Sentiment.UpdatedAt.IsZero() && s.Sentiment.UpdatedAt.After(lastSentimentAt) {
			lastSentimentAt = s.Sentiment.UpdatedAt
			promotedStr := "无新增"
			if len(s.Sentiment.PromotedSymbols) > 0 {
				promotedStr = ""
				for i, sym := range s.Sentiment.PromotedSymbols {
					if i > 0 {
						promotedStr += ","
					}
					promotedStr += market.DisplayCode(sym)
				}
			}
			log.Printf("[SENTIMENT] regime=%s news=%d picks=%d promoted=[%s] | %s",
				s.Sentiment.MarketRegime, s.Sentiment.NewsCount, len(s.Sentiment.Picks), promotedStr, s.Sentiment.Summary)
			for _, pk := range s.Sentiment.Picks {
				log.Printf("  [CATALYST] %-6s %s %-4s score=%.0f (sent=%.0f tape=%.0f) %s%s (%+.2f%%) | %s",
					market.DisplayCode(pk.Symbol), pk.Direction, pk.Tag, pk.CompositeScore, pk.SentimentScore, pk.TapeScore,
					cs, pk.Last.StringFixed(2), pk.ChangePct, pk.Catalyst)
			}
		}
		if len(s.Decisions) > 0 && s.Decisions[0].ID > lastDecID && s.Decisions[0].Status != "pending" {
			d := s.Decisions[0]
			lastDecID = d.ID
			log.Printf("[DECISION #%d] %s %s notional=%s%s conf=%.2f status=%s reject=%q | %s",
				d.ID, d.Action, market.DisplayCode(d.Symbol), cs, d.NotionalUSD, d.Confidence, d.Status, d.RejectReason, d.Reason)
			if d.Monologue != "" {
				log.Printf("[MONOLOGUE #%d] %s", d.ID, d.Monologue)
			}
		}
		if len(s.Trades) > 0 && s.Trades[0].ID > lastTradeID {
			tr := s.Trades[0]
			lastTradeID = tr.ID
			log.Printf("[FILL #%d] %s %s shares=%s @ %s%s notional=%s%s fee=%s%s realized=%s%s cash=%s%s",
				tr.ID, tr.Side, market.DisplayCode(tr.Symbol), tr.Shares, cs, tr.FillPrice, cs, tr.NotionalUSD, cs, tr.FeeUSD, cs, tr.RealizedPnL, cs, tr.CashAfter)
		}
	})

	// Pre-sync Longbridge broker balance on startup for full audit visibility.
	if cfg.IsLongbridgeExecution() {
		bCtx, bCancel := context.WithTimeout(context.Background(), 10*time.Second)
		if info, err := eng.SyncBrokerInfo(bCtx); err != nil {
			log.Printf("[BROKER] 初始同步长桥账户失败: %v", err)
		} else {
			log.Printf("[BROKER] 长桥已连接 | channel=%s | currency=%s | available=%s%s | net_assets=%s%s | 硬上限=%s%.0f",
				info.Channel, info.Currency, currSym, info.AvailableCash.StringFixed(2),
				currSym, info.NetAssets.StringFixed(2), currSym, cfg.BudgetFor(activeMkt))
		}
		bCancel()
	}

	targetDay := time.Now().In(loc).Format("2006-01-02")
	startedAuto := false
	inLunchBreak := false

	startTrading := func(reason string) {
		if err := eng.StartFeed(); err != nil {
			log.Printf("[DAEMON] 连接长桥失败（后台将自动重试）: %v", err)
		}
		if err := eng.StartAuto(); err != nil {
			log.Printf("[DAEMON] 启动自动交易失败: %v", err)
			return
		}
		startedAuto = true
		s := eng.SnapshotState()
		activeMkt = s.Market
		loc = livetrade.MarketLocation(activeMkt)
		currSym = s.CurrencySymbol
		mktName = mktLabelFor(activeMkt)
		log.Printf("[DAEMON] %s | pref=%s market=%s mode=%s cap=%s%.0f | model=%s | connected=%v (%d只) | equity=%s%s cash=%s%s alpha=%+.2f%% | nextRun=%s | sessionClose=%s",
			reason, s.MarketPref, activeMkt, s.ExecutionMode, currSym, cfg.BudgetFor(activeMkt),
			cfg.FastModel, s.FeedStatus.Connected, s.FeedStatus.Subscribed,
			currSym, s.TotalEquity.StringFixed(2), currSym, s.Cash.StringFixed(2), s.AlphaPct,
			s.NextRunAt.Local().Format("15:04:05"), s.SessionClose.Local().Format("01-02 15:04"))
	}

	if snap0.MarketClosed {
		openDay := snap0.SessionOpen.In(loc).Format("2006-01-02")
		if untilClose && openDay != targetDay {
			log.Printf("[DAEMON] %s今日已休市，下次开盘 %s，退出", mktName, snap0.SessionOpen.Local().Format("2006-01-02 15:04 MST"))
			return
		}
		log.Printf("[DAEMON] %s当前盘前/午休（pref=%s phase=%s），等待 %s 自动开盘启动 | mode=%s cap=%s%.0f | model=%s",
			mktName, snap0.MarketPref, snap0.SessionPhase, snap0.SessionOpen.Local().Format("2006-01-02 15:04 MST"),
			snap0.ExecutionMode, currSym, cfg.BudgetFor(activeMkt), cfg.FastModel)
	} else {
		startTrading(fmt.Sprintf("AI %s直播间已启动", mktName))
	}

	heartbeat := time.NewTicker(10 * time.Minute)
	defer heartbeat.Stop()
	closeCheck := time.NewTicker(10 * time.Second)
	defer closeCheck.Stop()

	for {
		select {
		case sig := <-sigCh:
			log.Printf("[DAEMON] 收到退出信号 %v，正在优雅关闭…", sig)
			return
		case <-heartbeat.C:
			cur := eng.SnapshotState()
			posStr := "空仓"
			if len(cur.Positions) > 0 {
				posStr = ""
				for i, p := range cur.Positions {
					if i > 0 {
						posStr += ", "
					}
					posStr += fmt.Sprintf("%s(%+.2f%%,%.0f%%)", market.DisplayCode(p.Symbol), p.UnrealizedPct, p.WeightPct)
				}
			}
			benchCode := market.DisplayCode(cur.BenchmarkSymbol)
			hbSym := cur.CurrencySymbol
			if hbSym == "" {
				hbSym = currSym
			}
			log.Printf("[HEARTBEAT] phase=%s | equity=%s%s (%+.2f%%) | %s=%+.2f%% | alpha=%+.2f%% | realized=%s%s | fees=%s%s | pos=[%s] | next=%s",
				cur.SessionPhase, hbSym, cur.TotalEquity.StringFixed(2), cur.TotalReturnPct,
				benchCode, cur.BenchmarkRetPct, cur.AlphaPct,
				hbSym, cur.RealizedPnLUSD.StringFixed(2), hbSym, cur.TotalFeesUSD.StringFixed(4), posStr,
				cur.NextRunAt.Local().Format("15:04:05"))
		case <-closeCheck.C:
			cur := eng.SnapshotState()
			// Handle automatic market rotation (e.g. HK closed at 16:00 -> auto rotated to US).
			if cur.Market != activeMkt {
				if startedAuto {
					triggerPeriodicReviews(time.Now())
				}
				if untilClose && startedAuto {
					log.Printf("[EOD] %s已收盘，自动切往下一市场 %s，--until-close 模式正常结束。", mktName, mktLabelFor(cur.Market))
					return
				}
				activeMkt = cur.Market
				loc = livetrade.MarketLocation(activeMkt)
				currSym = cur.CurrencySymbol
				mktName = mktLabelFor(activeMkt)
				targetDay = time.Now().In(loc).Format("2006-01-02")
				startedAuto = false
				inLunchBreak = false
				eng.RefreshMode()
				log.Printf("[ROTATE] 已自动切换市场 -> %s (%s) | 硬上限=%s%.0f | 下次开盘 %s",
					mktName, cur.Currency, currSym, cfg.BudgetFor(activeMkt), cur.SessionOpen.Local().Format("2006-01-02 15:04 MST"))
				continue
			}

			if !cur.MarketClosed {
				if !startedAuto {
					startTrading(fmt.Sprintf("%s正式开盘，自动启动 AI 直播间", mktName))
				} else if inLunchBreak {
					inLunchBreak = false
					if !cur.FeedStatus.Connected {
						if err := eng.StartFeed(); err != nil {
							log.Printf("[DAEMON] 午盘重连长桥失败: %v", err)
						}
					}
					log.Printf("[DAEMON] 午休结束，%s下午盘恢复交易 | connected=%v (%d只) | next=%s | close=%s",
						mktName, eng.SnapshotState().FeedStatus.Connected, eng.SnapshotState().FeedStatus.Subscribed,
						cur.NextRunAt.Local().Format("15:04:05"), cur.SessionClose.Local().Format("15:04"))
				}
				continue
			}

			// Market is currently closed: check whether it is HKEX lunch break vs final EOD close.
			if cur.SessionPhase == "lunch_break" {
				if !inLunchBreak {
					inLunchBreak = true
					log.Printf("[LUNCH] 港股午间休市 (12:00-13:00 HKT) · 等待 13:00 自动恢复 | 午盘净值=%s%s (%+.2f%%) | 持仓=%d只",
						currSym, cur.TotalEquity.StringFixed(2), cur.TotalReturnPct, len(cur.Positions))
				}
				continue
			}

			openDay := cur.SessionOpen.In(loc).Format("2006-01-02")
			if untilClose && (startedAuto || openDay != targetDay) {
				benchCode := market.DisplayCode(cur.BenchmarkSymbol)
				log.Printf("[EOD] %s已收盘打烊 | 最终净值=%s%s (%+.2f%%) | %s=%+.2f%% | Alpha=%+.2f%% | 胜率=%.0f%% (%d/%d) | 已实现=%s%s | 费用=%s%s",
					mktName, currSym, cur.TotalEquity.StringFixed(2), cur.TotalReturnPct,
					benchCode, cur.BenchmarkRetPct, cur.AlphaPct,
					cur.WinRatePct, cur.WinCount, cur.ClosedSellCount,
					currSym, cur.RealizedPnLUSD.StringFixed(2), currSym, cur.TotalFeesUSD.StringFixed(4))
				return
			}
		}
	}
}
