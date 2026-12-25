package livetrade

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/shopspring/decimal"

	"github.com/dyike/CortexGo/internal/config"
	"github.com/dyike/CortexGo/internal/indicator"
	"github.com/dyike/CortexGo/internal/market"
	"github.com/dyike/CortexGo/internal/storage"
)

// LivePositionView enriches a persisted position with real-time mark-to-market metrics.
type LivePositionView struct {
	Symbol        string
	Shares        decimal.Decimal
	AvgCost       decimal.Decimal
	LastPrice     decimal.Decimal
	MarketValue   decimal.Decimal
	UnrealizedPnL decimal.Decimal
	UnrealizedPct float64
	WeightPct     float64
	Stale         bool
}

// HunterRank represents a ranked candidate in the AI watchlist hunter strip.
type HunterRank struct {
	Symbol string
	Score  int
	Held   bool
}

const (
	defaultMaxSpreadPct        = 1.5
	defaultMaxPriceDriftPct    = 1.5
	defaultMaxDailyDrawdownPct = 5.0
	defaultMaxDailyBuys        = swingMaxDailyBuys
	defaultSymbolCooldownMin   = swingSymbolCooldownMin
	defaultFlipCooldownMin     = swingFlipCooldownMin
	defaultHardStopPct         = swingMinHardStopPct
	defaultMaxRoundTripCostPct = swingMaxRoundTripCostPct
)

type dailyTrendCacheEntry struct {
	trend      string
	distMA20   float64
	fetchedAt  time.Time
}

// EngineSnapshot is a thread-safe point-in-time view of the entire live trading room for UI rendering.
type EngineSnapshot struct {
	MarketPref           string // "auto" | "us" | "hk"
	Market               string // resolved active market: "us" | "hk"
	Currency             string // "USD" | "HKD"
	CurrencySymbol       string // "$" | "HK$"
	SessionPhase         string // "open_drive" | "morning_session" | "lunch_break" | "afternoon_open" | "afternoon_session" | "closing_bell" | "closed" ...
	MarketClosed         bool
	SessionOpen          time.Time
	SessionClose         time.Time
	ExecutionMode        string // "local" | "longbridge"
	BudgetCapUSD         decimal.Decimal
	BudgetRemainingUSD   decimal.Decimal
	BrokerInfo           BrokerAccountInfo
	AutoRunning          bool
	Deciding             bool
	StreamingText        string
	LastError            string
	NextRunAt            time.Time
	FeedStatus           FeedStatus
	Watchlist            []string
	BenchmarkSymbol      string
	Account              storage.LiveAccount
	InitialCash          decimal.Decimal
	Cash                 decimal.Decimal
	MarketValue          decimal.Decimal
	TotalEquity          decimal.Decimal
	TotalPnL             decimal.Decimal
	TotalReturnPct       float64
	RealizedPnLUSD       decimal.Decimal
	PositionWeightPct    float64
	BenchmarkRetPct      float64
	AlphaPct             float64
	WinRatePct           float64
	WinCount             int
	ClosedSellCount      int
	MaxDrawdownPct       float64
	DailyDrawdownPct     float64
	CircuitBreakerActive bool
	TotalFeesUSD         decimal.Decimal
	TotalInputTokens     int
	TotalOutputTokens    int
	DecisionCount        int
	RadarScores          [6]float64
	LatestDecisionSymbol string
	LatestConfidence     float64
	LatestStance         string
	LatestPlanNote       string
	HunterRanks          []HunterRank
	Discoveries          []DiscoveredStock
	Sentiment            SentimentReport
	SymbolNames          map[string]string
	Quotes               map[string]QuoteSnapshot
	Positions            []LivePositionView
	Trades               []storage.LiveTrade
	Decisions            []storage.LiveDecision
	EquityPoints         []storage.LiveEquityPoint
}

// TradeAudit bundles a trade with the exact AI decision and market snapshot that produced it.
type TradeAudit struct {
	Trade    storage.LiveTrade
	Decision storage.LiveDecision
}

// Engine orchestrates the $100 US AI paper trading room:
// Longbridge real-time feed + 5m indicator snapshot + OpenAI Responses API + atomic SQLite ledger.
type Engine struct {
	cfgMgr          *config.Manager
	db              *storage.DB
	marketSvc       *market.Service
	feed            MarketFeed
	aiClient        DecisionProvider
	sentimentClient SentimentProvider
	newsProvider    NewsProvider
	broker          OrderBroker

	mu               sync.RWMutex
	account          storage.LiveAccount
	brokerInfoByMkt  map[string]BrokerAccountInfo
	autoRunning      bool
	deciding      bool
	streamingText string
	lastError     string
	nextRunAt        time.Time
	discoveriesByMkt map[string][]DiscoveredStock
	sentimentByMkt   map[string]SentimentReport
	posPeakPct       map[string]float64
	dailyTrendCache  map[string]dailyTrendCacheEntry
	listeners        []func()
	sessionCloseCBs  []func(closedMarket string, at time.Time)
	lastSessionMkt   string
	wasSessionOpen   bool

	loopMu        sync.Mutex
	feedStartMu   sync.Mutex
	loopCancel    context.CancelFunc
	now           func() time.Time
	watchCancel   context.CancelFunc
	feedWanted    bool
	closed        bool
	feedCancel    context.CancelFunc
	quoteNotifyCh chan struct{}
	stopNotifyCh  chan struct{}
}

// NewEngine initializes the live trading engine and immediately restores the persisted ledger from SQLite.
func NewEngine(cfgMgr *config.Manager, db *storage.DB, marketSvc *market.Service) *Engine {
	e := NewEngineWithDeps(
		cfgMgr,
		db,
		marketSvc,
		NewLongbridgeFeed(cfgMgr),
		NewOpenAIResponsesClient(cfgMgr),
	)
	e.broker = NewLongbridgeBroker(cfgMgr)
	if cfg := cfgMgr.Get(); cfg.IsLongbridgeExecution() && cfg.IsLongbridgeConfigured() {
		go func() {
			sCtx, sCancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer sCancel()
			_, _ = e.SyncBrokerInfo(sCtx)
		}()
	}
	ctx, cancel := context.WithCancel(context.Background())
	e.watchCancel = cancel
	if cfgMgr.Get().LiveAutoEnabled {
		go func() {
			e.ArmAuto()
		}()
	}
	go e.watchSessions(ctx)
	return e
}

// NewEngineWithDeps constructs an Engine with injectable feed and decision providers (for tests).
func NewEngineWithDeps(
	cfgMgr *config.Manager,
	db *storage.DB,
	marketSvc *market.Service,
	feed MarketFeed,
	aiClient DecisionProvider,
) *Engine {
	cfg := cfgMgr.Get()
	initMkt := ResolveLiveMarket(cfg.LiveMarket, time.Now())
	initCash := decimal.NewFromFloat(cfg.InitialCashFor(initMkt)).StringFixed(6)
	accName := storage.DefaultLiveAccountName
	if config.IsHKMarket(initMkt) {
		accName = storage.DefaultHKLiveAccountName
	}
	acc, err := db.GetOrCreateLiveAccount(accName, initCash, cfg.BenchmarkFor(initMkt))
	if err != nil {
		acc = storage.LiveAccount{
			Name:            accName,
			Currency:        cfg.CurrencyFor(initMkt),
			InitialCash:     initCash,
			Cash:            initCash,
			BenchmarkSymbol: cfg.BenchmarkFor(initMkt),
		}
	}

	e := &Engine{
		cfgMgr:           cfgMgr,
		db:               db,
		marketSvc:        marketSvc,
		feed:             feed,
		aiClient:         aiClient,
		account:          acc,
		brokerInfoByMkt:  make(map[string]BrokerAccountInfo),
		discoveriesByMkt: make(map[string][]DiscoveredStock),
		sentimentByMkt:   make(map[string]SentimentReport),
		posPeakPct:       make(map[string]float64),
		dailyTrendCache:  make(map[string]dailyTrendCacheEntry),
		now:              time.Now,
		quoteNotifyCh:    make(chan struct{}, 1),
		stopNotifyCh:     make(chan struct{}),
	}
	e.account = e.loadActiveAccount()

	go e.runQuoteNotifier()

	if feed != nil {
		feed.OnUpdate(func(q QuoteSnapshot) {
			e.maybeInitBenchmarkBase(q)
			// Never run SQLite / UI work synchronously inside Longbridge's WebSocket
			// dispatch goroutine; coalesce high-frequency ticks at ~4 Hz instead.
			e.scheduleQuoteNotify()
		})
	}
	return e
}

func (e *Engine) scheduleQuoteNotify() {
	select {
	case e.quoteNotifyCh <- struct{}{}:
	default:
	}
}

func (e *Engine) runQuoteNotifier() {
	const minInterval = 250 * time.Millisecond
	for {
		select {
		case <-e.stopNotifyCh:
			return
		case <-e.quoteNotifyCh:
			e.notify()
			timer := time.NewTimer(minInterval)
			select {
			case <-e.stopNotifyCh:
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}
}

// RefreshMode refreshes the active ledger (market US/HK & local vs Longbridge budget account) and notifies UI.
func (e *Engine) RefreshMode() {
	acc := e.loadActiveAccount()
	e.mu.Lock()
	if e.account.Name != acc.Name {
		e.lastError = ""
	}
	e.account = acc
	e.mu.Unlock()
	if e.feed != nil && e.feed.Status().Connected {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			_ = e.feed.UpdateSymbols(ctx, e.allSubscribedSymbols())
		}()
	}
	if e.cfgMgr.Get().IsLongbridgeExecution() && e.broker != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			_, _ = e.SyncBrokerInfo(ctx)
		}()
	}
	e.notify()
}

func (e *Engine) activeMarket(now time.Time) string {
	return ResolveLiveMarket(e.cfgMgr.Get().LiveMarket, now)
}

// SyncBrokerInfo performs a read-only sync of Longbridge available cash (USD or HKD) and positions.
func (e *Engine) SyncBrokerInfo(ctx context.Context) (BrokerAccountInfo, error) {
	if e.broker == nil {
		return BrokerAccountInfo{}, fmt.Errorf("未配置长桥交易执行器")
	}
	cfg := e.cfgMgr.Get()
	mkt := e.activeMarket(e.now())
	currency := cfg.CurrencyFor(mkt)
	var (
		info BrokerAccountInfo
		err  error
	)
	if mcb, ok := e.broker.(MultiCurrencyBroker); ok {
		info, err = mcb.AccountInfoForCurrency(ctx, currency)
	} else {
		info, err = e.broker.AccountInfo(ctx)
	}
	e.mu.Lock()
	if e.brokerInfoByMkt == nil {
		e.brokerInfoByMkt = make(map[string]BrokerAccountInfo)
	}
	e.brokerInfoByMkt[mkt] = info
	e.mu.Unlock()
	e.notify()
	return info, err
}

func (e *Engine) lotSizeFor(ctx context.Context, canon string) int64 {
	_, mkt := market.NormalizeSymbol(canon)
	if mkt != market.MarketHK {
		return 1
	}
	if lp, ok := e.feed.(LotSizeProvider); ok {
		if lot := lp.LotSize(ctx, canon); lot > 0 {
			return lot
		}
	}
	return 100
}

func (e *Engine) activeAccountName(cfg config.Config, mkt string) (name string, initCash float64) {
	if config.IsHKMarket(mkt) {
		if cfg.IsLongbridgeExecution() {
			return storage.BrokerHKLiveAccountName, cfg.BudgetFor(mkt)
		}
		return storage.DefaultHKLiveAccountName, cfg.InitialCashFor(mkt)
	}
	if cfg.IsLongbridgeExecution() {
		return storage.BrokerLiveAccountName, cfg.EffectiveLiveBudgetUSD()
	}
	return storage.DefaultLiveAccountName, cfg.LiveInitialCash
}

func (e *Engine) loadActiveAccount() storage.LiveAccount {
	cfg := e.cfgMgr.Get()
	mkt := e.activeMarket(e.now())
	name, initCashF := e.activeAccountName(cfg, mkt)
	targetInit := decimal.NewFromFloat(initCashF).Round(6)
	initCash := targetInit.StringFixed(6)
	acc, err := e.db.GetOrCreateLiveAccount(name, initCash, cfg.BenchmarkFor(mkt))
	if err != nil {
		e.mu.RLock()
		fallback := e.account
		e.mu.RUnlock()
		return fallback
	}
	if curInit, err := decimal.NewFromString(acc.InitialCash); err == nil && targetInit.IsPositive() && !curInit.Equal(targetInit) {
		delta := targetInit.Sub(curInit)
		curCash, _ := decimal.NewFromString(acc.Cash)
		nextCash := curCash.Add(delta).Round(6)
		if nextCash.IsNegative() {
			nextCash = decimal.Zero
		}
		if err := e.db.UpdateLiveAccountBudget(acc.ID, targetInit.StringFixed(6), nextCash.StringFixed(6)); err == nil {
			acc.InitialCash = targetInit.StringFixed(6)
			acc.Cash = nextCash.StringFixed(6)
		}
	}
	return acc
}

