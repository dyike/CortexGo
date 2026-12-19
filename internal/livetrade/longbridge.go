package livetrade

import (
	"context"
	"fmt"
	"sync"
	"time"

	lbconfig "github.com/longbridge/openapi-go/config"
	lbquote "github.com/longbridge/openapi-go/quote"
	"github.com/shopspring/decimal"

	"github.com/dyike/CortexGo/internal/config"
	"github.com/dyike/CortexGo/internal/market"
)

// LongbridgeFeed streams real-time quotes and depth from Longbridge OpenAPI
// with automatic reconnect, initial snapshot pull, and historical candlestick backfill.
type LongbridgeFeed struct {
	cfgMgr *config.Manager

	mu        sync.RWMutex
	qctx      *lbquote.QuoteContext
	symbols   []string // canonical symbols
	quotes    map[string]QuoteSnapshot
	status    FeedStatus
	listeners []func(QuoteSnapshot)

	runMu  sync.Mutex
	cancel context.CancelFunc
}

// NewLongbridgeFeed constructs a Longbridge OpenAPI market data feed.
func NewLongbridgeFeed(cfgMgr *config.Manager) *LongbridgeFeed {
	return &LongbridgeFeed{
		cfgMgr: cfgMgr,
		quotes: make(map[string]QuoteSnapshot),
		status: FeedStatus{Provider: "Longbridge OpenAPI"},
	}
}

// OnUpdate registers a callback invoked whenever a quote or depth update arrives.
func (f *LongbridgeFeed) OnUpdate(fn func(QuoteSnapshot)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listeners = append(f.listeners, fn)
}

func (f *LongbridgeFeed) emit(q QuoteSnapshot) {
	f.mu.RLock()
	ls := append([]func(QuoteSnapshot){}, f.listeners...)
	f.mu.RUnlock()
	for _, fn := range ls {
		fn(q)
	}
}

// Status returns the current Longbridge connection status.
func (f *LongbridgeFeed) Status() FeedStatus {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.status
}

// Snapshot returns the latest quote for a canonical symbol.
func (f *LongbridgeFeed) Snapshot(symbol string) (QuoteSnapshot, bool) {
	canon, _ := market.NormalizeSymbol(symbol)
	f.mu.RLock()
	defer f.mu.RUnlock()
	q, ok := f.quotes[canon]
	return q, ok
}

// AllSnapshots returns a copy of all cached quotes.
func (f *LongbridgeFeed) AllSnapshots() map[string]QuoteSnapshot {
	f.mu.RLock()
	defer f.mu.RUnlock()
	out := make(map[string]QuoteSnapshot, len(f.quotes))
	for k, v := range f.quotes {
		out[k] = v
	}
	return out
}

// Start connects to Longbridge OpenAPI and starts the reconnect supervisor loop.
func (f *LongbridgeFeed) Start(ctx context.Context, symbols []string) error {
	f.Stop()

	f.mu.Lock()
	f.symbols = dedupeCanonical(symbols)
	f.mu.Unlock()

	runCtx, cancel := context.WithCancel(ctx)
	f.runMu.Lock()
	f.cancel = cancel
	f.runMu.Unlock()

	if err := f.connectAndSubscribe(runCtx); err != nil {
		// Start background reconnect loop even if initial connect fails
		go f.superviseLoop(runCtx)
		return err
	}
	go f.superviseLoop(runCtx)
	return nil
}

// Stop closes the Longbridge connection and stops background reconnection.
func (f *LongbridgeFeed) Stop() {
	f.runMu.Lock()
	if f.cancel != nil {
		f.cancel()
		f.cancel = nil
	}
	f.runMu.Unlock()

	f.mu.Lock()
	if f.qctx != nil {
		_ = f.qctx.Close()
		f.qctx = nil
	}
	f.status.Connected = false
	f.status.Subscribed = 0
	f.mu.Unlock()
}

// UpdateSymbols updates the subscribed watchlist symbols on a live connection.
func (f *LongbridgeFeed) UpdateSymbols(ctx context.Context, symbols []string) error {
	next := dedupeCanonical(symbols)
	f.mu.Lock()
	f.symbols = next
	qctx := f.qctx
	f.mu.Unlock()

	if qctx == nil {
		return nil
	}
	lbSyms := toLongbridgeList(next)
	if len(lbSyms) == 0 {
		return nil
	}
	if err := qctx.Subscribe(ctx, lbSyms, []lbquote.SubType{lbquote.SubTypeQuote, lbquote.SubTypeDepth}, true); err != nil {
		return err
	}
	f.pullInitialSnapshots(ctx, qctx, lbSyms)
	f.mu.Lock()
	f.status.Subscribed = len(lbSyms)
	f.mu.Unlock()
	return nil
}

