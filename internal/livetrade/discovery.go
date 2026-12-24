package livetrade

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/dyike/CortexGo/internal/market"
	"github.com/dyike/CortexGo/internal/storage"
)

// DefaultDiscoveryUniverse returns a curated high-liquidity US equity & macro/sector ETF pool
// spanning AI/Semis, high-beta growth, cyclicals, financials, energy, commodities, and hedges.
func DefaultDiscoveryUniverse() []string {
	return []string{
		// Mega-cap & AI / Semiconductors
		"usGOOGL", "usAVGO", "usMU", "usTSM", "usARM", "usMRVL", "usANET", "usVRT", "usORCL", "usNFLX",
		// Software, Cyber, High-Beta Momentum & Crypto/Fintech
		"usCRWD", "usPANW", "usUBER", "usSPOT", "usAPP", "usCOIN", "usMSTR", "usHOOD", "usRKLB", "usSMCI",
		// Healthcare, Financials, Energy & Industrials
		"usLLY", "usJPM", "usGS", "usXOM", "usCVX", "usGE", "usCAT",
		// Macro, Sector, Commodity & Defensive/Hedge ETFs
		"usSPY", "usIWM", "usSMH", "usXLE", "usXLF", "usGLD", "usSLV", "usTLT", "usIBIT", "usPSQ", "usSQQQ",
	}
}

// DiscoveredStock represents a ranked live US market opportunity outside (or inside) the current watchlist.
type DiscoveredStock struct {
	Symbol       string          `json:"symbol"`
	Name         string          `json:"name,omitempty"`
	Last         decimal.Decimal `json:"last"`
	PrevClose    decimal.Decimal `json:"prev_close"`
	ChangePct    float64         `json:"change_pct"`
	RelVsQQQ     float64         `json:"rel_vs_qqq"`
	TurnoverUSD  float64         `json:"turnover_usd"`
	RangePosPct  float64         `json:"range_pos_pct"`
	Score        float64         `json:"score"`
	Tag          string          `json:"tag"`
	Reason       string          `json:"reason"`
	InWatchlist  bool            `json:"in_watchlist"`
	ScannedAt    time.Time       `json:"scanned_at"`
}

// QuoteBatchProvider is an optional feed capability for batch-quoting arbitrary discovery symbols
// without subscribing to all of them over WebSocket.
type QuoteBatchProvider interface {
	FetchBatchQuotes(ctx context.Context, symbols []string) ([]QuoteSnapshot, error)
}

// DefaultHKDiscoveryUniverse returns a high-liquidity HKEX blue-chip, tech, finance, energy & ETF pool.
func DefaultHKDiscoveryUniverse() []string {
	return []string{
		"hk00700", "hk09988", "hk03690", "hk01810", "hk09618", "hk09888", "hk01024", "hk09999",
		"hk01211", "hk02015", "hk09866", "hk00981", "hk01347", "hk00992", "hk00285",
		"hk02318", "hk01299", "hk00388", "hk00939", "hk01398", "hk00941", "hk00883", "hk00857", "hk01088",
		"hk02800", "hk03033", "hk03067", "hk07226", "hk07552", "hk07500", "hk07200",
	}
}

