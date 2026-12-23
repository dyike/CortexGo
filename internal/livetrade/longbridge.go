package livetrade

import (
	"context"
	"fmt"
	stdlog "log"
	"strings"
	"sync"
	"time"

	lbconfig "github.com/longbridge/openapi-go/config"
	lblog "github.com/longbridge/openapi-go/log"
	lbquote "github.com/longbridge/openapi-go/quote"
	"github.com/shopspring/decimal"

	"github.com/dyike/CortexGo/internal/config"
	"github.com/dyike/CortexGo/internal/market"
)

func init() {
	lblog.SetLogger(quietLBLogger{})
}

// quietLBLogger filters out Longbridge SDK's benign normal-close messages
// ("[INFO] close client" / "[ERR] close conn, err: close by client") while keeping real errors.
type quietLBLogger struct{}

func (quietLBLogger) SetLevel(string)                  {}
func (quietLBLogger) Debug(string)                     {}
func (quietLBLogger) Debugf(string, ...any)            {}
func (quietLBLogger) Info(string)                      {}
func (quietLBLogger) Infof(string, ...any)             {}
func (quietLBLogger) Warn(msg string)                  { stdlog.Printf("[Longbridge WARN] %s", msg) }
func (quietLBLogger) Warnf(f string, args ...any)      { stdlog.Printf("[Longbridge WARN] "+f, args...) }
func (quietLBLogger) Error(msg string)                 { logFilteredLBError(msg) }
func (quietLBLogger) Errorf(f string, args ...any)     { logFilteredLBError(fmt.Sprintf(f, args...)) }

func logFilteredLBError(msg string) {
	low := strings.ToLower(msg)
	if strings.Contains(low, "close by client") || strings.Contains(low, "close client") {
		return
	}
	stdlog.Printf("[Longbridge ERR] %s", msg)
}

type cachedBars struct {
	bars      []market.KLineBar
	fetchedAt time.Time
}

// LongbridgeFeed streams real-time quotes and depth from Longbridge OpenAPI
// with automatic reconnect, initial snapshot pull, and historical candlestick backfill.
type LongbridgeFeed struct {
	cfgMgr *config.Manager

	mu        sync.RWMutex
	qctx      *lbquote.QuoteContext
	symbols   []string // canonical symbols
	quotes    map[string]QuoteSnapshot
	barCache  map[string]cachedBars
	lotCache  sync.Map // canonical symbol -> int64 board lot size
	status    FeedStatus
	listeners []func(QuoteSnapshot)

	runMu  sync.Mutex
	cancel context.CancelFunc
}