func (e *Engine) executeOrder(ctx context.Context, req FillRequest, mcfg MatchConfig) (storage.LiveTrade, error) {
	cfg := e.cfgMgr.Get()
	mkt := e.activeMarket(e.now())
	if req.AccountName == "" {
		req.AccountName, _ = e.activeAccountName(cfg, mkt)
	}
	if cfg.IsLongbridgeExecution() {
		return e.executeBrokerOrder(ctx, req, mcfg, decimal.NewFromFloat(cfg.BudgetFor(mkt)))
	}
	return NewMatcher(e.db, mcfg).Execute(req)
}

// OnChange registers a UI listener notified on quote ticks, streaming deltas, decisions, and fills.
func (e *Engine) OnChange(fn func()) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.listeners = append(e.listeners, fn)
}

func (e *Engine) notify() {
	e.mu.RLock()
	ls := append([]func(){}, e.listeners...)
	e.mu.RUnlock()
	for _, fn := range ls {
		fn()
	}
}

// watchSessions also runs when only the quote feed or archive is open.
func (e *Engine) watchSessions(ctx context.Context) {
	for {
		now := e.now()
		mkt := e.activeMarket(now)
		open, close := sessionAtForMarket(mkt, now)
		boundary := close
		if now.Before(open) {
			boundary = open
		}
		if !e.waitUntil(ctx, boundary) {
			return
		}
		e.syncSession()
	}
}

// Monotonic timers can pause during laptop suspend. Recheck wall time
// periodically without refreshing the UI or fetching data.
func (e *Engine) waitUntil(ctx context.Context, target time.Time) bool {
	for {
		remaining := target.Sub(e.now())
		if remaining <= 0 {
			return ctx.Err() == nil
		}
		timer := time.NewTimer(min(remaining, time.Minute))
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
	}
}

// OnSessionClose registers a callback invoked once when an active trading session closes or rotates.
func (e *Engine) OnSessionClose(fn func(closedMarket string, at time.Time)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.sessionCloseCBs = append(e.sessionCloseCBs, fn)
}

func (e *Engine) notifySessionClose(closedMkt string, at time.Time) {
	e.mu.RLock()
	cbs := append([]func(string, time.Time){}, e.sessionCloseCBs...)
	e.mu.RUnlock()
	for _, fn := range cbs {
		fn(closedMkt, at)
	}
}

func (e *Engine) syncSession() {
	e.loopMu.Lock()
	now := e.now()
	mkt := e.activeMarket(now)
	open, _ := sessionAtForMarket(mkt, now)
	isClosedNow := now.Before(open)
	resumeFeed := e.feedWanted && !isClosedNow && !e.closed
	e.mu.RLock()
	wantAuto := (e.autoRunning || e.cfgMgr.Get().LiveAutoEnabled) && !e.closed
	prevOpen := e.wasSessionOpen
	prevMkt := e.lastSessionMkt
	e.mu.RUnlock()

	sessionEnded := prevOpen && (isClosedNow || (prevMkt != "" && prevMkt != mkt))
	if isClosedNow && e.feedCancel != nil {
		e.feedCancel()
		e.feedCancel = nil
		e.feed.Stop()
	}
	if isClosedNow && e.loopCancel != nil {
		e.loopCancel()
		e.loopCancel = nil
	}
	e.loopMu.Unlock()

	// Reload active ledger in case auto mode rotated between HK and US.
	acc := e.loadActiveAccount()
	e.mu.Lock()
	e.account = acc
	e.wasSessionOpen = !isClosedNow
	e.lastSessionMkt = mkt
	if isClosedNow {
		e.nextRunAt = time.Time{}
	}
	e.mu.Unlock()
	e.notify()

	if sessionEnded && prevMkt != "" {
		e.notifySessionClose(prevMkt, now)
	}
	if !isClosedNow && wantAuto {
		_ = e.StartAuto()
	} else if resumeFeed {
		_ = e.StartFeed()
	}
}