// DiscoverOpportunities scans a broad liquid US or HK equity/ETF universe using Longbridge batch quotes
// (falling back to free marketSvc if Longbridge is disconnected) and ranks top intraday setups.
func (e *Engine) DiscoverOpportunities(ctx context.Context, limit int) ([]DiscoveredStock, error) {
	if limit <= 0 {
		limit = 8
	}
	cfg := e.cfgMgr.Get()
	activeMkt := e.activeMarket(e.now())
	activeWatch := cfg.WatchlistFor(activeMkt)
	watchSet := make(map[string]bool, len(activeWatch))
	for _, s := range activeWatch {
		c, _ := market.NormalizeSymbol(s)
		watchSet[c] = true
	}

	benchSym, _ := market.NormalizeSymbol(cfg.BenchmarkFor(activeMkt))
	var universe []string
	if strings.EqualFold(activeMkt, "hk") {
		if benchSym == "" {
			benchSym = "hk02800"
		}
		universe = append([]string{benchSym}, DefaultHKDiscoveryUniverse()...)
	} else {
		if benchSym == "" {
			benchSym = "usQQQ"
		}
		universe = append([]string{benchSym}, DefaultDiscoveryUniverse()...)
	}
	universe = dedupeCanonical(universe)

	var quotes []QuoteSnapshot
	if bp, ok := e.feed.(QuoteBatchProvider); ok && e.feed != nil && e.feed.Status().Connected {
		qList, err := bp.FetchBatchQuotes(ctx, universe)
		if err == nil && len(qList) > 0 {
			quotes = qList
		}
	}
	if len(quotes) == 0 && e.marketSvc != nil {
		if mqs, err := e.marketSvc.Quotes(ctx, universe); err == nil {
			now := e.now()
			for _, mq := range mqs {
				if mq.Price <= 0 {
					continue
				}
				canon, _ := market.NormalizeSymbol(mq.Symbol)
				if mq.Name != "" {
					RegisterSymbolName(canon, mq.Name)
				}
				quotes = append(quotes, QuoteSnapshot{
					Symbol:     canon,
					Last:       decimal.NewFromFloat(mq.Price),
					PrevClose:  decimal.NewFromFloat(mq.PrevClose),
					Open:       decimal.NewFromFloat(mq.Open),
					High:       decimal.NewFromFloat(mq.High),
					Low:        decimal.NewFromFloat(mq.Low),
					Volume:     int64(mq.Volume),
					Turnover:   decimal.NewFromFloat(mq.Amount),
					QuoteTime:  now,
					ReceivedAt: now,
				})
			}
		}
	}
	if len(quotes) == 0 {
		return nil, fmt.Errorf("未获取到扫描行情，请先连接长桥或检查网络")
	}

	// Determine benchmark intraday change for relative strength calculation
	benchLabel := market.DisplayCode(benchSym)
	if benchLabel == "" {
		benchLabel = "QQQ"
	}
	qqqChg := 0.0
	for _, q := range quotes {
		if q.Symbol == benchSym && q.Last.IsPositive() {
			qqqChg = q.ChangePct()
			break
		}
	}
	if qqqChg == 0 && e.feed != nil {
		if bq, ok := e.feed.Snapshot(benchSym); ok && bq.Last.IsPositive() {
			qqqChg = bq.ChangePct()
		}
	}

	now := e.now()
	candidates := make([]DiscoveredStock, 0, len(quotes))
	for _, q := range quotes {
		if q.Symbol == benchSym || !q.Last.IsPositive() || !q.PrevClose.IsPositive() {
			continue
		}
		chg := q.ChangePct()
		rel := chg - qqqChg
		turnF, _ := q.Turnover.Float64()
		lastF, _ := q.Last.Float64()
		if turnF <= 0 && q.Volume > 0 {
			turnF = float64(q.Volume) * lastF
		}
		// Require meaningful liquidity (> $5M intraday turnover when volume is reported)
		if turnF > 0 && turnF < 5e6 {
			continue
		}

		highF, _ := q.High.Float64()
		lowF, _ := q.Low.Float64()
		rangePos := 50.0
		if highF > lowF {
			rangePos = clampScore((lastF - lowF) / (highF - lowF) * 100)
		}

		code := market.DisplayCode(q.Symbol)
		isHedge := code == "PSQ" || code == "SQQQ" || code == "GLD" || code == "SLV" || code == "TLT" ||
			code == "07552.HK" || code == "07500.HK"

		// Senior-trader multi-factor scoring:
		// Favor strong relative strength vs QQQ, holding near intraday highs (rangePos > 65%),
		// strong dollar liquidity, and avoid chasing parabolic >15% blow-off tops.
		score := 50.0
		score += math.Min(rel*5.5, 28)
		if chg > 0 && chg <= 12 {
			score += chg * 2.0
		} else if chg > 12 {
			score += 24 - (chg-12)*1.5 // penalize extreme parabolic chase
		}
		if rangePos >= 70 {
			score += 10
		} else if rangePos <= 25 {
			score -= 8
		}
		if turnF >= 5e8 {
			score += 6
		} else if turnF >= 1e8 {
			score += 3
		}

		tag := "强势领涨"
		reason := fmt.Sprintf("跑赢 %s %+.2f%% · 日内位置 %.0f%%", benchLabel, rel, rangePos)
		switch {
		case isHedge && chg > 0.3 && qqqChg < -0.3:
			tag = "逆势对冲"
			reason = fmt.Sprintf("大盘走弱(%s %+.2f%%)时逆势走强 %+.2f%%", benchLabel, qqqChg, chg)
		case chg > 0 && qqqChg < -0.5 && rel >= 1.5:
			tag = "逆势抗跌"
			reason = fmt.Sprintf("弱市逆涨 %+.2f%%，跑赢 %s %+.2f%%", chg, benchLabel, rel)
		case chg >= 2.0 && rangePos >= 75:
			tag = "高位突破"
			reason = fmt.Sprintf("放量贴近日高(%.0f%%)，强于 %s %+.2f%%", rangePos, benchLabel, rel)
		case chg <= -4.0 && rangePos >= 45:
			tag = "超跌修复"
			score = math.Max(score, 56+rangePos*0.15)
			reason = fmt.Sprintf("深跌 %+.2f%% 后自低点回升至区间 %.0f%%", chg, rangePos)
		case rel < 0:
			tag = "弱势观察"
		}

		candidates = append(candidates, DiscoveredStock{
			Symbol:      q.Symbol,
			Name:        LookupSymbolName(q.Symbol),
			Last:        q.Last,
			PrevClose:   q.PrevClose,
			ChangePct:   finiteOrZero(chg),
			RelVsQQQ:    finiteOrZero(rel),
			TurnoverUSD: turnF,
			RangePosPct: finiteOrZero(rangePos),
			Score:       finiteOrZero(clampScore(score)),
			Tag:         tag,
			Reason:      reason,
			InWatchlist: watchSet[q.Symbol],
			ScannedAt:   now,
		})
	}

	sort.SliceStable(candidates, func(i, j int) bool {
		// Slightly prefer symbols not yet in watchlist when scores are very close
		si, sj := candidates[i].Score, candidates[j].Score
		if math.Abs(si-sj) < 0.5 && candidates[i].InWatchlist != candidates[j].InWatchlist {
			return !candidates[i].InWatchlist
		}
		return si > sj
	})

	if len(candidates) > limit {
		candidates = candidates[:limit]
	}

	e.mu.Lock()
	if e.discoveriesByMkt == nil {
		e.discoveriesByMkt = make(map[string][]DiscoveredStock)
	}
	e.discoveriesByMkt[activeMkt] = append([]DiscoveredStock{}, candidates...)
	e.mu.Unlock()
	e.notify()
	return candidates, nil
}