func (f *LongbridgeFeed) superviseLoop(ctx context.Context) {
	backoff := 3 * time.Second
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			f.mu.RLock()
			connected := f.status.Connected
			qctx := f.qctx
			syms := append([]string{}, f.symbols...)
			f.mu.RUnlock()

			if !connected || qctx == nil {
				if err := f.connectAndSubscribe(ctx); err != nil {
					select {
					case <-ctx.Done():
						return
					case <-time.After(backoff):
						if backoff < 30*time.Second {
							backoff *= 2
						}
					}
					continue
				}
				backoff = 3 * time.Second
				continue
			}

			// Periodic REST quote heartbeat to keep quotes fresh during quiet periods / extended hours
			if len(syms) > 0 {
				pullCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
				f.pullInitialSnapshots(pullCtx, qctx, toLongbridgeList(syms))
				cancel()
			}
		}
	}
}

func (f *LongbridgeFeed) connectAndSubscribe(ctx context.Context) error {
	cfg := f.cfgMgr.Get()
	if !cfg.IsLongbridgeConfigured() {
		err := fmt.Errorf("未配置长桥 OpenAPI 凭证（请设置 LONGPORT_APP_KEY / APP_SECRET / ACCESS_TOKEN 或在偏好设置中填写）")
		f.setError(err)
		return err
	}

	lbCfg, err := lbconfig.New(lbconfig.WithConfigKey(
		cfg.LongbridgeAppKey,
		cfg.LongbridgeAppSecret,
		cfg.LongbridgeAccessToken,
	))
	if err != nil {
		f.setError(fmt.Errorf("初始化长桥配置失败: %w", err))
		return err
	}

	qctx, err := lbquote.NewFromCfg(lbCfg)
	if err != nil {
		f.setError(fmt.Errorf("连接长桥行情失败: %w", err))
		return err
	}

	qctx.OnQuote(f.handlePushQuote)
	qctx.OnDepth(f.handlePushDepth)

	f.mu.Lock()
	if f.qctx != nil {
		_ = f.qctx.Close()
	}
	f.qctx = qctx
	syms := append([]string{}, f.symbols...)
	f.mu.Unlock()

	lbSyms := toLongbridgeList(syms)
	if len(lbSyms) > 0 {
		subCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err = qctx.Subscribe(subCtx, lbSyms, []lbquote.SubType{lbquote.SubTypeQuote, lbquote.SubTypeDepth}, true)
		cancel()
		if err != nil {
			f.setError(fmt.Errorf("订阅长桥实时行情失败: %w", err))
			return err
		}
		pullCtx, pullCancel := context.WithTimeout(ctx, 10*time.Second)
		f.pullInitialSnapshots(pullCtx, qctx, lbSyms)
		pullCancel()
	}

	f.mu.Lock()
	f.status.Connected = true
	f.status.LastError = ""
	f.status.LastMessageAt = time.Now()
	f.status.Subscribed = len(lbSyms)
	f.mu.Unlock()
	return nil
}

func (f *LongbridgeFeed) pullInitialSnapshots(ctx context.Context, qctx *lbquote.QuoteContext, lbSyms []string) {
	if len(lbSyms) == 0 {
		return
	}
	secQuotes, err := qctx.Quote(ctx, lbSyms)
	if err != nil {
		f.setError(fmt.Errorf("拉取长桥快照失败: %w", err))
		return
	}
	now := time.Now()
	for _, sq := range secQuotes {
		if sq == nil {
			continue
		}
		canon := FromLongbridgeSymbol(sq.Symbol)
		f.mu.Lock()
		snap := f.quotes[canon]
		snap.Symbol = canon
		if sq.LastDone != nil && sq.LastDone.IsPositive() {
			snap.Last = *sq.LastDone
		}
		if sq.PrevClose != nil && sq.PrevClose.IsPositive() {
			snap.PrevClose = *sq.PrevClose
		}
		if sq.Open != nil && sq.Open.IsPositive() {
			snap.Open = *sq.Open
		}
		if sq.High != nil && sq.High.IsPositive() {
			snap.High = *sq.High
		}
		if sq.Low != nil && sq.Low.IsPositive() {
			snap.Low = *sq.Low
		}
		snap.Volume = sq.Volume
		if sq.Turnover != nil {
			snap.Turnover = *sq.Turnover
		}
		if sq.Timestamp > 0 {
			snap.QuoteTime = time.Unix(sq.Timestamp, 0)
		} else {
			snap.QuoteTime = now
		}
		snap.ReceivedAt = now
		if snap.TradeSession == "" {
			snap.TradeSession = "normal"
		}
		f.quotes[canon] = snap
		f.status.LastMessageAt = now
		f.status.LastError = ""
		f.mu.Unlock()
		f.emit(snap)
	}
}