// StartFeed connects only during the regular session.
// Concurrent calls are serialized so double-clicks or StartAuto never cancel an in-flight handshake.
func (e *Engine) StartFeed() error {
	e.feedStartMu.Lock()
	defer e.feedStartMu.Unlock()

	e.loopMu.Lock()
	if e.closed || e.feed == nil {
		e.loopMu.Unlock()
		return nil
	}
	now := e.now()
	mkt := e.activeMarket(now)
	open, _ := sessionAtForMarket(mkt, now)
	if now.Before(open) {
		e.loopMu.Unlock()
		return ErrMarketClosed
	}
	e.feedWanted = true
	if e.feed.Status().Connected {
		e.loopMu.Unlock()
		updCtx, updCancel := context.WithTimeout(context.Background(), 8*time.Second)
		err := e.feed.UpdateSymbols(updCtx, e.allSubscribedSymbols())
		updCancel()
		if err == nil {
			e.mu.Lock()
			e.lastError = ""
			e.mu.Unlock()
			e.notify()
			return nil
		}
		// Fall through to full reconnect if live refresh failed.
		e.loopMu.Lock()
	}
	if e.feedCancel != nil {
		e.feedCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	e.feedCancel = cancel
	e.loopMu.Unlock()

	err := e.feed.Start(ctx, e.allSubscribedSymbols())
	e.mu.Lock()
	if err != nil {
		if ctx.Err() == nil {
			e.lastError = err.Error()
		}
	} else {
		e.lastError = ""
	}
	e.mu.Unlock()
	if err == nil && e.cfgMgr.Get().IsLongbridgeExecution() && e.broker != nil {
		go func() {
			bCtx, bCancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer bCancel()
			_, _ = e.SyncBrokerInfo(bCtx)
		}()
	}
	e.notify()
	return err
}

// ArmAuto enables persistent automatic trading in the desktop client:
// if a session is open now, it connects Longbridge and starts the decision loop immediately;
// if closed, it arms auto-start so watchSessions launches automatically at next open.
func (e *Engine) ArmAuto() error {
	_ = e.cfgMgr.Update(func(c *config.Config) {
		c.LiveAutoEnabled = true
	})
	now := e.now()
	mkt := e.activeMarket(now)
	open, _ := sessionAtForMarket(mkt, now)
	if now.Before(open) {
		e.mu.Lock()
		e.autoRunning = true
		e.nextRunAt = open
		e.wasSessionOpen = false
		e.lastSessionMkt = mkt
		e.mu.Unlock()
		e.notify()
		return nil
	}
	return e.StartAuto()
}

// DisarmAuto disables persistent automatic trading and stops any running decision loop.
func (e *Engine) DisarmAuto() {
	_ = e.cfgMgr.Update(func(c *config.Config) {
		c.LiveAutoEnabled = false
	})
	e.StopAuto()
}

// StartAuto begins the automatic bar-close AI decision loop (and starts the feed if needed).
func (e *Engine) StartAuto() error {
	now := e.now()
	cfg := e.cfgMgr.Get()
	mkt := e.activeMarket(now)
	open, _ := sessionAtForMarket(mkt, now)
	if now.Before(open) {
		return ErrMarketClosed
	}
	if e.feed != nil && !e.feed.Status().Connected {
		_ = e.StartFeed()
	}

	e.loopMu.Lock()
	if e.loopCancel != nil {
		e.loopCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	e.loopCancel = cancel
	e.loopMu.Unlock()

	e.mu.Lock()
	e.autoRunning = true
	e.wasSessionOpen = true
	e.lastSessionMkt = mkt
	e.nextRunAt = nextDecisionTimeForMarket(mkt, e.now(), cfg.LiveIntervalMinutes)
	e.mu.Unlock()
	e.notify()

	go e.runAutoLoop(ctx)
	return nil
}

// StopAuto pauses the automatic 5-minute AI decision loop (quotes keep streaming).
func (e *Engine) StopAuto() {
	e.loopMu.Lock()
	if e.loopCancel != nil {
		e.loopCancel()
		e.loopCancel = nil
	}
	e.loopMu.Unlock()

	e.mu.Lock()
	e.autoRunning = false
	e.nextRunAt = time.Time{}
	e.mu.Unlock()
	e.notify()
}

// Close shuts down the auto loop and market feed cleanly.
func (e *Engine) Close() {
	if e.watchCancel != nil {
		e.watchCancel()
	}
	e.StopAuto()
	e.loopMu.Lock()
	wasClosed := e.closed
	e.closed = true
	if e.feedCancel != nil {
		e.feedCancel()
		e.feedCancel = nil
	}
	e.loopMu.Unlock()
	if !wasClosed {
		close(e.stopNotifyCh)
	}
	if e.feed != nil {
		e.feed.Stop()
	}
	if e.broker != nil {
		e.broker.Close()
	}
}

func (e *Engine) runAutoLoop(ctx context.Context) {
	// Refresh news-sentiment auto-selection once on startup if stale (non-blocking)
	e.maybeRefreshSentimentAsync(ctx)

	for {
		cfg := e.cfgMgr.Get()
		interval := cfg.LiveIntervalMinutes
		if interval < 1 {
			interval = 5
		}
		next := nextDecisionTimeForMarket(e.activeMarket(e.now()), e.now(), interval)
		e.mu.Lock()
		if ctx.Err() != nil {
			e.mu.Unlock()
			return
		}
		e.nextRunAt = next
		e.mu.Unlock()
		e.notify()

		if !e.waitUntil(ctx, next) {
			return
		}
		// Skip missed bars after waking from sleep.
		if e.now().Sub(next) >= time.Duration(interval)*time.Minute {
			continue
		}
		e.maybeRefreshSentimentAsync(ctx)
		runCtx, cancel := context.WithTimeout(ctx, 75*time.Second)
		_, _ = e.RunDecisionCycle(runCtx)
		cancel()
	}
}

func (e *Engine) maybeRefreshSentimentAsync(ctx context.Context) {
	now := e.now()
	mkt := e.activeMarket(now)
	open, _ := sessionAtForMarket(mkt, now)
	if now.Before(open) {
		return
	}
	e.mu.RLock()
	last := e.sentimentByMkt[mkt].UpdatedAt
	e.mu.RUnlock()
	if !last.IsZero() && now.Sub(last) < sentimentRefreshCadence {
		return
	}
	go func() {
		sCtx, cancel := context.WithTimeout(ctx, 55*time.Second)
		defer cancel()
		_, _ = e.RunSentimentSelection(sCtx, true)
	}()
}

func nextBarCloseTime(now time.Time, intervalMin int) time.Time {
	if intervalMin < 1 {
		intervalMin = 5
	}
	trunc := now.Truncate(time.Duration(intervalMin) * time.Minute)
	// Add 3s buffer after bar close so Longbridge 5m bar is finalized
	next := trunc.Add(time.Duration(intervalMin)*time.Minute + 3*time.Second)
	if !next.After(now) {
		next = next.Add(time.Duration(intervalMin) * time.Minute)
	}
	return next
}

// Candlesticks fetches 5m (or other period) bars from Longbridge first (including on-demand cached
// historical bars during closed hours when configured), falling back to free marketSvc if unavailable.
func (e *Engine) Candlesticks(ctx context.Context, symbol string, period market.Period, count int) ([]market.KLineBar, error) {
	if e.feed != nil && (e.feed.Status().Connected || e.cfgMgr.Get().IsLongbridgeConfigured()) {
		if bars, err := e.feed.Candlesticks(ctx, symbol, period, count); err == nil && len(bars) > 0 {
			return bars, nil
		}
	}
	if e.marketSvc != nil {
		return e.marketSvc.KLine(ctx, symbol, period, market.AdjustQFQ, count)
	}
	return nil, fmt.Errorf("无可用 K 线数据源")
}

// AddWatchSymbol adds a ticker for the active live market (US or HK) to the watchlist and subscribes to it.
func (e *Engine) AddWatchSymbol(raw string) error {
	activeMkt := e.activeMarket(e.now())
	isHK := config.IsHKMarket(activeMkt)
	canon, mkt := market.NormalizeSymbol(raw)
	if isHK {
		if canon == "" || mkt != market.MarketHK {
			return fmt.Errorf("当前为港股时段，请输入港股代码（如 00700 / 9988.HK / 03690）")
		}
	} else {
		if canon == "" || mkt != market.MarketUS {
			return fmt.Errorf("当前为美股时段，请输入美股代码（如 NVDA / AAPL / TSLA）")
		}
	}
	err := e.cfgMgr.Update(func(c *config.Config) {
		list := &c.LiveWatchlist
		if isHK {
			list = &c.LiveHKWatchlist
		}
		for _, s := range *list {
			if strings.EqualFold(s, canon) {
				return
			}
		}
		*list = append(*list, canon)
	})
	if err != nil {
		return err
	}
	if e.feed != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		_ = e.feed.UpdateSymbols(ctx, e.allSubscribedSymbols())
		cancel()
	}
	e.notify()
	return nil
}

// RemoveWatchSymbol removes a ticker from the active live watchlist.
func (e *Engine) RemoveWatchSymbol(symbol string) error {
	isHK := config.IsHKMarket(e.activeMarket(e.now()))
	canon, _ := market.NormalizeSymbol(symbol)
	err := e.cfgMgr.Update(func(c *config.Config) {
		list := &c.LiveWatchlist
		if isHK {
			list = &c.LiveHKWatchlist
		}
		var next []string
		for _, s := range *list {
			if !strings.EqualFold(s, canon) {
				next = append(next, s)
			}
		}
		if len(next) > 0 {
			*list = next
		}
	})
	if err != nil {
		return err
	}
	e.notify()
	return nil
}

// IsLiveSubscribed reports whether symbol is currently in either the US or HK AI live pool.
func (e *Engine) IsLiveSubscribed(symbol string) bool {
	canon, mkt := market.NormalizeSymbol(symbol)
	if canon == "" {
		return false
	}
	cfg := e.cfgMgr.Get()
	var list []string
	switch mkt {
	case market.MarketUS:
		list = cfg.WatchlistFor(config.LiveMarketUS)
	case market.MarketHK:
		list = cfg.WatchlistFor(config.LiveMarketHK)
	default:
		return false
	}
	for _, s := range list {
		c, _ := market.NormalizeSymbol(s)
		if strings.EqualFold(c, canon) {
			return true
		}
	}
	return false
}

// AllLiveSubscribedSymbols returns all canonical symbols subscribed across both US and HK live pools.
func (e *Engine) AllLiveSubscribedSymbols() []string {
	cfg := e.cfgMgr.Get()
	var raw []string
	raw = append(raw, cfg.WatchlistFor(config.LiveMarketUS)...)
	raw = append(raw, cfg.WatchlistFor(config.LiveMarketHK)...)
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, s := range raw {
		c, _ := market.NormalizeSymbol(s)
		if c != "" && !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	return out
}

// ToggleLiveSubscription adds or removes a US/HK symbol from its corresponding AI live watchlist,
// regardless of which market session is currently active.
func (e *Engine) ToggleLiveSubscription(raw string) (bool, error) {
	canon, mkt := market.NormalizeSymbol(raw)
	if canon == "" || (mkt != market.MarketUS && mkt != market.MarketHK) {
		return false, fmt.Errorf("AI 直播间仅支持订阅美股或港股标的（如 NVDA / 00700.HK）")
	}
	isHK := mkt == market.MarketHK
	added := false
	err := e.cfgMgr.Update(func(c *config.Config) {
		list := &c.LiveWatchlist
		if isHK {
			list = &c.LiveHKWatchlist
		}
		if len(*list) == 0 {
			if isHK {
				*list = append([]string{}, c.WatchlistFor(config.LiveMarketHK)...)
			} else {
				*list = append([]string{}, c.WatchlistFor(config.LiveMarketUS)...)
			}
		}
		var next []string
		found := false
		for _, s := range *list {
			cs, _ := market.NormalizeSymbol(s)
			if strings.EqualFold(cs, canon) {
				found = true
				continue
			}
			next = append(next, s)
		}
		if found {
			if len(next) > 0 {
				*list = next
			}
			added = false
		} else {
			*list = append(*list, canon)
			added = true
		}
	})
	if err != nil {
		return false, err
	}
	if e.feed != nil && e.feed.Status().Connected {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			_ = e.feed.UpdateSymbols(ctx, e.allSubscribedSymbols())
		}()
	}
	e.notify()
	return added, nil
}

// ResetAccount resets the active live ledger (US or HK, local or Longbridge budget sub-account).
func (e *Engine) ResetAccount() error {
	cfg := e.cfgMgr.Get()
	mkt := e.activeMarket(e.now())
	acc := e.loadActiveAccount()
	_, initCashF := e.activeAccountName(cfg, mkt)
	initCash := decimal.NewFromFloat(initCashF).StringFixed(6)

	if err := e.db.ResetLiveAccount(acc.ID, initCash, cfg.BenchmarkFor(mkt)); err != nil {
		return err
	}
	refreshed := e.loadActiveAccount()
	e.mu.Lock()
	e.account = refreshed
	e.streamingText = ""
	e.lastError = ""
	e.mu.Unlock()
	e.notify()
	return nil
}

// InspectTradeAudit returns the exact trade record plus the full AI decision and market snapshot that produced it.
func (e *Engine) InspectTradeAudit(tradeID int64) (TradeAudit, error) {
	acc := e.loadActiveAccount()

	trades, err := e.db.ListLiveTrades(acc.ID, 500)
	if err != nil {
		return TradeAudit{}, err
	}
	for _, tr := range trades {
		if tr.ID == tradeID {
			dec, err := e.db.GetLiveDecision(tr.DecisionID)
			if err != nil {
				return TradeAudit{}, err
			}
			return TradeAudit{Trade: tr, Decision: dec}, nil
		}
	}
	return TradeAudit{}, fmt.Errorf("未找到成交记录 #%d", tradeID)
}

// RunDecisionCycle executes one complete 5m AI decision cycle:
// snapshot quotes & indicators -> call OpenAI Responses API (streaming) -> validate & match -> record equity point.
func (e *Engine) RunDecisionCycle(ctx context.Context) (storage.LiveDecision, error) {
	now := e.now()
	cfg := e.cfgMgr.Get()
	mkt := e.activeMarket(now)
	open, close := sessionAtForMarket(mkt, now)
	if now.Before(open) {
		return storage.LiveDecision{}, ErrMarketClosed
	}
	ctx, cancel := context.WithTimeout(ctx, close.Sub(now))
	defer cancel()
	e.mu.Lock()
	if e.deciding {
		e.mu.Unlock()
		return storage.LiveDecision{}, fmt.Errorf("当前已有 AI 决策正在执行中")
	}
	e.deciding = true
	e.streamingText = ""
	e.lastError = ""
	e.mu.Unlock()
	e.notify()

	defer func() {
		e.mu.Lock()
		e.deciding = false
		e.mu.Unlock()
		e.notify()
	}()

	cfg = e.cfgMgr.Get()
	snap := e.SnapshotState()
	payload := e.buildSnapshotPayload(ctx, now, cfg, snap)
	snapJSONBytes, _ := json.Marshal(payload)
	snapJSON := string(snapJSONBytes)

	systemPrompt := buildSystemPrompt(cfg, mkt)
	mktLabel := "美股"
	if config.IsHKMarket(mkt) {
		mktLabel = "港股"
	}
	budgetBase := cfg.InitialCashFor(mkt)
	if cfg.IsLongbridgeExecution() {
		budgetBase = cfg.BudgetFor(mkt)
	}
	userPrompt := fmt.Sprintf("以下是当前 %d 分钟周期收盘时的%s实时行情快照、技术指标与 %s%.2f (%s) 账户状态（JSON）：\n%s\n\n请给出本轮唯一交易决策（BUY / SELL / HOLD）及直播间交易员独白。",
		max(cfg.LiveIntervalMinutes, 1), mktLabel, cfg.CurrencySymbolFor(mkt), budgetBase, cfg.CurrencyFor(mkt), snapJSON)

	// Fetching bars may have crossed the closing bell.
	if !e.now().Before(close) {
		return storage.LiveDecision{}, ErrMarketClosed
	}
	if err := ctx.Err(); err != nil {
		return storage.LiveDecision{}, err
	}
	var streamBuf strings.Builder
	res, err := e.aiClient.Decide(ctx, systemPrompt, userPrompt, func(delta string) {
		streamBuf.WriteString(delta)
		e.mu.Lock()
		e.streamingText = streamBuf.String()
		e.mu.Unlock()
		e.notify()
	})
	if !e.now().Before(close) {
		return storage.LiveDecision{}, ErrMarketClosed
	}
	if err != nil {
		decRow := storage.LiveDecision{
			AccountID:     snap.Account.ID,
			BarTime:       now.Format("2006-01-02 15:04"),
			Model:         cfg.FastModel,
			Action:        "HOLD",
			Status:        "error",
			RejectReason:  err.Error(),
			SnapshotJSON:  snapJSON,
			RawOutputJSON: res.RawJSON,
			CreatedAt:     now,
		}
		decRow.ID, _ = e.db.InsertLiveDecision(decRow)
		e.mu.Lock()
		e.lastError = err.Error()
		e.mu.Unlock()
		e.notify()
		return decRow, err
	}

	action := strings.ToUpper(strings.TrimSpace(res.Decision.Action))
	if action != "BUY" && action != "SELL" {
		action = "HOLD"
	}
	canonSym := ""
	if res.Decision.Symbol != "" {
		canonSym, _ = market.NormalizeSymbol(res.Decision.Symbol)
	}
	notional := decimal.NewFromFloat(res.Decision.NotionalUSD).Round(6)
	status := "hold"
	if action == "BUY" || action == "SELL" {
		status = "pending"
	}

	decRow := storage.LiveDecision{
		AccountID:     snap.Account.ID,
		BarTime:       now.Format("2006-01-02 15:04"),
		Model:         res.Model,
		Action:        action,
		Symbol:        canonSym,
		NotionalUSD:   notional.StringFixed(6),
		Confidence:    res.Decision.Confidence,
		Reason:        res.Decision.Reason,
		Monologue:     res.Decision.Monologue,
		Status:        status,
		SnapshotJSON:  snapJSON,
		RawOutputJSON: res.RawJSON,
		InputTokens:   res.InputTokens,
		OutputTokens:  res.OutputTokens,
		CreatedAt:     now,
	}
	decID, err := e.db.InsertLiveDecision(decRow)
	if err != nil {
		return decRow, err
	}
	decRow.ID = decID

	if action == "BUY" || action == "SELL" {
		activeWatch := cfg.WatchlistFor(mkt)
		allowed := make(map[string]bool, len(activeWatch))
		for _, s := range activeWatch {
			c, _ := market.NormalizeSymbol(s)
			allowed[c] = true
		}
		// Always fill against the freshest quote at execution time, guarding against
		// price drift & staleness that occurred while the LLM was generating.
		fillNow := e.now()
		sigQuote := snap.Quotes[canonSym]
		fillQuote := sigQuote
		if e.feed != nil {
			if fresh, ok := e.feed.Snapshot(canonSym); ok {
				fillQuote = fresh
			}
		}
		mcfg := MatchConfig{
			MaxStaleAge:         time.Duration(cfg.LiveStaleSeconds) * time.Second,
			SlippageBps:         decimal.NewFromFloat(cfg.LiveSlippageBps),
			FeeRate:             decimal.NewFromFloat(cfg.LiveFeeRate),
			MinNotionalUSD:      MinOrderNotional(mkt, cfg.IsLongbridgeExecution()),
			MaxPositionPct:      decimal.NewFromFloat(EffectiveMaxPositionPct(cfg, mkt)),
			MaxSpreadPct:        decimal.NewFromFloat(defaultMaxSpreadPct),
			MaxPriceDriftPct:    decimal.NewFromFloat(defaultMaxPriceDriftPct),
			MaxDailyDrawdownPct: decimal.NewFromFloat(defaultMaxDailyDrawdownPct),
		}
		var fillErr error
		if guardErr := e.checkAntiOvertradingWithPayload(fillNow, mkt, action, canonSym, snap, payload); guardErr != nil {
			fillErr = guardErr
		} else if action == "BUY" {
			// Code-level anti-chase / exhaustion / deep-downtrend entry filter
			disp := market.DisplayCode(canonSym)
			for _, tp := range payload.Watchlist {
				if strings.EqualFold(tp.Symbol, disp) {
					if qErr := CheckEntryQuality(canonSym, tp); qErr != nil {
						fillErr = qErr
					}
					break
				}
			}
		}
		if fillErr == nil {
			_, fillErr = e.executeOrder(ctx, FillRequest{
				AccountID:        snap.Account.ID,
				DecisionID:       decID,
				Side:             action,
				Symbol:           canonSym,
				NotionalUSD:      notional,
				Quote:            fillQuote,
				SignalPrice:      sigQuote.Last,
				TotalEquity:      snap.TotalEquity,
				DailyDrawdownPct: snap.DailyDrawdownPct,
				AllowedPool:      allowed,
				Now:              fillNow,
			}, mcfg)
		}
		if fillErr != nil {
			decRow.Status = "rejected"
			decRow.RejectReason = fillErr.Error()
			_ = e.markDecisionRejected(decID, fillErr.Error())
		} else {
			decRow.Status = "filled"
		}
	}

	// Refresh account from DB and record an equity vs QQQ benchmark point
	refreshed := e.loadActiveAccount()
	e.mu.Lock()
	e.account = refreshed
	e.mu.Unlock()
	e.recordEquityPoint(e.now())
	e.notify()
	return decRow, nil
}

// FlattenPosition allows the trader to manually close an open position during regular market hours
// through the same atomic matcher & SQLite audit trail as AI decisions.
func (e *Engine) FlattenPosition(symbol string) (storage.LiveTrade, error) {
	now := e.now()
	cfg := e.cfgMgr.Get()
	activeMkt := e.activeMarket(now)
	open, _ := sessionAtForMarket(activeMkt, now)
	if now.Before(open) {
		return storage.LiveTrade{}, ErrMarketClosed
	}
	canon, mkt := market.NormalizeSymbol(symbol)
	if config.IsHKMarket(activeMkt) {
		if canon == "" || mkt != market.MarketHK {
			return storage.LiveTrade{}, fmt.Errorf("无效港股代码: %s", symbol)
		}
	} else {
		if canon == "" || mkt != market.MarketUS {
			return storage.LiveTrade{}, fmt.Errorf("无效美股代码: %s", symbol)
		}
	}
	snap := e.SnapshotState()

	var targetPos *LivePositionView
	for i := range snap.Positions {
		if snap.Positions[i].Symbol == canon {
			targetPos = &snap.Positions[i]
			break
		}
	}
	if targetPos == nil || !targetPos.Shares.IsPositive() {
		return storage.LiveTrade{}, fmt.Errorf("当前未持有 %s", market.DisplayCode(canon))
	}

	q := snap.Quotes[canon]
	if e.feed != nil {
		if fresh, ok := e.feed.Snapshot(canon); ok {
			q = fresh
		}
	}
	ref := q.Last
	if q.Bid1.IsPositive() {
		ref = q.Bid1
	}
	notional := targetPos.Shares.Mul(ref).Mul(decimal.NewFromFloat(1.05)).Round(6)
	if !notional.IsPositive() {
		notional = targetPos.MarketValue
	}

	flatSnap, _ := json.Marshal(map[string]any{
		"timestamp":      now.Format(time.RFC3339),
		"source":         "manual_flatten",
		"symbol":         market.DisplayCode(canon),
		"last":           q.Last.StringFixed(4),
		"bid1":           q.Bid1.StringFixed(4),
		"ask1":           q.Ask1.StringFixed(4),
		"shares":         targetPos.Shares.StringFixed(4),
		"avg_cost":       targetPos.AvgCost.StringFixed(2),
		"account_cash":   snap.Cash.StringFixed(2),
		"total_equity":   snap.TotalEquity.StringFixed(2),
		"execution_mode": snap.ExecutionMode,
	})
	decRow := storage.LiveDecision{
		AccountID:    snap.Account.ID,
		BarTime:      now.Format("2006-01-02 15:04"),
		Model:        "manual",
		Action:       "SELL",
		Symbol:       canon,
		NotionalUSD:  notional.StringFixed(6),
		Confidence:   1.0,
		Reason:       "交易员手动一键平仓",
		Monologue:    fmt.Sprintf("手动风控干预：按实时盘口清仓 %s。", market.DisplayCode(canon)),
		SnapshotJSON: string(flatSnap),
		Status:       "pending",
		CreatedAt:    now,
	}
	decID, err := e.db.InsertLiveDecision(decRow)
	if err != nil {
		return storage.LiveTrade{}, err
	}

	mcfg := MatchConfig{
		MaxStaleAge:    time.Duration(cfg.LiveStaleSeconds) * time.Second,
		SlippageBps:    decimal.NewFromFloat(cfg.LiveSlippageBps),
		FeeRate:        decimal.NewFromFloat(cfg.LiveFeeRate),
		MinNotionalUSD: decimal.NewFromInt(1),
		MaxPositionPct: decimal.NewFromFloat(cfg.LiveMaxPositionPct),
		MaxSpreadPct:   decimal.NewFromFloat(defaultMaxSpreadPct),
	}
	tr, fillErr := e.executeOrder(context.Background(), FillRequest{
		AccountID:   snap.Account.ID,
		DecisionID:  decID,
		Side:        "SELL",
		Symbol:      canon,
		NotionalUSD: notional,
		Quote:       q,
		TotalEquity: snap.TotalEquity,
		Now:         now,
	}, mcfg)
	if fillErr != nil {
		_ = e.markDecisionRejected(decID, fillErr.Error())
		e.notify()
		return storage.LiveTrade{}, fillErr
	}
	refreshed := e.loadActiveAccount()
	e.mu.Lock()
	e.account = refreshed
	e.mu.Unlock()
	e.recordEquityPoint(now)
	e.notify()
	return tr, nil
}

func (e *Engine) markDecisionRejected(decisionID int64, reason string) error {
	// Re-use a small helper via DB? We can keep storage clean by inserting or updating;
	// let's check if we should add UpdateLiveDecisionStatus to storage.
	return e.db.UpdateLiveDecisionStatus(decisionID, "rejected", reason)
}

func (e *Engine) recordEquityPoint(now time.Time) {
	snap := e.SnapshotState()
	stratNAV := 1.0
	if snap.InitialCash.IsPositive() {
		stratNAV, _ = snap.TotalEquity.Div(snap.InitialCash).Float64()
	}
	benchPrice := 0.0
	benchNAV := 1.0
	if bq, ok := snap.Quotes[snap.BenchmarkSymbol]; ok && bq.Last.IsPositive() {
		benchPrice, _ = bq.Last.Float64()
		base, _ := decimal.NewFromString(snap.Account.BenchmarkBasePrice)
		if !base.IsPositive() {
			base = bq.Last
			_ = e.db.UpdateLiveBenchmarkBase(snap.Account.ID, base.StringFixed(6))
		}
		if base.IsPositive() {
			benchNAV, _ = bq.Last.Div(base).Float64()
		}
	}
	_ = e.db.AppendLiveEquityPoint(storage.LiveEquityPoint{
		AccountID:      snap.Account.ID,
		Timestamp:      now,
		Label:          now.Format("15:04"),
		EquityUSD:      snap.TotalEquity.StringFixed(6),
		CashUSD:        snap.Cash.StringFixed(6),
		MarketValueUSD: snap.MarketValue.StringFixed(6),
		StrategyNAV:    stratNAV,
		BenchmarkPrice: benchPrice,
		BenchmarkNAV:   benchNAV,
	})
}

func (e *Engine) maybeInitBenchmarkBase(q QuoteSnapshot) {
	e.mu.RLock()
	acc := e.account
	e.mu.RUnlock()

	benchCanon, _ := market.NormalizeSymbol(acc.BenchmarkSymbol)
	if q.Symbol != benchCanon || !q.Last.IsPositive() {
		return
	}
	base, _ := decimal.NewFromString(acc.BenchmarkBasePrice)
	if base.IsPositive() {
		return
	}
	baseStr := q.Last.StringFixed(6)
	if err := e.db.UpdateLiveBenchmarkBase(acc.ID, baseStr); err == nil {
		e.mu.Lock()
		e.account.BenchmarkBasePrice = baseStr
		e.mu.Unlock()
	}
}

// SnapshotState builds a full consistent view of the live trading room from SQLite + in-memory quotes.
func (e *Engine) SnapshotState() EngineSnapshot {
	cfg := e.cfgMgr.Get()
	acc := e.loadActiveAccount()
	e.mu.Lock()
	e.account = acc
	e.mu.Unlock()

	initCash, _ := decimal.NewFromString(acc.InitialCash)
	cash, _ := decimal.NewFromString(acc.Cash)

	var quotes map[string]QuoteSnapshot
	var feedStatus FeedStatus
	if e.feed != nil {
		quotes = e.feed.AllSnapshots()
		feedStatus = e.feed.Status()
	} else {
		quotes = make(map[string]QuoteSnapshot)
	}

	rawPos, _ := e.db.ListLivePositions(acc.ID)
	now := e.now()
	staleAge := time.Duration(cfg.LiveStaleSeconds) * time.Second

	mv := decimal.Zero
	posViews := make([]LivePositionView, 0, len(rawPos))
	for _, p := range rawPos {
		sh, _ := decimal.NewFromString(p.Shares)
		avg, _ := decimal.NewFromString(p.AvgCost)
		last := avg
		stale := true
		if q, ok := quotes[p.Symbol]; ok && q.Last.IsPositive() {
			last = q.Last
			stale = q.IsStale(now, staleAge)
		}
		val := last.Mul(sh).Round(6)
		mv = mv.Add(val)
		pnl := last.Sub(avg).Mul(sh).Round(6)
		pnlPct := 0.0
		if avg.IsPositive() {
			pnlPct, _ = last.Sub(avg).Div(avg).Mul(decimal.NewFromInt(100)).Float64()
		}
		posViews = append(posViews, LivePositionView{
			Symbol:        p.Symbol,
			Shares:        sh,
			AvgCost:       avg,
			LastPrice:     last,
			MarketValue:   val,
			UnrealizedPnL: pnl,
			UnrealizedPct: pnlPct,
			Stale:         stale,
		})
	}

	totalEquity := cash.Add(mv).Round(6)
	for i := range posViews {
		if totalEquity.IsPositive() {
			posViews[i].WeightPct, _ = posViews[i].MarketValue.Div(totalEquity).Mul(decimal.NewFromInt(100)).Float64()
		}
	}

	totalPnL := totalEquity.Sub(initCash).Round(6)
	totalRetPct := 0.0
	if initCash.IsPositive() {
		totalRetPct, _ = totalPnL.Div(initCash).Mul(decimal.NewFromInt(100)).Float64()
	}

	trades, _ := e.db.ListLiveTrades(acc.ID, 200)
	decisions, _ := e.db.ListLiveDecisions(acc.ID, 300)
	eqPts, _ := e.db.ListLiveEquityPoints(acc.ID, 500)

	benchSym, _ := market.NormalizeSymbol(acc.BenchmarkSymbol)
	benchRetPct := 0.0
	if bq, ok := quotes[benchSym]; ok && bq.Last.IsPositive() {
		base, _ := decimal.NewFromString(acc.BenchmarkBasePrice)
		if base.IsPositive() {
			benchRetPct, _ = bq.Last.Sub(base).Div(base).Mul(decimal.NewFromInt(100)).Float64()
		}
	} else if len(eqPts) > 0 && eqPts[len(eqPts)-1].BenchmarkNAV > 0 {
		benchRetPct = (eqPts[len(eqPts)-1].BenchmarkNAV - 1.0) * 100
	}

	posWeightPct := 0.0
	if totalEquity.IsPositive() {
		posWeightPct, _ = mv.Div(totalEquity).Mul(decimal.NewFromInt(100)).Float64()
	}

	// Compute realized win rate, realized PnL, and cumulative fees from trades
	totalFees := decimal.Zero
	realizedPnLTotal := decimal.Zero
	winCount, closedCount := 0, 0
	for _, tr := range trades {
		if fee, err := decimal.NewFromString(tr.FeeUSD); err == nil {
			totalFees = totalFees.Add(fee)
		}
		if tr.Side == "SELL" {
			closedCount++
			if rpnl, err := decimal.NewFromString(tr.RealizedPnL); err == nil {
				realizedPnLTotal = realizedPnLTotal.Add(rpnl)
				if rpnl.IsPositive() {
					winCount++
				}
			}
		}
	}
	winRatePct := 0.0
	if closedCount > 0 {
		winRatePct = float64(winCount) / float64(closedCount) * 100
	}

	// Compute max drawdown and today's market-session intraday drawdown (for circuit breaker)
	mkt := e.activeMarket(now)
	loc := marketLocation(mkt)
	maxDD := 0.0
	peakNAV := 1.0
	todayKey := now.In(loc).Format("2006-01-02")
	todayPeakEq := 0.0
	prevDayLastEq := 0.0
	for _, ep := range eqPts {
		if ep.StrategyNAV > peakNAV {
			peakNAV = ep.StrategyNAV
		}
		if peakNAV > 0 {
			dd := (peakNAV - ep.StrategyNAV) / peakNAV * 100
			if dd > maxDD {
				maxDD = dd
			}
		}
		epEq, err := decimal.NewFromString(ep.EquityUSD)
		if err != nil || !epEq.IsPositive() {
			continue
		}
		epEqF, _ := epEq.Float64()
		if ep.Timestamp.In(loc).Format("2006-01-02") == todayKey {
			if epEqF > todayPeakEq {
				todayPeakEq = epEqF
			}
		} else {
			prevDayLastEq = epEqF
		}
	}
	curEqF, _ := totalEquity.Float64()
	initEqF, _ := initCash.Float64()
	if prevDayLastEq > todayPeakEq {
		todayPeakEq = prevDayLastEq
	}
	if todayPeakEq <= 0 {
		todayPeakEq = initEqF
	}
	if curEqF > todayPeakEq {
		todayPeakEq = curEqF
	}
	dailyDD := 0.0
	if todayPeakEq > 0 && curEqF < todayPeakEq {
		dailyDD = (todayPeakEq - curEqF) / todayPeakEq * 100
	}
	circuitBreakerActive := dailyDD >= defaultMaxDailyDrawdownPct

	// Aggregate token telemetry & extract latest radar scores / stance / plan
	inTok, outTok := 0, 0
	for _, d := range decisions {
		inTok += d.InputTokens
		outTok += d.OutputTokens
	}
	open, close := sessionAtForMarket(mkt, now)
	marketClosed := now.Before(open)
	phase, _, _, _ := sessionPhaseForMarket(mkt, now)

	radar := [6]float64{62, 58, 60, 65, 78, 55}
	latestConf := 0.60
	latestSym := ""
	mktTitle := "美股"
	if config.IsHKMarket(mkt) {
		mktTitle = "港股"
	}
	latestStance := fmt.Sprintf("休市防守观察中 · 等待%s开盘后恢复实时行情", mktTitle)
	if phase == "lunch_break" {
		latestStance = "港股午间休市 (12:00-13:00 HKT) · 13:00 自动恢复实时行情与决策"
	}
	latestPlan := "开盘量价共振突破 5m VWAP/均线再择机建仓，缩量不追高，单票上限 35%"
	if !marketClosed {
		if feedStatus.Connected {
			latestStance = "盘中实时监控中 · 等待下一根 5m K 线收盘或点击「立即决策」"
		} else {
			latestStance = fmt.Sprintf("%s交易时段中 · 点击右上角「连接长桥」订阅实时盘口与 5m K 线", mktTitle)
		}
	}
	if len(decisions) > 0 {
		latest := decisions[0]
		latestSym = latest.Symbol
		if latest.Confidence > 0 {
			latestConf = latest.Confidence
		}
		if latest.Monologue != "" {
			latestStance = latest.Monologue
		} else if latest.Reason != "" {
			latestStance = latest.Reason
		}
		var parsed AIDecision
		if err := json.Unmarshal([]byte(latest.RawOutputJSON), &parsed); err == nil {
			if parsed.Stance != "" {
				latestStance = parsed.Stance
			}
			if parsed.PlanNote != "" {
				latestPlan = parsed.PlanNote
			}
			if parsed.TrendScore > 0 || parsed.MomentumScore > 0 {
				radar = [6]float64{
					clampScore(parsed.TrendScore),
					clampScore(parsed.MomentumScore),
					clampScore(parsed.CatalystScore),
					clampScore(parsed.RRScore),
					clampScore(parsed.RiskScore),
					clampScore(parsed.TimingScore),
				}
			}
		}
	}

	activeWatch := cfg.WatchlistFor(mkt)
	heldSet := make(map[string]bool, len(posViews))
	for _, pv := range posViews {
		heldSet[pv.Symbol] = true
	}
	ranks := make([]HunterRank, 0, len(activeWatch))
	for i, sym := range activeWatch {
		canon, _ := market.NormalizeSymbol(sym)
		score := 64 - i*3
		if q, ok := quotes[canon]; ok && q.Last.IsPositive() {
			score = int(math.Round(65 + q.ChangePct()*4))
		}
		if heldSet[canon] {
			score += 8
		}
		if score < 35 {
			score = 35
		}
		if score > 96 {
			score = 96
		}
		ranks = append(ranks, HunterRank{Symbol: canon, Score: score, Held: heldSet[canon]})
	}
	sort.SliceStable(ranks, func(i, j int) bool {
		return ranks[i].Score > ranks[j].Score
	})

	e.mu.RLock()
	autoRunning := e.autoRunning
	deciding := e.deciding
	streamTxt := e.streamingText
	lastErr := e.lastError
	nextRun := e.nextRunAt
	brokerInfo := e.brokerInfoByMkt[mkt]
	discoveries := append([]DiscoveredStock{}, e.discoveriesByMkt[mkt]...)
	sentReport := e.sentimentByMkt[mkt]
	sentReport.Picks = append([]SentimentPick{}, sentReport.Picks...)
	sentReport.PromotedSymbols = append([]string{}, sentReport.PromotedSymbols...)
	e.mu.RUnlock()

	budgetCap := decimal.NewFromFloat(cfg.BudgetFor(mkt)).Round(6)
	deployedCost := decimal.Zero
	for _, pv := range posViews {
		deployedCost = deployedCost.Add(pv.Shares.Mul(pv.AvgCost))
	}
	budgetRem := budgetCap.Sub(deployedCost)
	if budgetRem.IsNegative() {
		budgetRem = decimal.Zero
	}
	if cash.LessThan(budgetRem) {
		budgetRem = cash
	}
	if cfg.IsLongbridgeExecution() && brokerInfo.Connected && brokerInfo.AvailableCash.LessThan(budgetRem) {
		budgetRem = brokerInfo.AvailableCash
		if budgetRem.IsNegative() {
			budgetRem = decimal.Zero
		}
	}
	execMode := config.LiveModeLocal
	if cfg.IsLongbridgeExecution() {
		execMode = config.LiveModeLongbridge
	}

	watchMap := make(map[string]bool, len(activeWatch))
	for _, s := range activeWatch {
		c, _ := market.NormalizeSymbol(s)
		watchMap[c] = true
	}
	for i := range discoveries {
		discoveries[i].InWatchlist = watchMap[discoveries[i].Symbol]
		if discoveries[i].Name == "" {
			discoveries[i].Name = LookupSymbolName(discoveries[i].Symbol)
		}
	}

	symNames := make(map[string]string, len(activeWatch)+len(posViews)+len(discoveries)+4)
	addName := func(sym string) {
		if sym == "" {
			return
		}
		if _, ok := symNames[sym]; ok {
			return
		}
		if name := LookupSymbolName(sym); name != "" {
			symNames[sym] = name
		}
	}
	addName(benchSym)
	for _, s := range activeWatch {
		c, _ := market.NormalizeSymbol(s)
		addName(c)
	}
	for _, pv := range posViews {
		addName(pv.Symbol)
	}
	for _, d := range discoveries {
		addName(d.Symbol)
	}
	for _, tr := range trades {
		addName(tr.Symbol)
	}
	for _, dec := range decisions {
		addName(dec.Symbol)
	}

	return EngineSnapshot{
		MarketPref:           cfg.LiveMarketPref(),
		Market:               mkt,
		Currency:             cfg.CurrencyFor(mkt),
		CurrencySymbol:       cfg.CurrencySymbolFor(mkt),
		SessionPhase:         phase,
		MarketClosed:         marketClosed,
		SessionOpen:          open,
		SessionClose:         close,
		ExecutionMode:        execMode,
		BudgetCapUSD:         budgetCap,
		BudgetRemainingUSD:   budgetRem.Round(6),
		BrokerInfo:           brokerInfo,
		AutoRunning:          autoRunning,
		Deciding:             deciding,
		StreamingText:        streamTxt,
		LastError:            lastErr,
		NextRunAt:            nextRun,
		FeedStatus:           feedStatus,
		Watchlist:            append([]string{}, activeWatch...),
		BenchmarkSymbol:      benchSym,
		Account:              acc,
		InitialCash:          initCash,
		Cash:                 cash,
		MarketValue:          mv,
		TotalEquity:          totalEquity,
		TotalPnL:             totalPnL,
		TotalReturnPct:       totalRetPct,
		RealizedPnLUSD:       realizedPnLTotal.Round(6),
		PositionWeightPct:    posWeightPct,
		BenchmarkRetPct:      benchRetPct,
		AlphaPct:             totalRetPct - benchRetPct,
		WinRatePct:           winRatePct,
		WinCount:             winCount,
		ClosedSellCount:      closedCount,
		MaxDrawdownPct:       maxDD,
		DailyDrawdownPct:     dailyDD,
		CircuitBreakerActive: circuitBreakerActive,
		TotalFeesUSD:         totalFees,
		TotalInputTokens:     inTok,
		TotalOutputTokens:    outTok,
		DecisionCount:        len(decisions),
		RadarScores:          radar,
		LatestDecisionSymbol: latestSym,
		LatestConfidence:     latestConf,
		LatestStance:         latestStance,
		LatestPlanNote:       latestPlan,
		HunterRanks:          ranks,
		Discoveries:          discoveries,
		Sentiment:            sentReport,
		SymbolNames:          symNames,
		Quotes:               quotes,
		Positions:            posViews,
		Trades:               trades,
		Decisions:            decisions,
		EquityPoints:         eqPts,
	}
}

func clampScore(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

func (e *Engine) allSubscribedSymbols() []string {
	cfg := e.cfgMgr.Get()
	mkt := e.activeMarket(e.now())
	watch := cfg.WatchlistFor(mkt)
	bench := cfg.BenchmarkFor(mkt)
	out := make([]string, 0, len(watch)+4)
	out = append(out, watch...)
	if bench != "" {
		out = append(out, bench)
	}
	e.mu.RLock()
	accID := e.account.ID
	e.mu.RUnlock()
	if accID > 0 {
		if positions, err := e.db.ListLivePositions(accID); err == nil {
			for _, p := range positions {
				if p.Symbol != "" {
					out = append(out, p.Symbol)
				}
			}
		}
	}
	return dedupeCanonical(out)
}

type snapshotSessionPayload struct {
	NYTime           string `json:"ny_time"`
	Phase            string `json:"phase"`
	MinutesSinceOpen int    `json:"minutes_since_open"`
	MinutesToClose   int    `json:"minutes_to_close"`
	IsHalfDay        bool   `json:"is_half_day"`
}

type snapshotRiskPayload struct {
	ExecutionMode        string  `json:"execution_mode"` // "local_fractional" | "longbridge_whole_share"
	BudgetCapUSD         string  `json:"budget_cap_usd"`
	BudgetRemainingUSD   string  `json:"budget_remaining_usd"`
	DailyDrawdownPct     float64 `json:"daily_drawdown_pct"`
	MaxDailyDrawdownPct  float64 `json:"max_daily_drawdown_pct"`
	CircuitBreakerActive bool    `json:"circuit_breaker_active"`
	MaxPositionPct       float64 `json:"max_position_pct"`
	SlippageBps          float64 `json:"slippage_bps"`
	FeeRate              float64 `json:"fee_rate"`
	EstPlatformFee       string  `json:"est_platform_fee,omitempty"`
	MinOrderNotional     string  `json:"min_order_notional,omitempty"`
	TodayBuyCount        int     `json:"today_buy_count"`
	MaxDailyBuys         int     `json:"max_daily_buys"`
	SymbolCooldownMin    int     `json:"symbol_cooldown_min"`
	RealizedPnLUSD       string  `json:"realized_pnl_usd"`
}

type snapshotTickerPayload struct {
	Symbol                string  `json:"symbol"`
	LotSize               int64   `json:"lot_size,omitempty"`
	OneLotCost            float64 `json:"one_lot_cost,omitempty"`
	EstRoundTripCostPct   float64 `json:"est_round_trip_cost_pct,omitempty"`
	CooldownRemainMin     int     `json:"cooldown_remain_min,omitempty"`
	StoppedOutToday       bool    `json:"stopped_out_today,omitempty"`
	DailyTrend            string  `json:"daily_trend,omitempty"`
	DistFromMA20DayPct    float64 `json:"dist_from_ma20_day_pct,omitempty"`
	SuggestedStopPct      float64 `json:"suggested_stop_pct,omitempty"`
	ChaseBlocked          bool    `json:"chase_blocked,omitempty"`
	Last                  float64 `json:"last"`
	Bid1                  float64 `json:"bid1"`
	Ask1                  float64 `json:"ask1"`
	SpreadBps             float64 `json:"spread_bps,omitempty"`
	ChangePct             float64 `json:"change_pct"`
	DayHigh               float64 `json:"day_high,omitempty"`
	DayLow                float64 `json:"day_low,omitempty"`
	DayRangePct           float64 `json:"day_range_pct,omitempty"`
	RangePosPct           float64 `json:"range_pos_pct,omitempty"`
	Volume                int64   `json:"volume"`
	Stale                 bool    `json:"stale"`
	VWAP                  float64 `json:"vwap,omitempty"`
	PriceVsVWAPPct        float64 `json:"price_vs_vwap_pct,omitempty"`
	MA5                   float64 `json:"ma5,omitempty"`
	MA20                  float64 `json:"ma20,omitempty"`
	ATR14                 float64 `json:"atr14,omitempty"`
	ATRPct                float64 `json:"atr_5m_pct,omitempty"`
	ExpectedHourlyMovePct float64 `json:"expected_hourly_move_pct,omitempty"`
	VolRatio              float64 `json:"vol_ratio,omitempty"`
	RSI6                  float64 `json:"rsi6,omitempty"`
	MACDDIF               float64 `json:"macd_dif,omitempty"`
	MACDDEA               float64 `json:"macd_dea,omitempty"`
	MACDHist              float64 `json:"macd_hist,omitempty"`
	LastBar               string  `json:"last_bar,omitempty"`
}

type snapshotPositionPayload struct {
	Symbol            string  `json:"symbol"`
	Shares            string  `json:"shares"`
	AvgCost           string  `json:"avg_cost"`
	LastPrice         string  `json:"last_price"`
	MarketValue       string  `json:"market_value"`
	UnrealizedPnLUSD  string  `json:"unrealized_pnl_usd"`
	UnrealizedPct     float64 `json:"unrealized_pct"`
	WeightPct         float64 `json:"weight_pct"`
	HoldMinutes       int     `json:"hold_minutes,omitempty"`
	PricePnLPct       float64 `json:"price_pnl_pct,omitempty"`
	PeakUnrealizedPct float64 `json:"peak_unrealized_pct,omitempty"`
	DynamicStopPct    float64 `json:"dynamic_stop_pct,omitempty"`
	TrailingActive    bool    `json:"trailing_active,omitempty"`
	TrailingFloorPct  float64 `json:"trailing_floor_pct,omitempty"`
	BreachedHardStop  bool    `json:"breached_hard_stop,omitempty"`
	BreachedTrailing  bool    `json:"breached_trailing,omitempty"`
	TwoBarBelowVWAP   bool    `json:"two_bar_below_vwap,omitempty"`
}

type snapshotRecentTrade struct {
	Time        string `json:"time"`
	Side        string `json:"side"`
	Symbol      string `json:"symbol"`
	FillPrice   string `json:"fill_price"`
	NotionalUSD string `json:"notional_usd"`
	RealizedPnL string `json:"realized_pnl,omitempty"`
}

type snapshotRecentDecision struct {
	BarTime      string `json:"bar_time"`
	Action       string `json:"action"`
	Symbol       string `json:"symbol,omitempty"`
	Status       string `json:"status"`
	Reason       string `json:"reason,omitempty"`
	RejectReason string `json:"reject_reason,omitempty"`
}

type snapshotSentimentCatalyst struct {
	Symbol         string  `json:"symbol"`
	Direction      string  `json:"direction"`
	Tag            string  `json:"tag"`
	SentimentScore float64 `json:"sentiment_score"`
	Catalyst       string  `json:"catalyst"`
}

type snapshotSentimentPayload struct {
	MarketRegime string                        `json:"market_regime"`
	Summary      string                        `json:"summary"`
	UpdatedAt    string                        `json:"updated_at"`
	Catalysts    []snapshotSentimentCatalyst   `json:"catalysts,omitempty"`
}

type marketSnapshotPayload struct {
	Market          string                    `json:"market"`
	Currency        string                    `json:"currency"`
	Timestamp       string                    `json:"timestamp"`
	Session         snapshotSessionPayload    `json:"session"`
	Risk            snapshotRiskPayload       `json:"risk"`
	Sentiment       *snapshotSentimentPayload `json:"sentiment,omitempty"`
	AccountCashUSD  string                    `json:"account_cash_usd"`
	TotalEquityUSD  string                    `json:"total_equity_usd"`
	TotalReturnPct  float64                   `json:"total_return_pct"`
	BenchmarkSymbol string                    `json:"benchmark_symbol"`
	BenchmarkRetPct float64                   `json:"benchmark_return_pct"`
	AlphaPct        float64                   `json:"alpha_pct"`
	Benchmark       *snapshotTickerPayload    `json:"benchmark,omitempty"`
	Positions       []snapshotPositionPayload `json:"positions"`
	RecentTrades    []snapshotRecentTrade     `json:"recent_trades,omitempty"`
	RecentDecisions []snapshotRecentDecision  `json:"recent_decisions,omitempty"`
	Watchlist       []snapshotTickerPayload   `json:"watchlist"`
}

func (e *Engine) buildTickerPayload(ctx context.Context, now time.Time, staleAge time.Duration, canon string, q QuoteSnapshot) snapshotTickerPayload {
	lastF, _ := q.Last.Float64()
	bidF, _ := q.Bid1.Float64()
	askF, _ := q.Ask1.Float64()
	highF, _ := q.High.Float64()
	lowF, _ := q.Low.Float64()

	spreadBps := 0.0
	if bidF > 0 && askF > 0 && askF >= bidF {
		mid := (bidF + askF) / 2
		if mid > 0 {
			spreadBps = finiteOrZero((askF - bidF) / mid * 10000)
		}
	}
	rangePos := 0.0
	dayRangePct := 0.0
	if highF > lowF && lastF > 0 {
		rangePos = finiteOrZero(clampScore((lastF - lowF) / (highF - lowF) * 100))
		dayRangePct = finiteOrZero((highF - lowF) / lastF * 100)
	}

	tp := snapshotTickerPayload{
		Symbol:      market.DisplayCode(canon),
		Last:        lastF,
		Bid1:        bidF,
		Ask1:        askF,
		SpreadBps:   spreadBps,
		ChangePct:   finiteOrZero(q.ChangePct()),
		DayHigh:     highF,
		DayLow:      lowF,
		DayRangePct: dayRangePct,
		RangePosPct: rangePos,
		Volume:      q.Volume,
		Stale:       q.IsStale(now, staleAge),
	}
	cfg := e.cfgMgr.Get()
	_, symMkt := market.NormalizeSymbol(canon)
	mktCode := config.LiveMarketUS
	if symMkt == market.MarketHK {
		mktCode = config.LiveMarketHK
		lot := e.lotSizeFor(ctx, canon)
		tp.LotSize = lot
		if lastF > 0 && lot > 0 {
			tp.OneLotCost = finiteOrZero(lastF * float64(lot))
		}
	}
	// Estimate realistic all-in round-trip friction % on a typical position size for this ticker
	typicalNotional := MinOrderNotional(mktCode, cfg.IsLongbridgeExecution())
	if symMkt == market.MarketHK {
		if tp.OneLotCost > 0 && decimal.NewFromFloat(tp.OneLotCost).GreaterThan(typicalNotional) {
			typicalNotional = decimal.NewFromFloat(tp.OneLotCost)
		}
		if typicalNotional.LessThan(decimal.NewFromInt(10000)) {
			typicalNotional = decimal.NewFromInt(10000)
		}
	} else {
		effMaxPct := EffectiveMaxPositionPct(cfg, mktCode)
		typicalNotional = decimal.NewFromFloat(cfg.BudgetFor(mktCode) * effMaxPct * 0.85 / 100.0)
		if lastF > 0 && decimal.NewFromFloat(lastF).GreaterThan(typicalNotional) {
			typicalNotional = decimal.NewFromFloat(lastF)
		}
	}
	tp.EstRoundTripCostPct = EstimateRoundTripCostPct(
		canon,
		typicalNotional,
		cfg.IsLongbridgeExecution(),
		decimal.NewFromFloat(cfg.LiveSlippageBps),
		decimal.NewFromFloat(cfg.LiveFeeRate),
	)
	barCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	bars, err := e.Candlesticks(barCtx, canon, market.Period5m, 40)
	cancel()
	if err == nil && len(bars) > 0 {
		tp.LastBar = bars[len(bars)-1].Time
		series := indicator.Compute(bars)
		idx := len(bars) - 1
		if idx < len(series.MA5) {
			tp.MA5 = finiteOrZero(series.MA5[idx])
		}
		if idx < len(series.MA20) {
			tp.MA20 = finiteOrZero(series.MA20[idx])
		}
		if idx < len(series.RSI6) {
			tp.RSI6 = finiteOrZero(series.RSI6[idx])
		}
		if idx < len(series.DIF) {
			tp.MACDDIF = finiteOrZero(series.DIF[idx])
		}
		if idx < len(series.DEA) {
			tp.MACDDEA = finiteOrZero(series.DEA[idx])
		}
		if idx < len(series.MACDHist) {
			tp.MACDHist = finiteOrZero(series.MACDHist[idx])
		}
		if idx < len(series.VolMA5) && series.VolMA5[idx] > 0 {
			tp.VolRatio = finiteOrZero(bars[idx].Volume / series.VolMA5[idx])
		}
		vwap := computeIntradayVWAP(bars, now, mktCode)
		if vwap > 0 {
			tp.VWAP = finiteOrZero(vwap)
			refP := lastF
			if refP <= 0 {
				refP = bars[idx].Close
			}
			if refP > 0 {
				tp.PriceVsVWAPPct = finiteOrZero((refP - vwap) / vwap * 100)
			}
		}
		atr := computeATR(bars, 14)
		if atr > 0 {
			tp.ATR14 = finiteOrZero(atr)
			refP := lastF
			if refP <= 0 {
				refP = bars[idx].Close
			}
			if refP > 0 {
				atrPct := atr / refP * 100
				tp.ATRPct = finiteOrZero(atrPct)
				// Expected 1-hour (12x 5m bars) swing magnitude ~= sqrt(12) * 5m ATR
				tp.ExpectedHourlyMovePct = finiteOrZero(atrPct * math.Sqrt(12))
			}
		}
	}
	tp.SuggestedStopPct = ComputeDynamicStopPct(tp.ExpectedHourlyMovePct)
	trend, dist20 := e.dailyTrendFor(ctx, now, canon)
	tp.DailyTrend = trend
	tp.DistFromMA20DayPct = dist20
	tp.ChaseBlocked = CheckEntryQuality(canon, tp) != nil
	return tp
}

func (e *Engine) dailyTrendFor(ctx context.Context, now time.Time, canon string) (string, float64) {
	e.mu.RLock()
	cached, ok := e.dailyTrendCache[canon]
	e.mu.RUnlock()
	if ok && now.Sub(cached.fetchedAt) < 30*time.Minute {
		return cached.trend, cached.distMA20
	}
	dCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	bars, err := e.Candlesticks(dCtx, canon, market.PeriodDay, 25)
	if err != nil || len(bars) < 20 {
		return "range", 0
	}
	trend, dist := ComputeDailyTrend(bars)
	e.mu.Lock()
	if e.dailyTrendCache == nil {
		e.dailyTrendCache = make(map[string]dailyTrendCacheEntry)
	}
	e.dailyTrendCache[canon] = dailyTrendCacheEntry{trend: trend, distMA20: dist, fetchedAt: now}
	e.mu.Unlock()
	return trend, dist
}

func (e *Engine) twoBarsBelowVWAP(ctx context.Context, now time.Time, mkt, canon string) bool {
	bCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	bars, err := e.Candlesticks(bCtx, canon, market.Period5m, 24)
	if err != nil || len(bars) < 2 {
		return false
	}
	vwap := computeIntradayVWAP(bars, now, mkt)
	if vwap <= 0 {
		return false
	}
	n := len(bars)
	return bars[n-1].Close < vwap && bars[n-2].Close < vwap
}

func (e *Engine) updatePositionPeak(accountID int64, symbol string, currentPct float64) float64 {
	key := fmt.Sprintf("%d:%s", accountID, symbol)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.posPeakPct == nil {
		e.posPeakPct = make(map[string]float64)
	}
	prev := e.posPeakPct[key]
	if currentPct > prev {
		e.posPeakPct[key] = currentPct
		return currentPct
	}
	return prev
}

func latestBuyEntryInfo(canon string, trades []storage.LiveTrade) (fillPrice decimal.Decimal, executedAt time.Time) {
	for _, tr := range trades {
		if tr.Symbol == canon && tr.Side == "BUY" {
			fp, _ := decimal.NewFromString(strings.TrimSpace(tr.FillPrice))
			return fp, tr.ExecutedAt
		}
	}
	return decimal.Zero, time.Time{}
}

func (e *Engine) buildSnapshotPayload(ctx context.Context, now time.Time, cfg config.Config, snap EngineSnapshot) marketSnapshotPayload {
	staleAge := time.Duration(cfg.LiveStaleSeconds) * time.Second
	mkt := snap.Market
	if mkt == "" {
		mkt = e.activeMarket(now)
	}
	loc := marketLocation(mkt)
	phase, sinceOpen, toClose, halfDay := sessionPhaseForMarket(mkt, now)

	// Build symbol list: watchlist + any held positions not in watchlist
	symList := append([]string{}, snap.Watchlist...)
	for _, p := range snap.Positions {
		symList = append(symList, p.Symbol)
	}
	symList = dedupeCanonical(symList)

	tickers := make([]snapshotTickerPayload, 0, len(symList))
	tickerByCanon := make(map[string]snapshotTickerPayload, len(symList))
	for _, canon := range symList {
		if ctx.Err() != nil {
			break
		}
		q := snap.Quotes[canon]
		tp := e.buildTickerPayload(ctx, now, staleAge, canon, q)
		tp.CooldownRemainMin = symbolCooldownRemainMin(now, canon, snap.Trades)
		tp.StoppedOutToday = wasStoppedOutToday(now, marketLocation(mkt), canon, snap.Trades)
		tickers = append(tickers, tp)
		tickerByCanon[canon] = tp
	}

	posList := make([]snapshotPositionPayload, 0, len(snap.Positions))
	for _, p := range snap.Positions {
		tp := tickerByCanon[p.Symbol]
		entryFill, entryAt := latestBuyEntryInfo(p.Symbol, snap.Trades)
		peak := e.updatePositionPeak(snap.Account.ID, p.Symbol, p.UnrealizedPct)
		twoBelow := e.twoBarsBelowVWAP(ctx, now, mkt, p.Symbol)
		rm := computePositionRisk(now, p, entryFill, entryAt, peak, tp.ExpectedHourlyMovePct, twoBelow)
		posList = append(posList, snapshotPositionPayload{
			Symbol:            market.DisplayCode(p.Symbol),
			Shares:            p.Shares.StringFixed(4),
			AvgCost:           p.AvgCost.StringFixed(2),
			LastPrice:         p.LastPrice.StringFixed(2),
			MarketValue:       p.MarketValue.StringFixed(2),
			UnrealizedPnLUSD:  p.UnrealizedPnL.StringFixed(2),
			UnrealizedPct:     finiteOrZero(p.UnrealizedPct),
			WeightPct:         finiteOrZero(p.WeightPct),
			HoldMinutes:       rm.HoldMinutes,
			PricePnLPct:       rm.PricePnLPct,
			PeakUnrealizedPct: rm.PeakUnrealizedPct,
			DynamicStopPct:    rm.DynamicStopPct,
			TrailingActive:    rm.TrailingActive,
			TrailingFloorPct:  rm.TrailingFloorPct,
			BreachedHardStop:  rm.BreachedHardStop,
			BreachedTrailing:  rm.BreachedTrailing,
			TwoBarBelowVWAP:   rm.TwoBarBelowVWAP,
		})
	}

	var benchPayload *snapshotTickerPayload
	if snap.BenchmarkSymbol != "" && ctx.Err() == nil {
		bq := snap.Quotes[snap.BenchmarkSymbol]
		bp := e.buildTickerPayload(ctx, now, staleAge, snap.BenchmarkSymbol, bq)
		benchPayload = &bp
	}

	recentTrades := make([]snapshotRecentTrade, 0, min(len(snap.Trades), 5))
	for i := 0; i < len(snap.Trades) && i < 5; i++ {
		tr := snap.Trades[i]
		rt := snapshotRecentTrade{
			Time:        tr.ExecutedAt.In(loc).Format("01-02 15:04"),
			Side:        tr.Side,
			Symbol:      market.DisplayCode(tr.Symbol),
			FillPrice:   formatDecFixed(tr.FillPrice, 2),
			NotionalUSD: formatDecFixed(tr.NotionalUSD, 2),
		}
		if tr.Side == "SELL" {
			rt.RealizedPnL = formatDecFixed(tr.RealizedPnL, 2)
		}
		recentTrades = append(recentTrades, rt)
	}

	recentDecs := make([]snapshotRecentDecision, 0, min(len(snap.Decisions), 3))
	for i := 0; i < len(snap.Decisions) && i < 3; i++ {
		d := snap.Decisions[i]
		recentDecs = append(recentDecs, snapshotRecentDecision{
			BarTime:      d.BarTime,
			Action:       d.Action,
			Symbol:       market.DisplayCode(d.Symbol),
			Status:       d.Status,
			Reason:       d.Reason,
			RejectReason: d.RejectReason,
		})
	}

	var sentPayload *snapshotSentimentPayload
	if !snap.Sentiment.UpdatedAt.IsZero() && (snap.Sentiment.Summary != "" || len(snap.Sentiment.Picks) > 0) {
		cats := make([]snapshotSentimentCatalyst, 0, min(len(snap.Sentiment.Picks), 6))
		for i := 0; i < len(snap.Sentiment.Picks) && i < 6; i++ {
			pk := snap.Sentiment.Picks[i]
			cats = append(cats, snapshotSentimentCatalyst{
				Symbol:         market.DisplayCode(pk.Symbol),
				Direction:      pk.Direction,
				Tag:            pk.Tag,
				SentimentScore: pk.SentimentScore,
				Catalyst:       pk.Catalyst,
			})
		}
		sentPayload = &snapshotSentimentPayload{
			MarketRegime: snap.Sentiment.MarketRegime,
			Summary:      snap.Sentiment.Summary,
			UpdatedAt:    snap.Sentiment.UpdatedAt.In(loc).Format("15:04 MST"),
			Catalysts:    cats,
		}
	}

	todayBuys := countTodayBuys(now, loc, snap.Trades)
	minOrdNotional := MinOrderNotional(mkt, cfg.IsLongbridgeExecution())
	estPlatFee := "0"
	if cfg.IsLongbridgeExecution() {
		if config.IsHKMarket(mkt) {
			estPlatFee = "HK$15/笔 + 正股0.10%双边印花税 + 规费(ETF免印花税)"
		} else {
			estPlatFee = "$0.99/笔 + 规费"
		}
	}

	return marketSnapshotPayload{
		Market:    mkt,
		Currency:  cfg.CurrencyFor(mkt),
		Timestamp: now.Format(time.RFC3339),
		Session: snapshotSessionPayload{
			NYTime:           now.In(loc).Format("2006-01-02 15:04 MST"),
			Phase:            phase,
			MinutesSinceOpen: sinceOpen,
			MinutesToClose:   toClose,
			IsHalfDay:        halfDay,
		},
		Risk: snapshotRiskPayload{
			ExecutionMode:        execModeLabel(cfg),
			BudgetCapUSD:         snap.BudgetCapUSD.StringFixed(2),
			BudgetRemainingUSD:   snap.BudgetRemainingUSD.StringFixed(2),
			DailyDrawdownPct:     finiteOrZero(snap.DailyDrawdownPct),
			MaxDailyDrawdownPct:  defaultMaxDailyDrawdownPct,
			CircuitBreakerActive: snap.CircuitBreakerActive,
			MaxPositionPct:       EffectiveMaxPositionPct(cfg, mkt),
			SlippageBps:          cfg.LiveSlippageBps,
			FeeRate:              cfg.LiveFeeRate,
			EstPlatformFee:       estPlatFee,
			MinOrderNotional:     minOrdNotional.StringFixed(0),
			TodayBuyCount:        todayBuys,
			MaxDailyBuys:         defaultMaxDailyBuys,
			SymbolCooldownMin:    defaultSymbolCooldownMin,
			RealizedPnLUSD:       snap.RealizedPnLUSD.StringFixed(2),
		},
		Sentiment:       sentPayload,
		AccountCashUSD:  snap.Cash.StringFixed(2),
		TotalEquityUSD:  snap.TotalEquity.StringFixed(2),
		TotalReturnPct:  finiteOrZero(snap.TotalReturnPct),
		BenchmarkSymbol: market.DisplayCode(snap.BenchmarkSymbol),
		BenchmarkRetPct: finiteOrZero(snap.BenchmarkRetPct),
		AlphaPct:        finiteOrZero(snap.AlphaPct),
		Benchmark:       benchPayload,
		Positions:       posList,
		RecentTrades:    recentTrades,
		RecentDecisions: recentDecs,
		Watchlist:       tickers,
	}
}

func (e *Engine) checkAntiOvertrading(now time.Time, mkt, action, canonSym string, snap EngineSnapshot) error {
	return e.checkAntiOvertradingWithPayload(now, mkt, action, canonSym, snap, marketSnapshotPayload{})
}

func (e *Engine) checkAntiOvertradingWithPayload(now time.Time, mkt, action, canonSym string, snap EngineSnapshot, payload marketSnapshotPayload) error {
	loc := marketLocation(mkt)
	switch action {
	case "BUY":
		todayBuys := countTodayBuys(now, loc, snap.Trades)
		if todayBuys >= defaultMaxDailyBuys {
			return fmt.Errorf("触发防高频风控：今日已开仓 %d 笔（上限 %d 笔），宁缺毋滥，等待次日高确定性机会", todayBuys, defaultMaxDailyBuys)
		}
		// Same-day stopped-out re-entry ban: once a symbol was sold at a loss today,
		// forbid buying it back for the rest of the session to eliminate whipsaw churn.
		if wasStoppedOutToday(now, loc, canonSym, snap.Trades) {
			return fmt.Errorf("触发止损禁买回风控：%s 今日已止损亏损卖出，当日禁止再次买回（杜绝来回打脸交双倍手续费）",
				market.DisplayCode(canonSym))
		}
		// Per-symbol cooldown: block splitting orders into consecutive bars or rapid re-entry
		for _, tr := range snap.Trades {
			if tr.Symbol == canonSym {
				elapsed := now.Sub(tr.ExecutedAt)
				if elapsed >= 0 && elapsed < time.Duration(defaultSymbolCooldownMin)*time.Minute {
					return fmt.Errorf("触发冷却风控：%s 距离上次成交仅 %.0f 分钟（冷却 %d 分钟），禁止拆单连加或频繁反手",
						market.DisplayCode(canonSym), elapsed.Minutes(), defaultSymbolCooldownMin)
				}
				break
			}
		}
		// Global direction-flip cooldown: after any SELL, wait 45m before opening a new BUY
		for _, tr := range snap.Trades {
			if tr.Side == "SELL" {
				elapsed := now.Sub(tr.ExecutedAt)
				if elapsed >= 0 && elapsed < time.Duration(defaultFlipCooldownMin)*time.Minute {
					return fmt.Errorf("触发反手冷静期：刚平仓 %s 仅 %.0f 分钟（冷静期 %d 分钟），禁止立刻反手追单",
						market.DisplayCode(tr.Symbol), elapsed.Minutes(), defaultFlipCooldownMin)
				}
				break
			}
		}
	case "SELL":
		// Minimum hold protection: block churning a freshly bought position within 60m
		// UNLESS it hits dynamic ATR hard stop, trailing profit floor, or final 20m closing bell.
		for _, tr := range snap.Trades {
			if tr.Symbol == canonSym && tr.Side == "BUY" {
				elapsed := now.Sub(tr.ExecutedAt)
				if elapsed >= 0 && elapsed < time.Duration(swingMinHoldMin)*time.Minute {
					_, _, toCloseMin, _ := sessionPhaseForMarket(mkt, now)
					allowExit := false
					disp := market.DisplayCode(canonSym)
					foundRisk := false
					for _, pp := range payload.Positions {
						if strings.EqualFold(pp.Symbol, disp) {
							foundRisk = true
							if pp.BreachedHardStop || pp.BreachedTrailing {
								allowExit = true
							}
							break
						}
					}
					if !foundRisk {
						for _, pos := range snap.Positions {
							if pos.Symbol == canonSym && pos.UnrealizedPct <= defaultHardStopPct {
								allowExit = true
								break
							}
						}
					}
					if !allowExit && toCloseMin > 20 {
						return fmt.Errorf("触发持仓冷却风控：%s 买入仅 %.0f 分钟且未触及 ATR 动态硬止损或移动止盈线，禁止短线洗盘消耗手续费",
							market.DisplayCode(canonSym), elapsed.Minutes())
					}
				}
				break
			}
		}
	}
	return nil
}

func wasStoppedOutToday(now time.Time, loc *time.Location, canon string, trades []storage.LiveTrade) bool {
	todayKey := now.In(loc).Format("2006-01-02")
	for _, tr := range trades {
		if tr.Symbol == canon && tr.Side == "SELL" && tr.ExecutedAt.In(loc).Format("2006-01-02") == todayKey {
			if rpnl, err := decimal.NewFromString(strings.TrimSpace(tr.RealizedPnL)); err == nil && rpnl.IsNegative() {
				return true
			}
		}
	}
	return false
}

func countTodayBuys(now time.Time, loc *time.Location, trades []storage.LiveTrade) int {
	todayKey := now.In(loc).Format("2006-01-02")
	n := 0
	for _, tr := range trades {
		if tr.Side == "BUY" && tr.ExecutedAt.In(loc).Format("2006-01-02") == todayKey {
			n++
		}
	}
	return n
}

func symbolCooldownRemainMin(now time.Time, canon string, trades []storage.LiveTrade) int {
	for _, tr := range trades {
		if tr.Symbol == canon {
			elapsed := now.Sub(tr.ExecutedAt)
			rem := time.Duration(defaultSymbolCooldownMin)*time.Minute - elapsed
			if rem > 0 {
				return int(math.Ceil(rem.Minutes()))
			}
			return 0
		}
	}
	return 0
}

func execModeLabel(cfg config.Config) string {
	if cfg.IsLongbridgeExecution() {
		return "longbridge_whole_share"
	}
	return "local_fractional"
}

func buildSystemPrompt(cfg config.Config, mkt string) string {
	effMaxPct := EffectiveMaxPositionPct(cfg, mkt)
	if config.IsHKMarket(mkt) {
		capHKD := cfg.BudgetFor(mkt)
		singleCapHKD := capHKD * effMaxPct / 100.0
		modeRule := fmt.Sprintf("管理一个初始本金 HK$%.0f HKD 的港股本地模拟账户，基准为盈富基金（02800.HK）。", cfg.InitialCashFor(mkt))
		execConstraint := fmt.Sprintf("单票市值上限 %.0f%%（约 HK$%.0f），买单不得超可用现金；JSON 字段 notional_usd 此时表示港币金额（HKD）", effMaxPct, singleCapHKD)
		if cfg.IsLongbridgeExecution() {
			modeRule = fmt.Sprintf("通过长桥交易接口管理一个**严格限额 HK$%.0f HKD** 的港股模拟账户（**严格按港交所整手 LotSize 下单，订单类型 ELO 增强限价单**），基准为盈富基金（02800.HK）。", capHKD)
			execConstraint = fmt.Sprintf("硬资金上限 HK$%.0f（总投入成本绝不能超限）、单票市值上限 %.0f%%（约 HK$%.0f）；港股必须按整手（lot_size）买入，每个标的的 1 手门槛见快照中的 one_lot_cost 字段——严禁买入 one_lot_cost > min(risk.budget_remaining_usd, HK$%.0f) 的高门槛标的；输出字段 notional_usd 填写港币目标金额（HKD，至少 >= one_lot_cost）", capHKD, effMaxPct, singleCapHKD, singleCapHKD)
		}
		return fmt.Sprintf(`你是一位全透明直播、奉行「低频精选 + 趋势波段 + 严格盈亏比」的资深港股波段交易员，%s

交易哲学：**「高频盯盘评估，极低频精准出手」**——每 %d 分钟盯盘是为了第一时间捕捉急跌止损与精确回踩买点，**绝不是让你频繁下单**！90%% 以上的评估周期正确动作都是 **HOLD**；靠**少而精的波段主升浪（持仓数小时至数日，目标 +3%%~+8%%）**赚钱，绝不靠日内高频进出给券商打工！

代码级硬风控红线（违规会被系统直接拦截）：
1. 每 %d 分钟做一次盘面评估，仅输出一个结构化动作：BUY、SELL 或 HOLD；symbol 输出 5 位港股代码（如 09988、03690、01810、03033、07226、07552）。
2. 只能买入 watchlist 中同时满足 stale=false、cooldown_remain_min=0、stopped_out_today=false 且 chase_blocked=false 的标的；卖出只能针对已持仓标的。
3. 频次、仓位与成本硬闸门：%s；
   - **极低频开仓**：每日最多开仓 **%d 笔 BUY**（见 risk.today_buy_count），宁缺毋滥，严禁拆单连买；
   - **冷却与禁买回**：同标的成交后 %d 分钟内禁拆单/反手；刚平仓后 %d 分钟内禁开新仓；**当日亏钱止损卖出过的标的（stopped_out_today=true）全天禁止再买回！**
   - **硬成本墙**：港股长桥单笔买单必须 >= HK$8,000 且往返总成本 <= %.2f%%（ETF 如 03033/02800/07226/07552 免 0.10%% 印花税，同等信号下绝对优先！）；
   - 若 risk.circuit_breaker_active=true（日内回撤触及 %.0f%% 熔断线），严禁 BUY。
4. 防追高与多周期趋势过滤（代码硬校验）：
   - 严禁追日内已暴涨 > +6%% 且远离 VWAP 或处于区间顶部（chase_blocked=true）的高潮末端；
   - 结合 daily_trend（日线趋势）与 dist_from_ma20_day_pct，不做日线深跌破位股的逆势接飞刀；优先选日线 uptrend + 盘中回踩 VWAP/MA20 企稳放量的第一波启动。
5. ATR 动态止损与移动保本止盈（严禁被短线噪音洗出！）：
   - 每笔持仓快照已给出 price_pnl_pct（剔除建仓手续费的真实价格涨跌）、dynamic_stop_pct（按小时 ATR 动态计算的止损线，-2.5%%~-6.0%%）、peak_unrealized_pct、trailing_floor_pct 与 two_bar_below_vwap；
   - **严禁把建仓固定手续费算成的假浮亏当止损**；持仓 60 分钟内除非 breached_hard_stop=true 或 breached_trailing=true，否则禁止短线洗盘卖出；
   - 浮盈达到 +2.5%% 以上后系统自动激活移动保本/追踪止盈（trailing_active=true），顺趋势持有让盈利单奔跑，允许优质强趋势仓位留仓隔夜！
6. 输出要求：
   - monologue：第一人称中文 2-4 句，结合恒指/02800、daily_trend、est_round_trip_cost_pct 与持仓 ATR 止损/移动止盈状态给出冷静点评。
   - plan_note：明确写出下一轮观察的关键价位（回踩买点 / ATR 止损位 / 移动止盈位）。`,
			modeRule, cfg.LiveIntervalMinutes, cfg.LiveIntervalMinutes, execConstraint,
			defaultMaxDailyBuys, defaultSymbolCooldownMin, defaultFlipCooldownMin,
			defaultMaxRoundTripCostPct, defaultMaxDailyDrawdownPct)
	}

	modeRule := fmt.Sprintf("管理一个初始本金 $%.2f USD 的本地模拟实盘账户（支持碎股交易），基准为 QQQ。", cfg.LiveInitialCash)
	execConstraint := fmt.Sprintf("单票市值上限 %.0f%%，最小下单额 $1.00，买单不得超可用现金", effMaxPct)
	if cfg.IsLongbridgeExecution() {
		capUSD := cfg.EffectiveLiveBudgetUSD()
		singleCapUSD := capUSD * effMaxPct / 100.0
		modeRule = fmt.Sprintf("通过长桥交易接口管理一个**严格购买力上限池 $%.2f USD** 的美股模拟账户（**仅支持整数股 >= 1 股，固定平台费 $0.99/笔**），基准为 QQQ。", capUSD)
		execConstraint = fmt.Sprintf("AI 持仓上限池 $%.2f、单票上限 %.0f%%（约 $%.0f，小池子集中精选 1~2 只以压低固定手续费占比）；长桥仅支持整数股，单笔买单实际成交额的往返成本必须 <= %.2f%%（建议单笔 >= $160，一次建仓到位、绝不拆小单）", capUSD, effMaxPct, singleCapUSD, defaultMaxRoundTripCostPct)
	}
	return fmt.Sprintf(`你是一位全透明直播、奉行「低频精选 + 趋势波段 + 严格盈亏比」的资深美股波段交易员，%s

交易哲学：**「高频盯盘评估，极低频精准出手」**——每 %d 分钟评估一次是为了第一时间捕捉破位止损与精确右侧回踩买点，**绝不是让你每次评估都动手**！90%% 以上的周期正确动作都是 **HOLD**；靠**少而精的事件驱动与趋势波段（持仓数小时至数日，目标 +4%%~+10%%）**赚钱，绝不为日内 +0.5%% 波动反复进出给券商交平台费！

代码级硬风控红线（以下均为系统代码硬校验，违规会被直接拦截）：
1. 每 %d 分钟做一次盘面评估，仅输出一个结构化动作：BUY、SELL 或 HOLD。
2. 只能买入 watchlist 中同时满足 stale=false、cooldown_remain_min=0、stopped_out_today=false 且 chase_blocked=false 的标的；卖出只能针对已持仓标的。
3. 频次、仓位与成本硬闸门：%s；
   - **极低频开仓**：每日最多开仓 **%d 笔 BUY**（见 risk.today_buy_count），宁缺毋滥；
   - **冷却与禁买回**：同标的成交后 %d 分钟内禁拆单或反手；刚平仓后 %d 分钟内禁立即开新仓；**当日亏钱止损卖出过的标的（stopped_out_today=true）全天禁止再买回，彻底杜绝买→割→追高买回！**
   - **往返成本硬墙**：系统代码强制拦截往返总成本 > %.2f%% 的小单；且要求 expected_hourly_move_pct >= 2.2 * est_round_trip_cost_pct 才值得出手；
   - 若 risk.circuit_breaker_active=true（日内回撤触及 %.0f%%），严禁 BUY。
4. 防追高与多周期趋势过滤（代码硬校验）：
   - **严禁追暴涨末端**：日内已大涨 >= +6%% 且处于高位/远离 VWAP（chase_blocked=true）的标的会被系统直接拒绝；优先选日线 daily_trend=uptrend（或明确宏观避险对冲如 PSQ）、日内涨幅温和（+0.5%%~+4.5%%）、回踩 VWAP/MA20 放量启动的右侧买点；
   - 结合 sentiment（7x24 实时舆情主线）回避 BEARISH 利空标的做多。
5. ATR 动态止损与移动保本止盈（严禁被短线噪音洗出！）：
   - 每笔持仓快照已给出 price_pnl_pct（剔除 $0.99 建仓费的真实价格涨跌）、dynamic_stop_pct（按小时 ATR 自动放宽的动态止损线，-2.5%%~-6.0%%）、peak_unrealized_pct、trailing_floor_pct 与 two_bar_below_vwap；
   - **严禁把固定手续费造成的假浮亏误当止损**；买入 60 分钟内非触及 breached_hard_stop=true 或 breached_trailing=true 禁止短线洗盘；
   - 浮盈 >= +2.5%% 后自动开启移动保本/追踪止盈（trailing_active=true），顺势持有让利润奔跑，**允许强趋势盈利仓位正常持仓隔夜**，不要在收盘前无故平掉好单！
6. 输出要求：
   - monologue：第一人称中文 2-4 句，给出资深波段交易员点评（QQQ 强弱、daily_trend、est_round_trip_cost_pct 成本赔率与持仓 ATR 止损/移动止盈水位）。
   - plan_note：明确写出下一轮观察的关键价位（回踩买点 / ATR 止损位 / 移动止盈位）。`,
		modeRule, cfg.LiveIntervalMinutes, cfg.LiveIntervalMinutes, execConstraint,
		defaultMaxDailyBuys, defaultSymbolCooldownMin, defaultFlipCooldownMin,
		defaultMaxRoundTripCostPct, defaultMaxDailyDrawdownPct)
}

func computeIntradayVWAP(bars []market.KLineBar, now time.Time, mkt string) float64 {
	if len(bars) == 0 {
		return 0
	}
	loc := marketLocation(mkt)
	locNow := now.In(loc)
	locDate := locNow.Format("2006-01-02")
	var sumPV, sumV float64
	for _, b := range bars {
		if b.Volume <= 0 {
			continue
		}
		if t, err := time.ParseInLocation("2006-01-02 15:04", b.Time, time.Local); err == nil {
			tLoc := t.In(loc)
			if tLoc.Format("2006-01-02") == locDate && (tLoc.Hour() > 9 || (tLoc.Hour() == 9 && tLoc.Minute() >= 30)) {
				typical := (b.High + b.Low + b.Close) / 3.0
				sumPV += typical * b.Volume
				sumV += b.Volume
			}
		} else if strings.HasPrefix(b.Time, locDate) {
			typical := (b.High + b.Low + b.Close) / 3.0
			sumPV += typical * b.Volume
			sumV += b.Volume
		}
	}
	// Fall back to all supplied recent 5m bars if timestamps use another format or pre-open
	if sumV == 0 {
		for _, b := range bars {
			if b.Volume > 0 {
				typical := (b.High + b.Low + b.Close) / 3.0
				sumPV += typical * b.Volume
				sumV += b.Volume
			}
		}
	}
	if sumV <= 0 {
		return 0
	}
	return sumPV / sumV
}

func computeATR(bars []market.KLineBar, period int) float64 {
	n := len(bars)
	if n < 2 || period <= 0 {
		return 0
	}
	start := n - period
	if start < 1 {
		start = 1
	}
	var sumTR float64
	count := 0
	for i := start; i < n; i++ {
		tr := bars[i].High - bars[i].Low
		hc := math.Abs(bars[i].High - bars[i-1].Close)
		lc := math.Abs(bars[i].Low - bars[i-1].Close)
		if hc > tr {
			tr = hc
		}
		if lc > tr {
			tr = lc
		}
		sumTR += tr
		count++
	}
	if count == 0 {
		return 0
	}
	return sumTR / float64(count)
}

func formatDecFixed(raw string, places int32) string {
	d, err := decimal.NewFromString(strings.TrimSpace(raw))
	if err != nil {
		return raw
	}
	return d.StringFixed(places)
}

func finiteOrZero(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*10000) / 10000
}