// FetchBatchQuotes queries Longbridge REST Quote() for arbitrary symbols without adding WebSocket subscriptions.
func (f *LongbridgeFeed) FetchBatchQuotes(ctx context.Context, symbols []string) ([]QuoteSnapshot, error) {
	f.mu.RLock()
	qctx := f.qctx
	f.mu.RUnlock()
	if qctx == nil {
		return nil, fmt.Errorf("长桥行情尚未连接")
	}
	lbSyms := toLongbridgeList(dedupeCanonical(symbols))
	if len(lbSyms) == 0 {
		return nil, nil
	}
	secQuotes, err := qctx.Quote(ctx, lbSyms)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	out := make([]QuoteSnapshot, 0, len(secQuotes))
	for _, sq := range secQuotes {
		if sq == nil {
			continue
		}
		canon := FromLongbridgeSymbol(sq.Symbol)
		snap := QuoteSnapshot{
			Symbol:     canon,
			Volume:     sq.Volume,
			QuoteTime:  now,
			ReceivedAt: now,
		}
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
		if sq.Turnover != nil {
			snap.Turnover = *sq.Turnover
		}
		if sq.Timestamp > 0 {
			snap.QuoteTime = time.Unix(sq.Timestamp, 0)
		}
		out = append(out, snap)
	}
	return out, nil
}

