package views

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dyike/keel/ui/el"
	"github.com/dyike/keel/ui/window"
	"github.com/shopspring/decimal"

	"github.com/dyike/CortexGo/internal/config"
	"github.com/dyike/CortexGo/internal/livetrade"
	"github.com/dyike/CortexGo/internal/market"
	"github.com/dyike/CortexGo/internal/storage"
	"github.com/dyike/CortexGo/internal/ui"
)

type stubFeed struct {
	quotes map[string]livetrade.QuoteSnapshot
}

func (f *stubFeed) Start(context.Context, []string) error           { return nil }
func (f *stubFeed) UpdateSymbols(context.Context, []string) error   { return nil }
func (f *stubFeed) Stop()                                           {}
func (f *stubFeed) OnUpdate(func(livetrade.QuoteSnapshot))          {}
func (f *stubFeed) Status() livetrade.FeedStatus                    { return livetrade.FeedStatus{Connected: true, Subscribed: len(f.quotes)} }
func (f *stubFeed) Snapshot(sym string) (livetrade.QuoteSnapshot, bool) {
	q, ok := f.quotes[sym]
	return q, ok
}
func (f *stubFeed) AllSnapshots() map[string]livetrade.QuoteSnapshot {
	out := make(map[string]livetrade.QuoteSnapshot, len(f.quotes))
	for k, v := range f.quotes {
		out[k] = v
	}
	return out
}
func (f *stubFeed) Candlesticks(context.Context, string, market.Period, int) ([]market.KLineBar, error) {
	return nil, nil
}
func (f *stubFeed) FetchBatchQuotes(_ context.Context, syms []string) ([]livetrade.QuoteSnapshot, error) {
	out := make([]livetrade.QuoteSnapshot, 0, len(syms))
	for _, s := range syms {
		if q, ok := f.quotes[s]; ok {
			out = append(out, q)
		}
	}
	return out, nil
}

