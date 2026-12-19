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

// EngineSnapshot is a thread-safe point-in-time view of the entire live trading room for UI rendering.
type EngineSnapshot struct {
	AutoRunning       bool
	Deciding          bool
	StreamingText     string
	LastError         string
	NextRunAt         time.Time
	FeedStatus        FeedStatus
	Watchlist         []string
	BenchmarkSymbol   string
	Account           storage.LiveAccount
	InitialCash       decimal.Decimal
	Cash              decimal.Decimal
	MarketValue       decimal.Decimal
	TotalEquity       decimal.Decimal
	TotalPnL          decimal.Decimal
	TotalReturnPct    float64
	PositionWeightPct float64
	BenchmarkRetPct   float64
	AlphaPct          float64
	WinRatePct        float64
	WinCount          int
	ClosedSellCount   int
	MaxDrawdownPct    float64
	TotalFeesUSD      decimal.Decimal
	TotalInputTokens  int
	TotalOutputTokens int
	DecisionCount     int
	RadarScores       [6]float64
	LatestConfidence  float64
	LatestStance      string
	LatestPlanNote    string
	HunterRanks       []HunterRank
	Quotes            map[string]QuoteSnapshot
	Positions         []LivePositionView
	Trades            []storage.LiveTrade
	Decisions         []storage.LiveDecision
	EquityPoints      []storage.LiveEquityPoint
}

// TradeAudit bundles a trade with the exact AI decision and market snapshot that produced it.
type TradeAudit struct {
	Trade    storage.LiveTrade
	Decision storage.LiveDecision
}

// Engine orchestrates the $100 US AI paper trading room:
// Longbridge real-time feed + 5m indicator snapshot + OpenAI Responses API + atomic SQLite ledger.
type Engine struct {
	cfgMgr    *config.Manager
	db        *storage.DB
	marketSvc *market.Service
	feed      MarketFeed
	aiClient  DecisionProvider

	mu            sync.RWMutex
	account       storage.LiveAccount
	autoRunning   bool
	deciding      bool
	streamingText string
	lastError     string
	nextRunAt     time.Time
	listeners     []func()

	loopMu     sync.Mutex
	loopCancel context.CancelFunc
	feedCtx    context.Context
	feedCancel context.CancelFunc
}