// NewLongbridgeFeed constructs a Longbridge OpenAPI market data feed.
func NewLongbridgeFeed(cfgMgr *config.Manager) *LongbridgeFeed {
	return &LongbridgeFeed{
		cfgMgr:   cfgMgr,
		quotes:   make(map[string]QuoteSnapshot),
		barCache: make(map[string]cachedBars),
		status:   FeedStatus{Provider: "Longbridge OpenAPI"},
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
	f.runMu.Lock()
	if f.cancel != nil {
		f.cancel()
		f.cancel = nil
	}
	f.closeActiveConn()

	f.mu.Lock()
	f.symbols = dedupeCanonical(symbols)
	f.mu.Unlock()

	runCtx, cancel := context.WithCancel(ctx)
	f.cancel = cancel
	f.runMu.Unlock()

	if err := f.connectAndSubscribe(runCtx); err != nil {
		// Only start reconnect loop if this Start was not already cancelled/superseded.
		if runCtx.Err() == nil {
			go f.superviseLoop(runCtx)
		}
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
	f.closeActiveConn()
	f.runMu.Unlock()
}

func (f *LongbridgeFeed) closeActiveConn() {
	f.mu.Lock()
	old := f.qctx
	f.qctx = nil
	f.status.Connected = false
	f.status.Subscribed = 0
	f.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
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
	if err := subscribeWithFallback(ctx, qctx, lbSyms); err != nil {
		return err
	}
	f.loadLotSizes(ctx, qctx, lbSyms)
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
	// Longbridge SDK defaults ReadQueueSize to 16, which immediately overflows during
	// active US market hours (9+ symbols × Quote+Depth) and drops Subscribe RPC ACKs!
	lbCfg.ReadQueueSize = 2048
	lbCfg.WriteQueueSize = 256

	qctx, err := lbquote.NewFromCfg(lbCfg)
	if err != nil {
		f.setError(fmt.Errorf("连接长桥行情失败: %w", err))
		return err
	}

	qctx.OnQuote(func(ev *lbquote.PushQuote) { f.handlePushQuote(qctx, ev) })
	qctx.OnDepth(func(ev *lbquote.PushDepth) { f.handlePushDepth(qctx, ev) })

	f.mu.Lock()
	if ctx.Err() != nil {
		f.mu.Unlock()
		_ = qctx.Close()
		return ctx.Err()
	}
	old := f.qctx
	f.qctx = qctx
	syms := append([]string{}, f.symbols...)
	f.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}

	lbSyms := toLongbridgeList(syms)
	if len(lbSyms) > 0 {
		// Load board lot sizes (essential for HKEX whole-lot order validation)
		lotCtx, lotCancel := context.WithTimeout(ctx, 8*time.Second)
		f.loadLotSizes(lotCtx, qctx, lbSyms)
		lotCancel()

		// Pull REST snapshots BEFORE subscribing so PrevClose/Open/High/Low are populated
		// before the very first PushQuote (which omits PrevClose) arrives.
		pullCtx, pullCancel := context.WithTimeout(ctx, 10*time.Second)
		f.pullInitialSnapshots(pullCtx, qctx, lbSyms)
		pullCancel()

		if ctx.Err() != nil {
			return ctx.Err()
		}

		subCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err = subscribeWithFallback(subCtx, qctx, lbSyms)
		cancel()
		if err != nil {
			f.setError(fmt.Errorf("订阅长桥实时行情失败: %w", err))
			return err
		}
	}

	f.mu.Lock()
	if ctx.Err() != nil || f.qctx != qctx {
		f.mu.Unlock()
		return context.Canceled
	}
	f.status.Connected = true
	f.status.LastError = ""
	f.status.LastMessageAt = time.Now()
	f.status.Subscribed = len(lbSyms)
	f.mu.Unlock()
	return nil
}

// subscribeWithFallback subscribes to Quote+Depth first, gracefully falling back to
// Quote-only for Longbridge accounts without Level-2 depth permission.
// isFirstPush is false because pullInitialSnapshots already fetches full REST quotes
// (including PrevClose), avoiding a burst of push packets that competes with Subscribe ACKs.
func subscribeWithFallback(ctx context.Context, qctx *lbquote.QuoteContext, lbSyms []string) error {
	err := qctx.Subscribe(ctx, lbSyms, []lbquote.SubType{lbquote.SubTypeQuote, lbquote.SubTypeDepth}, false)
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return err
	}
	if fbErr := qctx.Subscribe(ctx, lbSyms, []lbquote.SubType{lbquote.SubTypeQuote}, false); fbErr == nil {
		return nil
	}
	return err
}

// LotSizeProvider is an optional feed capability returning the exchange board lot size
// (1 for US equities, e.g. 100/200/500 for HKEX equities/ETFs).
type LotSizeProvider interface {
	LotSize(ctx context.Context, symbol string) int64
}

func (f *LongbridgeFeed) loadLotSizes(ctx context.Context, qctx *lbquote.QuoteContext, lbSyms []string) {
	if qctx == nil || len(lbSyms) == 0 {
		return
	}
	infos, err := qctx.StaticInfo(ctx, lbSyms)
	if err != nil {
		return
	}
	for _, info := range infos {
		if info == nil || info.Symbol == "" {
			continue
		}
		canon := FromLongbridgeSymbol(info.Symbol)
		if info.LotSize > 0 {
			f.lotCache.Store(canon, int64(info.LotSize))
		}
		name := info.NameCn
		if name == "" {
			name = info.NameHk
		}
		if name == "" {
			name = info.NameEn
		}
		if name != "" {
			RegisterSymbolName(canon, name)
		}
	}
}