// ExecuteManualOrder allows the trader to manually execute a simulated/broker BUY or SELL order
// during regular hours through the same atomic Matcher/Broker & SQLite audit trail as AI decisions.
func (e *Engine) ExecuteManualOrder(side, symbol string, notionalUSD float64, reason string) (storage.LiveTrade, error) {
	now := e.now()
	cfg := e.cfgMgr.Get()
	activeMkt := e.activeMarket(now)
	open, _ := sessionAtForMarket(activeMkt, now)
	if now.Before(open) {
		return storage.LiveTrade{}, ErrMarketClosed
	}
	side = strings.ToUpper(strings.TrimSpace(side))
	if side != "BUY" && side != "SELL" {
		return storage.LiveTrade{}, fmt.Errorf("不支持的方向: %s", side)
	}
	canon, mkt := market.NormalizeSymbol(symbol)
	if canon == "" || (mkt != market.MarketUS && mkt != market.MarketHK) {
		return storage.LiveTrade{}, fmt.Errorf("无效美股/港股代码: %s", symbol)
	}
	if notionalUSD <= 0 {
		return storage.LiveTrade{}, fmt.Errorf("下单金额必须大于 0")
	}

	// Ensure bought symbol is in watchlist & subscribed so we can track it live
	if side == "BUY" {
		_ = e.AddWatchSymbol(canon)
	}

	snap := e.SnapshotState()
	q := snap.Quotes[canon]
	if e.feed != nil {
		if fresh, ok := e.feed.Snapshot(canon); ok {
			q = fresh
		}
	}
	// If newly added and quote hasn't arrived yet, pull one REST quote immediately
	if !q.Last.IsPositive() {
		if bp, ok := e.feed.(QuoteBatchProvider); ok && e.feed != nil && e.feed.Status().Connected {
			qCtx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
			if list, err := bp.FetchBatchQuotes(qCtx, []string{canon}); err == nil && len(list) > 0 {
				q = list[0]
			}
			cancel()
		}
	}

	if strings.TrimSpace(reason) == "" {
		if side == "BUY" {
			reason = fmt.Sprintf("手动模拟买入 %s ($%.2f)", market.DisplayCode(canon), notionalUSD)
		} else {
			reason = fmt.Sprintf("手动模拟卖出 %s ($%.2f)", market.DisplayCode(canon), notionalUSD)
		}
	}

	notional := decimal.NewFromFloat(notionalUSD).Round(6)
	manualSnap, _ := json.Marshal(map[string]any{
		"timestamp":       now.Format(time.RFC3339),
		"source":          "manual_order",
		"symbol":          market.DisplayCode(canon),
		"last":            q.Last.StringFixed(4),
		"bid1":            q.Bid1.StringFixed(4),
		"ask1":            q.Ask1.StringFixed(4),
		"account_cash":    snap.Cash.StringFixed(2),
		"total_equity":    snap.TotalEquity.StringFixed(2),
		"execution_mode":  snap.ExecutionMode,
	})
	decRow := storage.LiveDecision{
		AccountID:    snap.Account.ID,
		BarTime:      now.Format("2006-01-02 15:04"),
		Model:        "manual",
		Action:       side,
		Symbol:       canon,
		NotionalUSD:  notional.StringFixed(6),
		Confidence:   1.0,
		Reason:       reason,
		Monologue:    reason,
		SnapshotJSON: string(manualSnap),
		Status:       "pending",
		CreatedAt:    now,
	}
	decID, err := e.db.InsertLiveDecision(decRow)
	if err != nil {
		return storage.LiveTrade{}, err
	}

	activePool := cfg.WatchlistFor(activeMkt)
	allowed := make(map[string]bool, len(activePool)+1)
	for _, s := range activePool {
		c, _ := market.NormalizeSymbol(s)
		allowed[c] = true
	}
	allowed[canon] = true

	mcfg := MatchConfig{
		MaxStaleAge:         time.Duration(cfg.LiveStaleSeconds) * time.Second,
		SlippageBps:         decimal.NewFromFloat(cfg.LiveSlippageBps),
		FeeRate:             decimal.NewFromFloat(cfg.LiveFeeRate),
		MinNotionalUSD:      decimal.NewFromInt(1),
		MaxPositionPct:      decimal.NewFromFloat(EffectiveMaxPositionPct(cfg, activeMkt)),
		MaxSpreadPct:        decimal.NewFromFloat(defaultMaxSpreadPct),
		MaxDailyDrawdownPct: decimal.NewFromFloat(defaultMaxDailyDrawdownPct),
	}
	tr, fillErr := e.executeOrder(context.Background(), FillRequest{
		AccountID:        snap.Account.ID,
		DecisionID:       decID,
		Side:             side,
		Symbol:           canon,
		NotionalUSD:      notional,
		Quote:            q,
		TotalEquity:      snap.TotalEquity,
		DailyDrawdownPct: snap.DailyDrawdownPct,
		AllowedPool:      allowed,
		Now:              now,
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