// NewEngine initializes the live trading engine and immediately restores the persisted ledger from SQLite.
func NewEngine(cfgMgr *config.Manager, db *storage.DB, marketSvc *market.Service) *Engine {
	return NewEngineWithDeps(
		cfgMgr,
		db,
		marketSvc,
		NewLongbridgeFeed(cfgMgr),
		NewOpenAIResponsesClient(cfgMgr),
	)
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
	initCash := decimal.NewFromFloat(cfg.LiveInitialCash).StringFixed(6)
	acc, err := db.GetOrCreateLiveAccount(storage.DefaultLiveAccountName, initCash, cfg.LiveBenchmark)
	if err != nil {
		acc = storage.LiveAccount{
			Name:            storage.DefaultLiveAccountName,
			Currency:        "USD",
			InitialCash:     initCash,
			Cash:            initCash,
			BenchmarkSymbol: cfg.LiveBenchmark,
		}
	}

	e := &Engine{
		cfgMgr:    cfgMgr,
		db:        db,
		marketSvc: marketSvc,
		feed:      feed,
		aiClient:  aiClient,
		account:   acc,
	}

	if feed != nil {
		feed.OnUpdate(func(q QuoteSnapshot) {
			e.maybeInitBenchmarkBase(q)
			e.notify()
		})
	}
	return e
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

// StartFeed connects the Longbridge real-time quote stream for the watchlist + QQQ benchmark.
func (e *Engine) StartFeed() error {
	e.loopMu.Lock()
	if e.feedCancel != nil {
		e.feedCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	e.feedCtx = ctx
	e.feedCancel = cancel
	e.loopMu.Unlock()

	if e.feed == nil {
		return nil
	}
	err := e.feed.Start(ctx, e.allSubscribedSymbols())
	e.mu.Lock()
	if err != nil {
		e.lastError = err.Error()
	} else {
		e.lastError = ""
	}
	e.mu.Unlock()
	e.notify()
	return err
}

// StartAuto begins the automatic 5-minute bar-close AI decision loop (and starts the feed if needed).
func (e *Engine) StartAuto() error {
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
	e.nextRunAt = nextBarCloseTime(time.Now(), e.cfgMgr.Get().LiveIntervalMinutes)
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
	e.StopAuto()
	e.loopMu.Lock()
	if e.feedCancel != nil {
		e.feedCancel()
		e.feedCancel = nil
	}
	e.loopMu.Unlock()
	if e.feed != nil {
		e.feed.Stop()
	}
}

func (e *Engine) runAutoLoop(ctx context.Context) {
	for {
		interval := e.cfgMgr.Get().LiveIntervalMinutes
		if interval < 1 {
			interval = 5
		}
		next := nextBarCloseTime(time.Now(), interval)
		e.mu.Lock()
		e.nextRunAt = next
		e.mu.Unlock()
		e.notify()

		wait := time.Until(next)
		if wait < time.Second {
			wait = time.Second
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
			runCtx, cancel := context.WithTimeout(ctx, 75*time.Second)
			_, _ = e.RunDecisionCycle(runCtx)
			cancel()
		}
	}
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

// Candlesticks fetches 5m (or other period) bars from Longbridge first, falling back to free marketSvc if disconnected.
func (e *Engine) Candlesticks(ctx context.Context, symbol string, period market.Period, count int) ([]market.KLineBar, error) {
	if e.feed != nil && e.feed.Status().Connected {
		if bars, err := e.feed.Candlesticks(ctx, symbol, period, count); err == nil && len(bars) > 0 {
			return bars, nil
		}
	}
	if e.marketSvc != nil {
		return e.marketSvc.KLine(ctx, symbol, period, market.AdjustQFQ, count)
	}
	return nil, fmt.Errorf("无可用 K 线数据源")
}

// AddWatchSymbol adds a US ticker to the live watchlist and subscribes to it.
func (e *Engine) AddWatchSymbol(raw string) error {
	canon, mkt := market.NormalizeSymbol(raw)
	if canon == "" || mkt != market.MarketUS {
		return fmt.Errorf("第一版观察池仅支持美股代码（如 NVDA / AAPL / TSLA）")
	}
	err := e.cfgMgr.Update(func(c *config.Config) {
		for _, s := range c.LiveWatchlist {
			if strings.EqualFold(s, canon) {
				return
			}
		}
		c.LiveWatchlist = append(c.LiveWatchlist, canon)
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

// RemoveWatchSymbol removes a ticker from the live watchlist.
func (e *Engine) RemoveWatchSymbol(symbol string) error {
	canon, _ := market.NormalizeSymbol(symbol)
	err := e.cfgMgr.Update(func(c *config.Config) {
		var next []string
		for _, s := range c.LiveWatchlist {
			if !strings.EqualFold(s, canon) {
				next = append(next, s)
			}
		}
		if len(next) > 0 {
			c.LiveWatchlist = next
		}
	})
	if err != nil {
		return err
	}
	e.notify()
	return nil
}

// ResetAccount resets the $100 live ledger (clears positions, trades, decisions, equity curve).
func (e *Engine) ResetAccount() error {
	cfg := e.cfgMgr.Get()
	initCash := decimal.NewFromFloat(cfg.LiveInitialCash).StringFixed(6)
	e.mu.Lock()
	accID := e.account.ID
	e.mu.Unlock()

	if err := e.db.ResetLiveAccount(accID, initCash, cfg.LiveBenchmark); err != nil {
		return err
	}
	acc, err := e.db.GetLiveAccountByName(storage.DefaultLiveAccountName)
	if err == nil {
		e.mu.Lock()
		e.account = acc
		e.streamingText = ""
		e.lastError = ""
		e.mu.Unlock()
	}
	e.notify()
	return nil
}

// InspectTradeAudit returns the exact trade record plus the full AI decision and market snapshot that produced it.
func (e *Engine) InspectTradeAudit(tradeID int64) (TradeAudit, error) {
	e.mu.RLock()
	accID := e.account.ID
	e.mu.RUnlock()

	trades, err := e.db.ListLiveTrades(accID, 500)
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

	now := time.Now()
	cfg := e.cfgMgr.Get()
	snap := e.SnapshotState()
	payload := e.buildSnapshotPayload(ctx, now, cfg, snap)
	snapJSONBytes, _ := json.Marshal(payload)
	snapJSON := string(snapJSONBytes)

	systemPrompt := buildSystemPrompt(cfg)
	userPrompt := fmt.Sprintf("以下是当前 5 分钟周期收盘时的美股实时行情快照、技术指标与 $%.2f 模拟账户状态（JSON）：\n%s\n\n请给出本轮唯一交易决策（BUY / SELL / HOLD）及直播间交易员独白。", cfg.LiveInitialCash, snapJSON)

	var streamBuf strings.Builder
	res, err := e.aiClient.Decide(ctx, systemPrompt, userPrompt, func(delta string) {
		streamBuf.WriteString(delta)
		e.mu.Lock()
		e.streamingText = streamBuf.String()
		e.mu.Unlock()
		e.notify()
	})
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
		allowed := make(map[string]bool, len(cfg.LiveWatchlist))
		for _, s := range cfg.LiveWatchlist {
			c, _ := market.NormalizeSymbol(s)
			allowed[c] = true
		}
		q := snap.Quotes[canonSym]
		matcher := NewMatcher(e.db, MatchConfig{
			MaxStaleAge:    time.Duration(cfg.LiveStaleSeconds) * time.Second,
			SlippageBps:    decimal.NewFromFloat(cfg.LiveSlippageBps),
			FeeRate:        decimal.NewFromFloat(cfg.LiveFeeRate),
			MinNotionalUSD: decimal.NewFromInt(1),
			MaxPositionPct: decimal.NewFromFloat(cfg.LiveMaxPositionPct),
		})
		_, fillErr := matcher.Execute(FillRequest{
			AccountID:   snap.Account.ID,
			DecisionID:  decID,
			Side:        action,
			Symbol:      canonSym,
			NotionalUSD: notional,
			Quote:       q,
			TotalEquity: snap.TotalEquity,
			AllowedPool: allowed,
			Now:         now,
		})
		if fillErr != nil {
			decRow.Status = "rejected"
			decRow.RejectReason = fillErr.Error()
			_ = e.markDecisionRejected(decID, fillErr.Error())
		} else {
			decRow.Status = "filled"
		}
	}

	// Refresh account from DB and record an equity vs QQQ benchmark point
	if refreshed, err := e.db.GetLiveAccountByName(storage.DefaultLiveAccountName); err == nil {
		e.mu.Lock()
		e.account = refreshed
		e.mu.Unlock()
	}
	e.recordEquityPoint(now)
	e.notify()
	return decRow, nil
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
	acc, err := e.db.GetLiveAccountByName(storage.DefaultLiveAccountName)
	if err != nil {
		e.mu.RLock()
		acc = e.account
		e.mu.RUnlock()
	} else {
		e.mu.Lock()
		e.account = acc
		e.mu.Unlock()
	}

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
	now := time.Now()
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

	benchSym, _ := market.NormalizeSymbol(acc.BenchmarkSymbol)
	benchRetPct := 0.0
	if bq, ok := quotes[benchSym]; ok && bq.Last.IsPositive() {
		base, _ := decimal.NewFromString(acc.BenchmarkBasePrice)
		if base.IsPositive() {
			benchRetPct, _ = bq.Last.Sub(base).Div(base).Mul(decimal.NewFromInt(100)).Float64()
		}
	}

	trades, _ := e.db.ListLiveTrades(acc.ID, 60)
	decisions, _ := e.db.ListLiveDecisions(acc.ID, 40)
	eqPts, _ := e.db.ListLiveEquityPoints(acc.ID, 240)

	posWeightPct := 0.0
	if totalEquity.IsPositive() {
		posWeightPct, _ = mv.Div(totalEquity).Mul(decimal.NewFromInt(100)).Float64()
	}

	// Compute realized win rate and cumulative fees from trades
	totalFees := decimal.Zero
	winCount, closedCount := 0, 0
	for _, tr := range trades {
		if fee, err := decimal.NewFromString(tr.FeeUSD); err == nil {
			totalFees = totalFees.Add(fee)
		}
		if tr.Side == "SELL" {
			closedCount++
			if rpnl, err := decimal.NewFromString(tr.RealizedPnL); err == nil && rpnl.IsPositive() {
				winCount++
			}
		}
	}
	winRatePct := 0.0
	if closedCount > 0 {
		winRatePct = float64(winCount) / float64(closedCount) * 100
	}

	// Compute max drawdown from equity curve
	maxDD := 0.0
	peakNAV := 1.0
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
	}

	// Aggregate token telemetry & extract latest radar scores / stance / plan
	inTok, outTok := 0, 0
	for _, d := range decisions {
		inTok += d.InputTokens
		outTok += d.OutputTokens
	}
	radar := [6]float64{62, 58, 60, 65, 78, 55}
	latestConf := 0.60
	latestStance := "休市防守观察中 · 等待长桥实时行情与 5m K 线收盘共振信号"
	latestPlan := "开盘量价共振突破 5m 均线再择机建仓，缩量不追高，单票上限 35%"
	if len(decisions) > 0 {
		latest := decisions[0]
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

	heldSet := make(map[string]bool, len(posViews))
	for _, pv := range posViews {
		heldSet[pv.Symbol] = true
	}
	ranks := make([]HunterRank, 0, len(cfg.LiveWatchlist))
	for i, sym := range cfg.LiveWatchlist {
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
	e.mu.RUnlock()

	return EngineSnapshot{
		AutoRunning:       autoRunning,
		Deciding:          deciding,
		StreamingText:     streamTxt,
		LastError:         lastErr,
		NextRunAt:         nextRun,
		FeedStatus:        feedStatus,
		Watchlist:         append([]string{}, cfg.LiveWatchlist...),
		BenchmarkSymbol:   benchSym,
		Account:           acc,
		InitialCash:       initCash,
		Cash:              cash,
		MarketValue:       mv,
		TotalEquity:       totalEquity,
		TotalPnL:          totalPnL,
		TotalReturnPct:    totalRetPct,
		PositionWeightPct: posWeightPct,
		BenchmarkRetPct:   benchRetPct,
		AlphaPct:          totalRetPct - benchRetPct,
		WinRatePct:        winRatePct,
		WinCount:          winCount,
		ClosedSellCount:   closedCount,
		MaxDrawdownPct:    maxDD,
		TotalFeesUSD:      totalFees,
		TotalInputTokens:  inTok,
		TotalOutputTokens: outTok,
		DecisionCount:     len(decisions),
		RadarScores:       radar,
		LatestConfidence:  latestConf,
		LatestStance:      latestStance,
		LatestPlanNote:    latestPlan,
		HunterRanks:       ranks,
		Quotes:            quotes,
		Positions:         posViews,
		Trades:            trades,
		Decisions:         decisions,
		EquityPoints:      eqPts,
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
	out := make([]string, 0, len(cfg.LiveWatchlist)+1)
	out = append(out, cfg.LiveWatchlist...)
	if cfg.LiveBenchmark != "" {
		out = append(out, cfg.LiveBenchmark)
	}
	return dedupeCanonical(out)
}

type snapshotTickerPayload struct {
	Symbol    string  `json:"symbol"`
	Last      float64 `json:"last"`
	Bid1      float64 `json:"bid1"`
	Ask1      float64 `json:"ask1"`
	ChangePct float64 `json:"change_pct"`
	Volume    int64   `json:"volume"`
	Stale     bool    `json:"stale"`
	MA5       float64 `json:"ma5,omitempty"`
	MA20      float64 `json:"ma20,omitempty"`
	RSI6      float64 `json:"rsi6,omitempty"`
	MACDDIF   float64 `json:"macd_dif,omitempty"`
	MACDDEA   float64 `json:"macd_dea,omitempty"`
	MACDHist  float64 `json:"macd_hist,omitempty"`
	LastBar   string  `json:"last_bar,omitempty"`
}

type snapshotPositionPayload struct {
	Symbol        string  `json:"symbol"`
	Shares        string  `json:"shares"`
	AvgCost       string  `json:"avg_cost"`
	LastPrice     string  `json:"last_price"`
	MarketValue   string  `json:"market_value"`
	UnrealizedPct float64 `json:"unrealized_pct"`
	WeightPct     float64 `json:"weight_pct"`
}

type marketSnapshotPayload struct {
	Timestamp       string                    `json:"timestamp"`
	AccountCashUSD  string                    `json:"account_cash_usd"`
	TotalEquityUSD  string                    `json:"total_equity_usd"`
	TotalReturnPct  float64                   `json:"total_return_pct"`
	BenchmarkSymbol string                    `json:"benchmark_symbol"`
	BenchmarkRetPct float64                   `json:"benchmark_return_pct"`
	AlphaPct        float64                   `json:"alpha_pct"`
	Positions       []snapshotPositionPayload `json:"positions"`
	Watchlist       []snapshotTickerPayload   `json:"watchlist"`
}

func (e *Engine) buildSnapshotPayload(ctx context.Context, now time.Time, cfg config.Config, snap EngineSnapshot) marketSnapshotPayload {
	staleAge := time.Duration(cfg.LiveStaleSeconds) * time.Second
	posList := make([]snapshotPositionPayload, 0, len(snap.Positions))
	for _, p := range snap.Positions {
		posList = append(posList, snapshotPositionPayload{
			Symbol:        market.DisplayCode(p.Symbol),
			Shares:        p.Shares.StringFixed(4),
			AvgCost:       p.AvgCost.StringFixed(2),
			LastPrice:     p.LastPrice.StringFixed(2),
			MarketValue:   p.MarketValue.StringFixed(2),
			UnrealizedPct: p.UnrealizedPct,
			WeightPct:     p.WeightPct,
		})
	}

	tickers := make([]snapshotTickerPayload, 0, len(snap.Watchlist))
	for _, sym := range snap.Watchlist {
		canon, _ := market.NormalizeSymbol(sym)
		q := snap.Quotes[canon]
		lastF, _ := q.Last.Float64()
		bidF, _ := q.Bid1.Float64()
		askF, _ := q.Ask1.Float64()
		tp := snapshotTickerPayload{
			Symbol:    market.DisplayCode(canon),
			Last:      lastF,
			Bid1:      bidF,
			Ask1:      askF,
			ChangePct: q.ChangePct(),
			Volume:    q.Volume,
			Stale:     q.IsStale(now, staleAge),
		}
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
		}
		tickers = append(tickers, tp)
	}

	return marketSnapshotPayload{
		Timestamp:       now.Format(time.RFC3339),
		AccountCashUSD:  snap.Cash.StringFixed(2),
		TotalEquityUSD:  snap.TotalEquity.StringFixed(2),
		TotalReturnPct:  snap.TotalReturnPct,
		BenchmarkSymbol: market.DisplayCode(snap.BenchmarkSymbol),
		BenchmarkRetPct: snap.BenchmarkRetPct,
		AlphaPct:        snap.AlphaPct,
		Positions:       posList,
		Watchlist:       tickers,
	}
}

func buildSystemPrompt(cfg config.Config) string {
	return fmt.Sprintf(`你是一位全透明直播的 AI 美股日内量化交易员，管理一个初始本金 $%.2f USD 的模拟实盘账户（支持碎股交易），基准为 QQQ。
规则与约束：
1. 每 5 分钟 K 线收盘做一次决策，每次仅输出一个结构化动作：BUY、SELL 或 HOLD。
2. 只能交易 watchlist 中给出的美股标的，且不得对 stale=true（行情过期）的标的下单。
3. 严控风险：单票仓位上限 %.0f%%，最小下单额 $1.00，买单不得超过可用现金，卖单只能卖出已持仓标的。
4. 若当前无高胜率机会、指标背离或行情过期，请果断选择 HOLD 并说明等待条件。
5. monologue 字段请用第一人称中文写一段 2-4 句的直播间交易员实时独白，点评 QQQ 基准强弱、关键标的 5m 指标（MA/MACD/RSI）和仓位风控。`,
		cfg.LiveInitialCash, cfg.LiveMaxPositionPct)
}

func finiteOrZero(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*10000) / 10000
}