// LotSize returns the board lot size for symbol (cached from Longbridge StaticInfo).
func (f *LongbridgeFeed) LotSize(ctx context.Context, symbol string) int64 {
	canon, mkt := market.NormalizeSymbol(symbol)
	if mkt != market.MarketHK {
		return 1
	}
	if v, ok := f.lotCache.Load(canon); ok {
		if lot, ok2 := v.(int64); ok2 && lot > 0 {
			return lot
		}
	}
	f.mu.RLock()
	qctx := f.qctx
	f.mu.RUnlock()
	if qctx != nil {
		f.loadLotSizes(ctx, qctx, []string{ToLongbridgeSymbol(canon)})
		if v, ok := f.lotCache.Load(canon); ok {
			if lot, ok2 := v.(int64); ok2 && lot > 0 {
				return lot
			}
		}
	}
	return 100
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
		if f.qctx != qctx {
			f.mu.Unlock()
			return
		}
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

func (f *LongbridgeFeed) handlePushQuote(qctx *lbquote.QuoteContext, ev *lbquote.PushQuote) {
	if ev == nil {
		return
	}
	canon := FromLongbridgeSymbol(ev.Symbol)
	now := time.Now()

	f.mu.Lock()
	if f.qctx != qctx {
		f.mu.Unlock()
		return
	}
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
	f.status.LastMessageAt = now
	f.mu.Unlock()

	f.emit(snap)
}

func (f *LongbridgeFeed) handlePushDepth(qctx *lbquote.QuoteContext, ev *lbquote.PushDepth) {
	if ev == nil {
		return
	}
	canon := FromLongbridgeSymbol(ev.Symbol)
	now := time.Now()

	f.mu.Lock()
	if f.qctx != qctx {
		f.mu.Unlock()
		return
	}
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
// When the streaming feed is disconnected (e.g. reviewing archive charts while NYSE is closed),
// it uses a short-lived on-demand QuoteContext with a 5-minute in-memory cache and closes immediately.
func (f *LongbridgeFeed) Candlesticks(ctx context.Context, symbol string, period market.Period, count int) ([]market.KLineBar, error) {
	if count <= 0 {
		count = 120
	}
	canon, _ := market.NormalizeSymbol(symbol)
	cacheKey := fmt.Sprintf("%s:%s:%d", canon, period, count)

	f.mu.RLock()
	qctx := f.qctx
	cached, hasCache := f.barCache[cacheKey]
	f.mu.RUnlock()

	if qctx == nil {
		if hasCache && time.Since(cached.fetchedAt) < 5*time.Minute && len(cached.bars) > 0 {
			return append([]market.KLineBar{}, cached.bars...), nil
		}
		cfg := f.cfgMgr.Get()
		if !cfg.IsLongbridgeConfigured() {
			return nil, fmt.Errorf("长桥行情尚未连接")
		}
		lbCfg, err := lbconfig.New(lbconfig.WithConfigKey(
			cfg.LongbridgeAppKey,
			cfg.LongbridgeAppSecret,
			cfg.LongbridgeAccessToken,
		))
		if err != nil {
			return nil, err
		}
		lbCfg.QuoteTransport = "http"
		lbCfg.ReadQueueSize = 256
		lbCfg.SetLogger(quietLBLogger{})
		tmpCtx, err := lbquote.NewFromCfg(lbCfg)
		if err != nil {
			return nil, fmt.Errorf("临时拉取长桥 K 线失败: %w", err)
		}
		defer tmpCtx.Close()
		qctx = tmpCtx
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
	if len(bars) > 0 {
		f.mu.Lock()
		f.barCache[cacheKey] = cachedBars{bars: append([]market.KLineBar{}, bars...), fetchedAt: time.Now()}
		f.mu.Unlock()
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