func (f *LongbridgeFeed) handlePushQuote(ev *lbquote.PushQuote) {
	if ev == nil {
		return
	}
	canon := FromLongbridgeSymbol(ev.Symbol)
	now := time.Now()

	f.mu.Lock()
	snap := f.quotes[canon]
	snap.Symbol = canon
	if ev.LastDone != nil && ev.LastDone.IsPositive() {
		snap.Last = *ev.LastDone
	}
	if ev.Open != nil && ev.Open.IsPositive() {
		snap.Open = *ev.Open
	}
	if ev.High != nil && ev.High.IsPositive() {
		snap.High = *ev.High
	}
	if ev.Low != nil && ev.Low.IsPositive() {
		snap.Low = *ev.Low
	}
	snap.Volume = ev.Volume
	if ev.Turnover != nil {
		snap.Turnover = *ev.Turnover
	}
	if ev.Timestamp > 0 {
		snap.QuoteTime = time.Unix(ev.Timestamp, 0)
	} else {
		snap.QuoteTime = now
	}
	snap.ReceivedAt = now
	snap.TradeSession = fmt.Sprintf("%v", ev.TradeSession)
	f.quotes[canon] = snap
	f.status.Connected = true
	f.status.LastMessageAt = now
	f.mu.Unlock()

	f.emit(snap)
}

func (f *LongbridgeFeed) handlePushDepth(ev *lbquote.PushDepth) {
	if ev == nil {
		return
	}
	canon := FromLongbridgeSymbol(ev.Symbol)
	now := time.Now()

	f.mu.Lock()
	snap := f.quotes[canon]
	snap.Symbol = canon
	if len(ev.Bid) > 0 && ev.Bid[0] != nil && ev.Bid[0].Price != nil && ev.Bid[0].Price.IsPositive() {
		snap.Bid1 = *ev.Bid[0].Price
	}
	if len(ev.Ask) > 0 && ev.Ask[0] != nil && ev.Ask[0].Price != nil && ev.Ask[0].Price.IsPositive() {
		snap.Ask1 = *ev.Ask[0].Price
	}
	snap.ReceivedAt = now
	f.quotes[canon] = snap
	f.status.LastMessageAt = now
	f.mu.Unlock()

	f.emit(snap)
}

// Candlesticks fetches historical OHLCV bars from Longbridge OpenAPI.
func (f *LongbridgeFeed) Candlesticks(ctx context.Context, symbol string, period market.Period, count int) ([]market.KLineBar, error) {
	f.mu.RLock()
	qctx := f.qctx
	f.mu.RUnlock()

	if qctx == nil {
		return nil, fmt.Errorf("长桥行情尚未连接")
	}
	if count <= 0 {
		count = 120
	}
	lbSym := ToLongbridgeSymbol(symbol)
	lbPeriod := mapPeriodToLongbridge(period)

	sticks, err := qctx.Candlesticks(ctx, lbSym, lbPeriod, int32(count), lbquote.AdjustTypeForward)
	if err != nil {
		return nil, fmt.Errorf("获取长桥 K 线失败 (%s): %w", lbSym, err)
	}

	bars := make([]market.KLineBar, 0, len(sticks))
	var prevClose float64
	timeFmt := "2006-01-02 15:04"
	if period == market.PeriodDay || period == market.PeriodWeek || period == market.PeriodMonth {
		timeFmt = "2006-01-02"
	}
	for _, st := range sticks {
		if st == nil {
			continue
		}
		o := decFloat(st.Open)
		h := decFloat(st.High)
		l := decFloat(st.Low)
		c := decFloat(st.Close)
		amt := decFloat(st.Turnover)
		chgPct := 0.0
		if prevClose > 0 {
			chgPct = (c - prevClose) / prevClose * 100
		}
		prevClose = c
		bars = append(bars, market.KLineBar{
			Time:      time.Unix(st.Timestamp, 0).Format(timeFmt),
			Open:      o,
			High:      h,
			Low:       l,
			Close:     c,
			Volume:    float64(st.Volume),
			Amount:    amt,
			ChangePct: chgPct,
		})
	}
	return bars, nil
}

func (f *LongbridgeFeed) setError(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status.Connected = false
	if err != nil {
		f.status.LastError = err.Error()
	}
}

func decFloat(d *decimal.Decimal) float64 {
	if d == nil {
		return 0
	}
	v, _ := d.Float64()
	return v
}

func mapPeriodToLongbridge(p market.Period) lbquote.Period {
	switch p {
	case market.Period5m:
		return lbquote.PeriodFiveMinute
	case market.Period15m:
		return lbquote.PeriodFifteenMinute
	case market.Period60m:
		return lbquote.PeriodSixtyMinute
	case market.PeriodWeek:
		return lbquote.PeriodWeek
	case market.PeriodMonth:
		return lbquote.PeriodMonth
	case market.PeriodDay:
		return lbquote.PeriodDay
	default:
		return lbquote.PeriodFiveMinute
	}
}

func dedupeCanonical(syms []string) []string {
	seen := make(map[string]struct{}, len(syms))
	out := make([]string, 0, len(syms))
	for _, s := range syms {
		canon, _ := market.NormalizeSymbol(s)
		if canon == "" {
			continue
		}
		if _, ok := seen[canon]; ok {
			continue
		}
		seen[canon] = struct{}{}
		out = append(out, canon)
	}
	return out
}

func toLongbridgeList(canonSyms []string) []string {
	out := make([]string, 0, len(canonSyms))
	for _, s := range canonSyms {
		out = append(out, ToLongbridgeSymbol(s))
	}
	return out
}