func TestLiveTradePageSwitchMarketAndDiscoverUI(t *testing.T) {
	ui.RegisterThemes()
	ui.ApplyTheme("dark")

	tmp := t.TempDir()
	cfgMgr, err := config.NewManager(filepath.Join(tmp, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	_ = cfgMgr.Update(func(c *config.Config) {
		c.LiveMarket = config.LiveMarketHK
		c.LiveExecutionMode = config.LiveModeLongbridge
		c.LiveHKWatchlist = []string{"hk00700", "hk09988", "hk03690", "hk09618", "hk09999"}
		c.LiveWatchlist = []string{"usNVDA", "usAAPL", "usMSFT", "usTSLA"}
	})
	db, err := storage.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Now()
	mkQ := func(sym string, last, prev, high, low float64) livetrade.QuoteSnapshot {
		return livetrade.QuoteSnapshot{
			Symbol:     sym,
			Last:       decimal.NewFromFloat(last),
			PrevClose:  decimal.NewFromFloat(prev),
			High:       decimal.NewFromFloat(high),
			Low:        decimal.NewFromFloat(low),
			Volume:     10_000_000,
			Turnover:   decimal.NewFromFloat(5e8),
			QuoteTime:  now,
			ReceivedAt: now,
		}
	}
	feed := &stubFeed{
		quotes: map[string]livetrade.QuoteSnapshot{
			"hk02800": mkQ("hk02800", 22.80, 22.46, 22.90, 22.40),
			"hk09999": mkQ("hk09999", 176.00, 167.40, 177.20, 169.00),
			"hk00700": mkQ("hk00700", 360.60, 344.60, 365.00, 350.00),
			"hk03690": mkQ("hk03690", 70.95, 68.35, 72.00, 69.00),
			"hk01299": mkQ("hk01299", 73.05, 71.65, 73.80, 71.20),
			"hk07200": mkQ("hk07200", 4.50, 4.35, 4.60, 4.40),
			"hk09618": mkQ("hk09618", 107.00, 103.90, 108.00, 105.00),
			"hk00941": mkQ("hk00941", 79.30, 78.10, 79.40, 78.00),
			"usQQQ":   mkQ("usQQQ", 518.50, 514.00, 520.00, 513.00),
			"usNVDA":  mkQ("usNVDA", 142.80, 136.50, 143.50, 137.00),
			"usAVGO":  mkQ("usAVGO", 238.40, 229.10, 239.00, 230.00),
			"usMU":    mkQ("usMU", 112.60, 107.80, 113.20, 108.50),
			"usAAPL":  mkQ("usAAPL", 254.20, 250.00, 255.00, 249.50),
		},
	}

	eng := livetrade.NewEngineWithDeps(cfgMgr, db, nil, feed, nil)
	defer eng.Close()

	// Populate HK discoveries first
	if _, err := eng.DiscoverOpportunities(context.Background(), 10); err != nil {
		t.Fatalf("HK DiscoverOpportunities: %v", err)
	}

	page := NewLiveTradePage(cfgMgr, eng, nil, nil)
	page.archiveOpen = page.snap.SessionOpen
	page.ledgerTab = "discover"
	page.ledgerToggle.SetValue("发现标的")
	page.expandedPane = "ledger"

	if page.snap.Market != config.LiveMarketHK || len(page.snap.Discoveries) == 0 {
		t.Fatalf("expected HK discoveries loaded, got mkt=%s len=%d", page.snap.Market, len(page.snap.Discoveries))
	}

	w := window.OpenHeadless(window.Options{
		Title:   "LiveTrade Discover Test",
		Width:   1280,
		Height:  760,
		Content: el.Root(page),
	})
	defer w.Close()

	saveDir := os.Getenv("CORTEX_SAVE_SCREENSHOTS")
	capture := func(name string) {
		pngBytes, err := w.Screenshot()
		if err != nil {
			t.Fatalf("Screenshot(%s): %v", name, err)
		}
		if len(pngBytes) < 1024 {
			t.Fatalf("Screenshot(%s) too small: %d", name, len(pngBytes))
		}
		if saveDir != "" {
			_ = os.WriteFile(filepath.Join(saveDir, name), pngBytes, 0o644)
		}
	}

	capture("discover_hk_dark.png")

	ui.ApplyTheme("light")
	capture("discover_hk_light.png")

	// Switch to US: page state, market, currency, selectedSymbol, and discoveries MUST switch completely!
	ui.ApplyTheme("dark")
	page.switchMarket(config.LiveMarketUS)

	if page.snap.Market != config.LiveMarketUS {
		t.Fatalf("expected switched market=us, got %s", page.snap.Market)
	}
	if page.snap.Currency != "USD" || page.selectedSymbol != "usNVDA" {
		t.Fatalf("expected USD & usNVDA after switch, got curr=%s sym=%s", page.snap.Currency, page.selectedSymbol)
	}
	if page.snap.MarketClosed && !page.archiveOpen.Equal(page.snap.SessionOpen) {
		t.Fatalf("expected archiveOpen synced to US SessionOpen so workspace stays visible")
	}
	// Must NOT retain HK discoveries after switching to US
	for _, d := range page.snap.Discoveries {
		if d.Symbol[:2] == "hk" {
			t.Fatalf("stale HK discovery leaked into US view: %s", d.Symbol)
		}
	}
	// Populate US discoveries synchronously and verify US table renders cleanly
	if _, err := eng.DiscoverOpportunities(context.Background(), 10); err != nil {
		t.Fatalf("US DiscoverOpportunities: %v", err)
	}
	page.snap = eng.SnapshotState()
	if len(page.snap.Discoveries) == 0 || page.snap.Discoveries[0].Symbol[:2] != "us" {
		t.Fatalf("expected US discoveries after scan, got %+v", page.snap.Discoveries)
	}
	capture("discover_us_dark.png")

	// Also capture full non-expanded workspace at standard 1280x800 inner size (1060x720) with 60 K-line bars!
	_ = cfgMgr.Update(func(c *config.Config) {
		c.LiveWatchlist = []string{
			"usNVDA", "usAAPL", "usTSLA", "usMSFT", "usMETA", "usAMZN",
			"usAMD", "usPLTR", "usXLE", "usPSQ", "usTLT", "usXOM", "usCVX", "usIBIT", "usMSTR",
		}
	})
	page.snap = eng.SnapshotState()
	page.expandedPane = ""
	bars := make([]market.KLineBar, 60)
	base := 134.0
	for i := range bars {
		o := base + float64(i%7-3)*0.4
		c := o + float64((i*3)%5-2)*0.35
		hi := o
		if c > hi {
			hi = c
		}
		lo := o
		if c < lo {
			lo = c
		}
		bars[i] = market.KLineBar{
			Time:      now.Add(time.Duration(i-60) * 5 * time.Minute).Format("2006-01-02 15:04"),
			Open:      o,
			High:      hi + 0.4,
			Low:       lo - 0.35,
			Close:     c,
			Volume:    float64(100000 + i*1500),
			ChangePct: (c - o) / o * 100,
		}
		base = c
	}
	page.chartView.SetBars(bars)
	page.chartLoading = false
	page.chartErr = ""

	wStd := window.OpenHeadless(window.Options{
		Title:   "LiveTrade Standard 1280x800 Inner",
		Width:   1060,
		Height:  720,
		Content: el.Root(page),
	})
	defer wStd.Close()
	_, _ = wStd.Screenshot() // prime LastSize geometry
	pngStd, err := wStd.Screenshot()
	if err != nil {
		t.Fatalf("Screenshot(std): %v", err)
	}
	if saveDir != "" {
		_ = os.WriteFile(filepath.Join(saveDir, "workspace_1280x800.png"), pngStd, 0o644)
	}
}

func TestWatchKLinePageUnifiedDesk(t *testing.T) {
	ui.RegisterThemes()
	ui.ApplyTheme("dark")

	tmp := t.TempDir()
	cfgMgr, err := config.NewManager(filepath.Join(tmp, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	_ = cfgMgr.Update(func(c *config.Config) {
		c.LiveWatchlist = []string{"usNVDA", "usAAPL", "usTSLA", "usMSFT"}
		c.LiveHKWatchlist = []string{"hk00700", "hk09988", "hk03690"}
	})
	db, err := storage.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	_ = db.UpsertWatchItem(storage.WatchItem{Symbol: "sh600519", Name: "贵州茅台", Market: market.MarketCN, Shares: 100, CostPrice: 1480})
	_ = db.UpsertWatchItem(storage.WatchItem{Symbol: "hk00700", Name: "腾讯控股", Market: market.MarketHK})
	_ = db.UpsertWatchItem(storage.WatchItem{Symbol: "usNVDA", Name: "英伟达", Market: market.MarketUS})

	eng := livetrade.NewEngineWithDeps(cfgMgr, db, nil, nil, nil)
	defer eng.Close()

	desk := NewWatchKLinePage(db, market.NewService(), cfgMgr, eng, nil, nil, nil)
	now := time.Now()
	desk.quotes["sh600519"] = market.Quote{Symbol: "sh600519", Name: "贵州茅台", Price: 1528.00, PrevClose: 1510.00, Change: 18.00, ChangePct: 1.19, Open: 1512, High: 1535, Low: 1508, Amount: 420000}
	desk.quotes["hk00700"] = market.Quote{Symbol: "hk00700", Name: "腾讯控股", Price: 360.60, PrevClose: 344.60, Change: 16.00, ChangePct: 4.64, Open: 350, High: 365, Low: 349, Amount: 9.8e9}
	desk.quotes["usNVDA"] = market.Quote{Symbol: "usNVDA", Name: "英伟达", Price: 142.80, PrevClose: 136.50, Change: 6.30, ChangePct: 4.62, Open: 138, High: 143.5, Low: 137.2, Amount: 3.1e10}
	desk.quotes["usAAPL"] = market.Quote{Symbol: "usAAPL", Name: "苹果", Price: 254.20, PrevClose: 250.00, Change: 4.20, ChangePct: 1.68}
	desk.quotes["hk09988"] = market.Quote{Symbol: "hk09988", Name: "阿里巴巴-W", Price: 83.85, PrevClose: 81.50, Change: 2.35, ChangePct: 2.88}
	desk.rebuildEntries()

	// Seed realistic K-line bars for visual verification
	desk.selectedSym = "usNVDA"
	desk.kline.symbol = "usNVDA"
	desk.kline.name = "英伟达"
	desk.kline.mkt = market.MarketUS
	desk.kline.quote = desk.quotes["usNVDA"]
	bars := make([]market.KLineBar, 80)
	base := 130.0
	for i := range bars {
		o := base + float64(i%7-3)*0.45
		c := o + float64((i*3)%5-2)*0.4
		hi, lo := o, o
		if c > hi {
			hi = c
		}
		if c < lo {
			lo = c
		}
		bars[i] = market.KLineBar{
			Time:      now.AddDate(0, 0, i-80).Format("2006-01-02"),
			Open:      o,
			High:      hi + 0.6,
			Low:       lo - 0.5,
			Close:     c,
			Volume:    float64(20000000 + i*250000),
			ChangePct: (c - o) / o * 100,
		}
		base = c
	}
	desk.kline.chartView.SetBars(bars)
	desk.kline.loading = false

	// Verify "live" filter lists all US + HK AI-subscribed stocks
	desk.activeFilter = "live"
	desk.rebuildEntries()
	if len(desk.entries) != 7 {
		t.Fatalf("expected 7 AI-subscribed entries across US+HK, got %d", len(desk.entries))
	}
	desk.activeFilter = "all"
	desk.rebuildEntries()

	w := window.OpenHeadless(window.Options{
		Title:   "Unified WatchKLine Desk",
		Width:   1060,
		Height:  740,
		Content: el.Root(desk),
	})
	defer w.Close()

	saveDir := os.Getenv("CORTEX_SAVE_SCREENSHOTS")
	pngDark, err := w.Screenshot()
	if err != nil {
		t.Fatalf("Screenshot(dark): %v", err)
	}
	if saveDir != "" {
		_ = os.WriteFile(filepath.Join(saveDir, "watch_kline_dark.png"), pngDark, 0o644)
	}

	ui.ApplyTheme("light")
	pngLight, err := w.Screenshot()
	if err != nil {
		t.Fatalf("Screenshot(light): %v", err)
	}
	if saveDir != "" {
		_ = os.WriteFile(filepath.Join(saveDir, "watch_kline_light.png"), pngLight, 0o644)
	}
}
