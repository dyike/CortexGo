package livetrade

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/dyike/CortexGo/internal/config"
	"github.com/dyike/CortexGo/internal/market"
	"github.com/dyike/CortexGo/internal/storage"
)

type mockFeed struct {
	quotes map[string]QuoteSnapshot
	bars   map[string][]market.KLineBar
	status FeedStatus
	onBars func()
}

func (m *mockFeed) Start(ctx context.Context, symbols []string) error {
	m.status.Connected = true
	return nil
}
func (m *mockFeed) UpdateSymbols(ctx context.Context, symbols []string) error { return nil }
func (m *mockFeed) Stop()                                                     { m.status.Connected = false }
func (m *mockFeed) OnUpdate(fn func(QuoteSnapshot))                           {}
func (m *mockFeed) Status() FeedStatus                                        { return m.status }
func (m *mockFeed) Snapshot(symbol string) (QuoteSnapshot, bool) {
	c, _ := market.NormalizeSymbol(symbol)
	q, ok := m.quotes[c]
	return q, ok
}
func (m *mockFeed) AllSnapshots() map[string]QuoteSnapshot {
	out := make(map[string]QuoteSnapshot, len(m.quotes))
	for k, v := range m.quotes {
		out[k] = v
	}
	return out
}
func (m *mockFeed) Candlesticks(ctx context.Context, symbol string, period market.Period, count int) ([]market.KLineBar, error) {
	if m.onBars != nil {
		m.onBars()
	}
	c, _ := market.NormalizeSymbol(symbol)
	return m.bars[c], nil
}

func (m *mockFeed) FetchBatchQuotes(ctx context.Context, symbols []string) ([]QuoteSnapshot, error) {
	out := make([]QuoteSnapshot, 0, len(symbols))
	for _, s := range symbols {
		c, _ := market.NormalizeSymbol(s)
		if q, ok := m.quotes[c]; ok {
			out = append(out, q)
		}
	}
	return out, nil
}

type mockAI struct {
	dec AIDecision
}

func (m *mockAI) Decide(ctx context.Context, systemPrompt, userPrompt string, onDelta func(string)) (DecisionResult, error) {
	rawBytes, _ := json.Marshal(m.dec)
	raw := string(rawBytes)
	if onDelta != nil {
		// Stream in two chunks to test live delta delivery
		mid := len(raw) / 2
		onDelta(raw[:mid])
		onDelta(raw[mid:])
	}
	return DecisionResult{
		Decision:     m.dec,
		RawJSON:      raw,
		Model:        "gpt-4.1-mini-test",
		InputTokens:  420,
		OutputTokens: 115,
	}, nil
}

func TestLongbridgeSymbolMapping(t *testing.T) {
	if got := ToLongbridgeSymbol("usNVDA"); got != "NVDA.US" {
		t.Fatalf("expected NVDA.US, got %s", got)
	}
	if got := ToLongbridgeSymbol("hk00700"); got != "700.HK" {
		t.Fatalf("expected 700.HK, got %s", got)
	}
	if got := FromLongbridgeSymbol("AAPL.US"); got != "usAAPL" {
		t.Fatalf("expected usAAPL, got %s", got)
	}
	if got := FromLongbridgeSymbol("700.HK"); got != "hk00700" {
		t.Fatalf("expected hk00700, got %s", got)
	}
}

func TestParseOpenAIResponsesSSE(t *testing.T) {
	sse := strings.Join([]string{
		`event: response.created`,
		`data: {"type":"response.created","response":{"id":"resp_1","status":"in_progress"}}`,
		``,
		`event: response.output_text.delta`,
		`data: {"type":"response.output_text.delta","delta":"{\"action\":\"BUY\",\"symbol\":\"NVDA\","}`,
		``,
		`event: response.output_text.delta`,
		`data: {"type":"response.output_text.delta","delta":"\"notional_usd\":25,\"confidence\":0.82,\"reason\":\"突破均线\",\"monologue\":\"我看好英伟达5m放量突破\"}"}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":310,"output_tokens":64}}}`,
		``,
	}, "\n")

	var streamed strings.Builder
	res, err := parseSSEResponse(strings.NewReader(sse), "gpt-4.1-mini", func(d string) {
		streamed.WriteString(d)
	})
	if err != nil {
		t.Fatalf("parseSSEResponse failed: %v", err)
	}
	if res.Decision.Action != "BUY" || res.Decision.Symbol != "NVDA" || res.Decision.NotionalUSD != 25 {
		t.Fatalf("unexpected decision: %+v", res.Decision)
	}
	if res.InputTokens != 310 || res.OutputTokens != 64 {
		t.Fatalf("unexpected usage: in=%d out=%d", res.InputTokens, res.OutputTokens)
	}
	if streamed.Len() == 0 {
		t.Fatalf("expected streamed deltas")
	}

	// Verify markdown-fenced JSON (```json ... ```) is parsed cleanly without errors
	fencedSSE := strings.Join([]string{
		`event: response.output_text.done`,
		`data: {"type":"response.output_text.done","text":"` + "```json\\n" + `{\"action\":\"HOLD\",\"symbol\":\"\",\"notional_usd\":0,\"confidence\":0.7,\"reason\":\"观望\",\"monologue\":\"测试\"}\n` + "```" + `"}`,
		``,
	}, "\n")
	res2, err := parseSSEResponse(strings.NewReader(fencedSSE), "deepseek-flash", nil)
	if err != nil || res2.Decision.Action != "HOLD" {
		t.Fatalf("expected fenced JSON to parse cleanly, got res=%+v err=%v", res2, err)
	}
}

func TestMatcherStaleAndRiskGuards(t *testing.T) {
	db, err := storage.Open(":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()

	acc, err := db.GetOrCreateLiveAccount(storage.DefaultLiveAccountName, "100.000000", "usQQQ")
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	decID, err := db.InsertLiveDecision(storage.LiveDecision{
		AccountID: acc.ID,
		Action:    "BUY",
		Symbol:    "usNVDA",
		Status:    "pending",
	})
	if err != nil {
		t.Fatalf("insert decision: %v", err)
	}

	now := time.Now()
	matcher := NewMatcher(db, DefaultMatchConfig())
	pool := map[string]bool{"usNVDA": true}

	// 1. Stale quote must be rejected
	_, err = matcher.Execute(FillRequest{
		AccountID:   acc.ID,
		DecisionID:  decID,
		Side:        "BUY",
		Symbol:      "usNVDA",
		NotionalUSD: decimal.NewFromInt(20),
		Quote: QuoteSnapshot{
			Symbol:     "usNVDA",
			Last:       decimal.NewFromInt(130),
			Ask1:       decimal.NewFromFloat(130.05),
			ReceivedAt: now.Add(-60 * time.Second),
		},
		TotalEquity: decimal.NewFromInt(100),
		AllowedPool: pool,
		Now:         now,
	})
	if err == nil || !strings.Contains(err.Error(), "行情已过期") {
		t.Fatalf("expected stale quote rejection, got: %v", err)
	}

	// 2. Over max position concentration (35%) must be rejected
	_, err = matcher.Execute(FillRequest{
		AccountID:   acc.ID,
		DecisionID:  decID,
		Side:        "BUY",
		Symbol:      "usNVDA",
		NotionalUSD: decimal.NewFromInt(50),
		Quote: QuoteSnapshot{
			Symbol:     "usNVDA",
			Last:       decimal.NewFromInt(130),
			Ask1:       decimal.NewFromFloat(130.05),
			ReceivedAt: now,
		},
		TotalEquity: decimal.NewFromInt(100),
		AllowedPool: pool,
		Now:         now,
	})
	if err == nil || !strings.Contains(err.Error(), "单票仓位风控") {
		t.Fatalf("expected position limit rejection, got: %v", err)
	}
}

func TestRestartRecoveryAndTradeAuditTrail(t *testing.T) {
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "config.json")
	dbPath := filepath.Join(tmpDir, "cortexgo.db")

	cfgMgr, err := config.NewManager(cfgPath)
	if err != nil {
		t.Fatalf("config manager: %v", err)
	}
	_ = cfgMgr.Update(func(c *config.Config) {
		c.DataDir = tmpDir
		c.LiveInitialCash = 100.0
		c.LiveWatchlist = []string{"usNVDA", "usAAPL"}
		c.LiveBenchmark = "usQQQ"
		c.LiveStaleSeconds = 30
	})

	db1, err := storage.Open(dbPath)
	if err != nil {
		t.Fatalf("open db1: %v", err)
	}

	now := time.Date(2026, 12, 18, 11, 0, 0, 0, newYork)
	bars := make([]market.KLineBar, 25)
	for i := range bars {
		p := 125.0 + float64(i)*0.25
		bars[i] = market.KLineBar{
			Time:   now.Add(-time.Duration(25-i) * 5 * time.Minute).Format("2006-01-02 15:04"),
			Open:   p - 0.1,
			High:   p + 0.2,
			Low:    p - 0.2,
			Close:  p,
			Volume: 100000,
		}
	}

	feed := &mockFeed{
		status: FeedStatus{Provider: "Longbridge Mock", Connected: true, Subscribed: 3},
		quotes: map[string]QuoteSnapshot{
			"usNVDA": {
				Symbol:     "usNVDA",
				Last:       decimal.NewFromFloat(131.00),
				PrevClose:  decimal.NewFromFloat(128.00),
				Bid1:       decimal.NewFromFloat(130.98),
				Ask1:       decimal.NewFromFloat(131.02),
				QuoteTime:  now,
				ReceivedAt: now,
			},
			"usAAPL": {
				Symbol:     "usAAPL",
				Last:       decimal.NewFromFloat(225.00),
				PrevClose:  decimal.NewFromFloat(224.00),
				Bid1:       decimal.NewFromFloat(224.98),
				Ask1:       decimal.NewFromFloat(225.02),
				QuoteTime:  now,
				ReceivedAt: now,
			},
			"usQQQ": {
				Symbol:     "usQQQ",
				Last:       decimal.NewFromFloat(500.00),
				PrevClose:  decimal.NewFromFloat(498.00),
				QuoteTime:  now,
				ReceivedAt: now,
			},
		},
		bars: map[string][]market.KLineBar{
			"usNVDA": bars,
			"usAAPL": bars,
		},
	}

	aiMock := &mockAI{
		dec: AIDecision{
			Action:      "BUY",
			Symbol:      "NVDA",
			NotionalUSD: 30.0,
			Confidence:  0.85,
			Reason:      "5m 多头排列且跑赢 QQQ",
			Monologue:   "NVDA 5分钟均线多头排列，RSI 未超买，先用 $30 碎股建仓试探。",
		},
	}

	eng1 := NewEngineWithDeps(cfgMgr, db1, nil, feed, aiMock)
	eng1.now = func() time.Time { return now }
	dec, err := eng1.RunDecisionCycle(context.Background())
	if err != nil {
		t.Fatalf("RunDecisionCycle failed: %v", err)
	}
	if dec.Status != "filled" {
		t.Fatalf("expected filled decision, got status=%s reject=%s", dec.Status, dec.RejectReason)
	}
	snapBefore := eng1.SnapshotState()
	if len(snapBefore.Trades) != 1 || len(snapBefore.Positions) != 1 {
		t.Fatalf("expected 1 trade and 1 position, got trades=%d pos=%d", len(snapBefore.Trades), len(snapBefore.Positions))
	}

	// Simulate full service/application restart
	eng1.Close()
	if err := db1.Close(); err != nil {
		t.Fatalf("close db1: %v", err)
	}

	db2, err := storage.Open(dbPath)
	if err != nil {
		t.Fatalf("reopen db2: %v", err)
	}
	defer db2.Close()

	eng2 := NewEngineWithDeps(cfgMgr, db2, nil, feed, aiMock)
	defer eng2.Close()
	eng2.now = func() time.Time { return now }

	snapAfter := eng2.SnapshotState()
	if !snapAfter.Cash.Equal(snapBefore.Cash) {
		t.Fatalf("cash mismatch after restart: before=%s after=%s", snapBefore.Cash, snapAfter.Cash)
	}
	if len(snapAfter.Positions) != 1 || !snapAfter.Positions[0].Shares.Equal(snapBefore.Positions[0].Shares) {
		t.Fatalf("position mismatch after restart")
	}
	if len(snapAfter.Trades) != 1 || len(snapAfter.Decisions) != 1 || len(snapAfter.EquityPoints) != 1 {
		t.Fatalf("ledger records mismatch after restart: trades=%d decs=%d eq=%d",
			len(snapAfter.Trades), len(snapAfter.Decisions), len(snapAfter.EquityPoints))
	}

	// Verify full audit trail from trade -> decision -> market snapshot
	audit, err := eng2.InspectTradeAudit(snapAfter.Trades[0].ID)
	if err != nil {
		t.Fatalf("InspectTradeAudit failed: %v", err)
	}
	if audit.Decision.ID != dec.ID {
		t.Fatalf("expected linked decision %d, got %d", dec.ID, audit.Decision.ID)
	}
	if !strings.Contains(audit.Decision.SnapshotJSON, `"NVDA"`) || !strings.Contains(audit.Decision.RawOutputJSON, `"BUY"`) {
		t.Fatalf("audit payload missing market snapshot or raw output")
	}
	for _, want := range []string{`"session"`, `"benchmark"`, `"vwap"`, `"atr14"`, `"vol_ratio"`, `"risk"`} {
		if !strings.Contains(audit.Decision.SnapshotJSON, want) {
			t.Fatalf("snapshot payload missing %s: %s", want, audit.Decision.SnapshotJSON)
		}
	}
}

func TestMatcherMicrostructureAndDrawdownGuards(t *testing.T) {
	db, err := storage.Open(":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()

	acc, err := db.GetOrCreateLiveAccount(storage.DefaultLiveAccountName, "100.000000", "usQQQ")
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	newDec := func(side string) int64 {
		id, err := db.InsertLiveDecision(storage.LiveDecision{
			AccountID: acc.ID, Action: side, Symbol: "usNVDA", Status: "pending",
		})
		if err != nil {
			t.Fatalf("insert decision: %v", err)
		}
		return id
	}

	now := time.Now()
	matcher := NewMatcher(db, DefaultMatchConfig())
	pool := map[string]bool{"usNVDA": true}

	// 1. Crossed order book must be rejected
	_, err = matcher.Execute(FillRequest{
		AccountID:   acc.ID,
		DecisionID:  newDec("BUY"),
		Side:        "BUY",
		Symbol:      "usNVDA",
		NotionalUSD: decimal.NewFromInt(20),
		Quote: QuoteSnapshot{
			Symbol:     "usNVDA",
			Last:       decimal.NewFromInt(130),
			Bid1:       decimal.NewFromFloat(131.00),
			Ask1:       decimal.NewFromFloat(130.50),
			ReceivedAt: now,
		},
		TotalEquity: decimal.NewFromInt(100),
		AllowedPool: pool,
		Now:         now,
	})
	if err == nil || !strings.Contains(err.Error(), "盘口倒挂") {
		t.Fatalf("expected crossed book rejection, got: %v", err)
	}

	// 2. Abnormal wide spread (>1.5%) must be rejected
	_, err = matcher.Execute(FillRequest{
		AccountID:   acc.ID,
		DecisionID:  newDec("BUY"),
		Side:        "BUY",
		Symbol:      "usNVDA",
		NotionalUSD: decimal.NewFromInt(20),
		Quote: QuoteSnapshot{
			Symbol:     "usNVDA",
			Last:       decimal.NewFromInt(130),
			Bid1:       decimal.NewFromFloat(128.00),
			Ask1:       decimal.NewFromFloat(132.00),
			ReceivedAt: now,
		},
		TotalEquity: decimal.NewFromInt(100),
		AllowedPool: pool,
		Now:         now,
	})
	if err == nil || !strings.Contains(err.Error(), "价差过大") {
		t.Fatalf("expected wide spread rejection, got: %v", err)
	}

	// 3. Adverse price drift during LLM generation (>1.5% higher on BUY) must be rejected
	_, err = matcher.Execute(FillRequest{
		AccountID:   acc.ID,
		DecisionID:  newDec("BUY"),
		Side:        "BUY",
		Symbol:      "usNVDA",
		NotionalUSD: decimal.NewFromInt(20),
		SignalPrice: decimal.NewFromFloat(130.00),
		Quote: QuoteSnapshot{
			Symbol:     "usNVDA",
			Last:       decimal.NewFromFloat(132.50),
			Bid1:       decimal.NewFromFloat(132.45),
			Ask1:       decimal.NewFromFloat(132.55),
			ReceivedAt: now,
		},
		TotalEquity: decimal.NewFromInt(100),
		AllowedPool: pool,
		Now:         now,
	})
	if err == nil || !strings.Contains(err.Error(), "追高保护") {
		t.Fatalf("expected adverse drift rejection, got: %v", err)
	}

	// 4. Daily drawdown circuit breaker blocks BUY
	_, err = matcher.Execute(FillRequest{
		AccountID:        acc.ID,
		DecisionID:       newDec("BUY"),
		Side:             "BUY",
		Symbol:           "usNVDA",
		NotionalUSD:      decimal.NewFromInt(20),
		DailyDrawdownPct: 5.5,
		Quote: QuoteSnapshot{
			Symbol:     "usNVDA",
			Last:       decimal.NewFromFloat(130.00),
			Bid1:       decimal.NewFromFloat(129.98),
			Ask1:       decimal.NewFromFloat(130.02),
			ReceivedAt: now,
		},
		TotalEquity: decimal.NewFromInt(94),
		AllowedPool: pool,
		Now:         now,
	})
	if err == nil || !strings.Contains(err.Error(), "日内回撤熔断") {
		t.Fatalf("expected daily drawdown circuit breaker rejection, got: %v", err)
	}

	// 5. Normal BUY succeeds, then SELL succeeds even if removed from watchlist AND circuit breaker is active
	_, err = matcher.Execute(FillRequest{
		AccountID:   acc.ID,
		DecisionID:  newDec("BUY"),
		Side:        "BUY",
		Symbol:      "usNVDA",
		NotionalUSD: decimal.NewFromInt(25),
		Quote: QuoteSnapshot{
			Symbol:     "usNVDA",
			Last:       decimal.NewFromFloat(130.00),
			Bid1:       decimal.NewFromFloat(129.98),
			Ask1:       decimal.NewFromFloat(130.02),
			ReceivedAt: now,
		},
		TotalEquity: decimal.NewFromInt(100),
		AllowedPool: pool,
		Now:         now,
	})
	if err != nil {
		t.Fatalf("expected valid BUY fill, got: %v", err)
	}

	sellTrade, err := matcher.Execute(FillRequest{
		AccountID:        acc.ID,
		DecisionID:       newDec("SELL"),
		Side:             "SELL",
		Symbol:           "usNVDA",
		NotionalUSD:      decimal.NewFromInt(30),
		DailyDrawdownPct: 6.2, // Circuit breaker active must NOT block de-risking SELL
		Quote: QuoteSnapshot{
			Symbol:     "usNVDA",
			Last:       decimal.NewFromFloat(129.00),
			Bid1:       decimal.NewFromFloat(128.98),
			Ask1:       decimal.NewFromFloat(129.02),
			ReceivedAt: now,
		},
		TotalEquity: decimal.NewFromInt(99),
		AllowedPool: map[string]bool{"usAAPL": true}, // NVDA removed from watchlist
		Now:         now,
	})
	if err != nil {
		t.Fatalf("SELL on held position should bypass watchlist/circuit-breaker blocks, got: %v", err)
	}
	if sellTrade.Side != "SELL" {
		t.Fatalf("expected SELL trade, got %s", sellTrade.Side)
	}
}

type hookedAI struct {
	dec      AIDecision
	onDecide func()
}

func (h *hookedAI) Decide(ctx context.Context, systemPrompt, userPrompt string, onDelta func(string)) (DecisionResult, error) {
	if h.onDecide != nil {
		h.onDecide()
	}
	raw, _ := json.Marshal(h.dec)
	return DecisionResult{Decision: h.dec, RawJSON: string(raw), Model: "test-model"}, nil
}

func TestFreshQuoteAtFillAndManualFlatten(t *testing.T) {
	dir := t.TempDir()
	cfgMgr, err := config.NewManager(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	db, err := storage.Open(filepath.Join(dir, "live.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Date(2026, 12, 18, 10, 30, 0, 0, newYork)
	feed := &mockFeed{
		status: FeedStatus{Connected: true, Subscribed: 2},
		quotes: map[string]QuoteSnapshot{
			"usNVDA": {
				Symbol:     "usNVDA",
				Last:       decimal.NewFromFloat(100.00),
				Bid1:       decimal.NewFromFloat(99.98),
				Ask1:       decimal.NewFromFloat(100.02),
				QuoteTime:  now,
				ReceivedAt: now,
			},
			"usQQQ": {
				Symbol:     "usQQQ",
				Last:       decimal.NewFromFloat(500.00),
				QuoteTime:  now,
				ReceivedAt: now,
			},
		},
	}

	// Simulate price spiking +3% while LLM is thinking -> adverse drift guard must reject using fresh quote
	aiSpike := &hookedAI{
		dec: AIDecision{Action: "BUY", Symbol: "NVDA", NotionalUSD: 20, Reason: "突破"},
		onDecide: func() {
			now = now.Add(8 * time.Second)
			feed.quotes["usNVDA"] = QuoteSnapshot{
				Symbol:     "usNVDA",
				Last:       decimal.NewFromFloat(103.00),
				Bid1:       decimal.NewFromFloat(102.98),
				Ask1:       decimal.NewFromFloat(103.02),
				QuoteTime:  now,
				ReceivedAt: now,
			}
		},
	}
	eng := NewEngineWithDeps(cfgMgr, db, nil, feed, aiSpike)
	defer eng.Close()
	eng.now = func() time.Time { return now }

	dec, err := eng.RunDecisionCycle(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if dec.Status != "rejected" || !strings.Contains(dec.RejectReason, "追高保护") {
		t.Fatalf("expected adverse drift rejection using fresh post-LLM quote, got status=%s reason=%s", dec.Status, dec.RejectReason)
	}

	// Next cycle with steady quote fills cleanly, then manual FlattenPosition closes it
	aiSteady := &hookedAI{
		dec: AIDecision{Action: "BUY", Symbol: "NVDA", NotionalUSD: 25, Reason: "回踩确认"},
	}
	eng.aiClient = aiSteady
	dec2, err := eng.RunDecisionCycle(context.Background())
	if err != nil || dec2.Status != "filled" {
		t.Fatalf("expected steady BUY fill, got err=%v status=%s reason=%s", err, dec2.Status, dec2.RejectReason)
	}

	tr, err := eng.FlattenPosition("usNVDA")
	if err != nil {
		t.Fatalf("FlattenPosition failed: %v", err)
	}
	if tr.Side != "SELL" {
		t.Fatalf("expected SELL trade from flatten, got %s", tr.Side)
	}
	if snap := eng.SnapshotState(); len(snap.Positions) != 0 {
		t.Fatalf("expected 0 positions after flatten, got %d", len(snap.Positions))
	}
}

func TestDiscoveryRankingAndManualBuySell(t *testing.T) {
	dir := t.TempDir()
	cfgMgr, err := config.NewManager(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	db, err := storage.Open(filepath.Join(dir, "live.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Date(2026, 12, 18, 11, 15, 0, 0, newYork)
	feed := &mockFeed{
		status: FeedStatus{Connected: true, Subscribed: 3},
		quotes: map[string]QuoteSnapshot{
			"usQQQ": {
				Symbol: "usQQQ", Last: decimal.NewFromFloat(492), PrevClose: decimal.NewFromFloat(500),
				High: decimal.NewFromFloat(501), Low: decimal.NewFromFloat(491),
				Turnover: decimal.NewFromFloat(2e9), QuoteTime: now, ReceivedAt: now,
			},
			"usXLE": {
				Symbol: "usXLE", Last: decimal.NewFromFloat(62.00), PrevClose: decimal.NewFromFloat(60.50),
				Bid1: decimal.NewFromFloat(61.99), Ask1: decimal.NewFromFloat(62.01),
				High: decimal.NewFromFloat(62.10), Low: decimal.NewFromFloat(60.40),
				Turnover: decimal.NewFromFloat(6e8), QuoteTime: now, ReceivedAt: now,
			},
			"usPSQ": {
				Symbol: "usPSQ", Last: decimal.NewFromFloat(27.50), PrevClose: decimal.NewFromFloat(27.00),
				Bid1: decimal.NewFromFloat(27.49), Ask1: decimal.NewFromFloat(27.51),
				High: decimal.NewFromFloat(27.60), Low: decimal.NewFromFloat(27.00),
				Turnover: decimal.NewFromFloat(1.5e8), QuoteTime: now, ReceivedAt: now,
			},
		},
	}

	eng := NewEngineWithDeps(cfgMgr, db, nil, feed, nil)
	defer eng.Close()
	eng.now = func() time.Time { return now }

	items, err := eng.DiscoverOpportunities(context.Background(), 5)
	if err != nil {
		t.Fatalf("DiscoverOpportunities: %v", err)
	}
	if len(items) < 2 || items[0].Symbol != "usXLE" || items[0].Score > 100 {
		t.Fatalf("unexpected discovery ranking: %+v", items)
	}

	trBuy, err := eng.ExecuteManualOrder("BUY", "usXLE", 20.0, "发现能源领涨试探")
	if err != nil || trBuy.Side != "BUY" {
		t.Fatalf("ExecuteManualOrder BUY failed: tr=%+v err=%v", trBuy, err)
	}
	trSell, err := eng.ExecuteManualOrder("SELL", "usXLE", 10.0, "部分止盈")
	if err != nil || trSell.Side != "SELL" {
		t.Fatalf("ExecuteManualOrder SELL failed: tr=%+v err=%v", trSell, err)
	}
	if snap := eng.SnapshotState(); len(snap.Positions) != 1 || len(snap.Trades) != 2 {
		t.Fatalf("expected 1 remaining position and 2 trades, got pos=%d trades=%d", len(snap.Positions), len(snap.Trades))
	}
}

type mockNews struct {
	items []market.TelegraphItem
}

func (m *mockNews) Telegraph(ctx context.Context, count int) ([]market.TelegraphItem, error) {
	return m.items, nil
}

type mockSentimentAI struct {
	ext SentimentExtraction
}

func (m *mockSentimentAI) ExtractSentiment(ctx context.Context, systemPrompt, userPrompt string) (SentimentExtraction, error) {
	return m.ext, nil
}

func TestSentimentAutoSelectionAndBearishFiltering(t *testing.T) {
	dir := t.TempDir()
	cfgMgr, err := config.NewManager(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	db, err := storage.Open(filepath.Join(dir, "live.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Date(2026, 12, 22, 11, 20, 0, 0, newYork)
	feed := &mockFeed{
		status: FeedStatus{Connected: true, Subscribed: 4},
		quotes: map[string]QuoteSnapshot{
			"usQQQ": {Symbol: "usQQQ", Last: decimal.NewFromFloat(667), PrevClose: decimal.NewFromFloat(678), Turnover: decimal.NewFromFloat(2e9), QuoteTime: now, ReceivedAt: now},
			"usXOM": {Symbol: "usXOM", Last: decimal.NewFromFloat(159), PrevClose: decimal.NewFromFloat(155.5), Turnover: decimal.NewFromFloat(3e8), QuoteTime: now, ReceivedAt: now},
			"usGOOGL": {Symbol: "usGOOGL", Last: decimal.NewFromFloat(290), PrevClose: decimal.NewFromFloat(288), Turnover: decimal.NewFromFloat(1.8e9), QuoteTime: now, ReceivedAt: now},
			"usT":   {Symbol: "usT", Last: decimal.NewFromFloat(22), PrevClose: decimal.NewFromFloat(23), Turnover: decimal.NewFromFloat(2e8), QuoteTime: now, ReceivedAt: now},
		},
	}

	eng := NewEngineWithDeps(cfgMgr, db, nil, feed, nil)
	defer eng.Close()
	eng.now = func() time.Time { return now }
	eng.newsProvider = &mockNews{items: []market.TelegraphItem{
		{Time: "00:03:53", Source: "财联社", Title: "谷歌与通用汽车合作", Content: "谷歌与通用汽车合作推进云与Gemini"},
		{Time: "23:55:43", Source: "财联社", Title: "AT&T遭罚7500万美元", Content: "AT&T将支付7500万美元与FCC和解"},
		{Time: "23:42:26", Source: "财联社", Title: "中东局势升级原油走强", Content: "红海局势升温推升原油与能源股"},
	}}
	eng.sentimentClient = &mockSentimentAI{ext: SentimentExtraction{
		MarketRegime: "risk_off",
		Summary:      "地缘升温推升能源避险，科技分化，谷歌获车企合作催化",
		Picks: []SentimentPickRaw{
			{Symbol: "XOM", Direction: "HEDGE", SentimentScore: 86, Catalyst: "中东局势升级推升油价与能源板块", NewsTime: "23:42:26"},
			{Symbol: "GOOGL", Direction: "BULLISH", SentimentScore: 80, Catalyst: "与通用汽车合作部署谷歌云与Gemini", NewsTime: "00:03:53"},
			{Symbol: "T", Direction: "BEARISH", SentimentScore: 78, Catalyst: "遭FCC处罚7500万美元", NewsTime: "23:55:43"},
		},
	}}

	rep, err := eng.RunSentimentSelection(context.Background(), true)
	if err != nil {
		t.Fatalf("RunSentimentSelection: %v", err)
	}
	if len(rep.PromotedSymbols) != 2 {
		t.Fatalf("expected 2 promoted bullish/hedge symbols (XOM, GOOGL), got: %v", rep.PromotedSymbols)
	}
	// Bearish symbol T must NOT be promoted to watchlist
	for _, s := range cfgMgr.Get().LiveWatchlist {
		if s == "usT" {
			t.Fatalf("bearish symbol usT should never be auto-promoted")
		}
	}
	snap := eng.SnapshotState()
	if snap.Sentiment.Summary == "" || len(snap.Sentiment.Picks) != 3 {
		t.Fatalf("expected sentiment report in snapshot, got %+v", snap.Sentiment)
	}
}

type mockBroker struct {
	info      BrokerAccountInfo
	submitted []BrokerOrderRequest
}

func (m *mockBroker) AccountInfo(ctx context.Context) (BrokerAccountInfo, error) {
	return m.info, nil
}

func (m *mockBroker) SubmitMarketableLimit(ctx context.Context, req BrokerOrderRequest) (BrokerOrderResult, error) {
	m.submitted = append(m.submitted, req)
	if m.info.Positions == nil {
		m.info.Positions = make(map[string]decimal.Decimal)
	}
	qtyDec := decimal.NewFromInt(int64(req.Quantity))
	if req.Side == "BUY" {
		m.info.AvailableCash = m.info.AvailableCash.Sub(qtyDec.Mul(req.LimitPrice))
		m.info.Positions[req.Symbol] = m.info.Positions[req.Symbol].Add(qtyDec)
	} else {
		m.info.AvailableCash = m.info.AvailableCash.Add(qtyDec.Mul(req.LimitPrice))
		m.info.Positions[req.Symbol] = m.info.Positions[req.Symbol].Sub(qtyDec)
	}
	return BrokerOrderResult{
		OrderID:       "LB-TEST-001",
		Status:        "filled",
		ExecutedQty:   req.Quantity,
		ExecutedPrice: req.LimitPrice,
		FeeUSD:        decimal.NewFromFloat(0.02),
	}, nil
}

func (m *mockBroker) Close() {}

func TestLongbridgeModeStrictBudgetCap(t *testing.T) {
	dir := t.TempDir()
	cfgMgr, err := config.NewManager(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	// Broker has $2,000 USD available, but user strictly caps CortexGo to $100 USD!
	_ = cfgMgr.Update(func(c *config.Config) {
		c.LiveExecutionMode = config.LiveModeLongbridge
		c.LiveMaxBudgetUSD = 100.0
		c.LiveMaxPositionPct = 60.0
		c.LiveWatchlist = []string{"usPSQ", "usNVDA"}
	})
	db, err := storage.Open(filepath.Join(dir, "live.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Date(2026, 12, 22, 11, 30, 0, 0, newYork)
	feed := &mockFeed{
		status: FeedStatus{Connected: true, Subscribed: 3},
		quotes: map[string]QuoteSnapshot{
			"usPSQ":  {Symbol: "usPSQ", Last: decimal.NewFromFloat(27.20), Bid1: decimal.NewFromFloat(27.19), Ask1: decimal.NewFromFloat(27.21), QuoteTime: now, ReceivedAt: now},
			"usNVDA": {Symbol: "usNVDA", Last: decimal.NewFromFloat(135.00), Bid1: decimal.NewFromFloat(134.98), Ask1: decimal.NewFromFloat(135.02), QuoteTime: now, ReceivedAt: now},
			"usAAPL": {Symbol: "usAAPL", Last: decimal.NewFromFloat(340.00), Bid1: decimal.NewFromFloat(339.95), Ask1: decimal.NewFromFloat(340.05), QuoteTime: now, ReceivedAt: now},
			"usQQQ":  {Symbol: "usQQQ", Last: decimal.NewFromFloat(665.00), QuoteTime: now, ReceivedAt: now},
		},
	}
	broker := &mockBroker{
		info: BrokerAccountInfo{
			Connected:     true,
			Channel:       "lb_papertrading",
			Currency:      "USD",
			AvailableCash: decimal.NewFromInt(2000),
			NetAssets:     decimal.NewFromInt(2000),
			Positions:     map[string]decimal.Decimal{"usAAPL": decimal.NewFromInt(10)}, // user's unrelated manual holding
		},
	}

	eng := NewEngineWithDeps(cfgMgr, db, nil, feed, nil)
	defer eng.Close()
	eng.broker = broker
	eng.now = func() time.Time { return now }

	// 1. Requesting $120 must be blocked by the $100 budget cap even though broker has $2,000!
	if _, err := eng.ExecuteManualOrder("BUY", "usPSQ", 120.0, "test over cap"); err == nil || !strings.Contains(err.Error(), "交易上限风控") {
		t.Fatalf("expected budget cap rejection for $120 > $100, got: %v", err)
	}
	if len(broker.submitted) != 0 {
		t.Fatalf("expected 0 broker orders sent on over-cap rejection, got %d", len(broker.submitted))
	}

	// 2. Requesting $50 of NVDA ($135/share) must be blocked (cannot buy 1 whole share within $50)
	if _, err := eng.ExecuteManualOrder("BUY", "usNVDA", 50.0, "test whole share"); err == nil || !strings.Contains(err.Error(), "至少 1 股") {
		t.Fatalf("expected whole-share rejection for NVDA, got: %v", err)
	}

	// 3. Buying $55 of PSQ ($27.21/share) -> buys 2 whole shares ($54.44 + fee) within $100 cap
	trBuy, err := eng.ExecuteManualOrder("BUY", "usPSQ", 55.0, "buy 2 shares PSQ")
	if err != nil {
		t.Fatalf("valid Longbridge BUY failed: %v", err)
	}
	if len(broker.submitted) != 1 || broker.submitted[0].Quantity != 2 {
		t.Fatalf("expected 1 broker BUY order of 2 shares, got %+v", broker.submitted)
	}
	if trBuy.Shares != "2.000000" {
		t.Fatalf("expected 2.000000 shares recorded, got %s", trBuy.Shares)
	}

	// 4. Attempting to buy another $55 ($54.46 + $55 > $100 cap) MUST be blocked despite $1,945 remaining on broker!
	if _, err := eng.ExecuteManualOrder("BUY", "usPSQ", 55.0, "second buy exceeding $100 cap"); err == nil || !strings.Contains(err.Error(), "交易上限风控") {
		t.Fatalf("expected budget cap rejection on cumulative spend > $100, got: %v", err)
	}

	// 5. Cannot sell user's unrelated manual AAPL holding on broker!
	if _, err := eng.ExecuteManualOrder("SELL", "usAAPL", 100.0, "must not touch user AAPL"); err == nil || !strings.Contains(err.Error(), "未持有") {
		t.Fatalf("expected rejection selling unmanaged broker holding, got: %v", err)
	}

	// 6. Selling 1 share of managed PSQ succeeds via broker
	trSell, err := eng.ExecuteManualOrder("SELL", "usPSQ", 28.0, "partial sell 1 share")
	if err != nil || trSell.Shares != "1.000000" {
		t.Fatalf("expected SELL of 1 share PSQ, got tr=%+v err=%v", trSell, err)
	}

	// 7. Switching back to local mode isolates the two ledgers cleanly
	_ = cfgMgr.Update(func(c *config.Config) { c.LiveExecutionMode = config.LiveModeLocal })
	eng.RefreshMode()
	localSnap := eng.SnapshotState()
	if localSnap.ExecutionMode != config.LiveModeLocal || len(localSnap.Positions) != 0 {
		t.Fatalf("expected isolated empty local ledger, got mode=%s pos=%d", localSnap.ExecutionMode, len(localSnap.Positions))
	}
}

func TestRoundHKTick(t *testing.T) {
	cases := []struct {
		price   string
		roundUp bool
		want    string
	}{
		{"2.691", true, "2.700"},    // 0.5-20 tier: 0.01 tick
		{"2.699", false, "2.690"},   // 0.5-20 tier: 0.01 tick
		{"18.234", true, "18.240"},  // 10-20 Phase 1 tier: 0.01 tick
		{"18.234", false, "18.230"}, // 10-20 Phase 1 tier: 0.01 tick
		{"25.11", true, "25.120"},   // 20-50 Phase 1 tier: 0.02 tick (fixes 01810.HK 602035!)
		{"25.11", false, "25.100"},  // 20-50 Phase 1 tier: 0.02 tick
		{"81.53", true, "81.550"},   // 50-100 tier: 0.05 tick
		{"81.53", false, "81.500"},  // 50-100 tier: 0.05 tick
		{"150.12", true, "150.200"}, // 100-200 tier: 0.10 tick
		{"344.65", true, "344.800"}, // 200-500 tier: 0.20 tick
		{"344.65", false, "344.600"},
	}
	for _, tc := range cases {
		p, _ := decimal.NewFromString(tc.price)
		got := roundHKTick(p, tc.roundUp).StringFixed(3)
		if got != tc.want {
			t.Errorf("roundHKTick(%s, %v) = %s, want %s", tc.price, tc.roundUp, got, tc.want)
		}
	}
}

type mockHKFeed struct {
	mockFeed
	lots map[string]int64
}

func (f *mockHKFeed) LotSize(_ context.Context, symbol string) int64 {
	if lot, ok := f.lots[symbol]; ok && lot > 0 {
		return lot
	}
	return 100
}

func TestHKLongbridgeBoardLotAndBudgetCap(t *testing.T) {
	dir := t.TempDir()
	cfgMgr, err := config.NewManager(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	// Paper account has HK$1,000,000, strictly capped to HK$50,000 with 35% single-position limit (HK$17,500)
	_ = cfgMgr.Update(func(c *config.Config) {
		c.LiveMarket = config.LiveMarketHK
		c.LiveExecutionMode = config.LiveModeLongbridge
		c.LiveHKMaxBudgetHKD = 50000.0
		c.LiveMaxPositionPct = 35.0
		c.LiveHKWatchlist = []string{"hk00700", "hk09988", "hk03033"}
	})
	db, err := storage.Open(filepath.Join(dir, "live.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Date(2026, 12, 23, 10, 15, 0, 0, hongKong)
	feed := &mockHKFeed{
		mockFeed: mockFeed{
			status: FeedStatus{Connected: true, Subscribed: 4},
			quotes: map[string]QuoteSnapshot{
				"hk00700": {Symbol: "hk00700", Last: decimal.NewFromFloat(344.60), Bid1: decimal.NewFromFloat(344.40), Ask1: decimal.NewFromFloat(344.60), QuoteTime: now, ReceivedAt: now},
				"hk09988": {Symbol: "hk09988", Last: decimal.NewFromFloat(81.50), Bid1: decimal.NewFromFloat(81.45), Ask1: decimal.NewFromFloat(81.50), QuoteTime: now, ReceivedAt: now},
				"hk03033": {Symbol: "hk03033", Last: decimal.NewFromFloat(3.49), Bid1: decimal.NewFromFloat(3.48), Ask1: decimal.NewFromFloat(3.49), QuoteTime: now, ReceivedAt: now},
				"hk02800": {Symbol: "hk02800", Last: decimal.NewFromFloat(22.44), QuoteTime: now, ReceivedAt: now},
			},
		},
		lots: map[string]int64{
			"hk00700": 100,
			"hk09988": 100,
			"hk03033": 200,
		},
	}
	broker := &mockBroker{
		info: BrokerAccountInfo{
			Connected:     true,
			Channel:       "lb_papertrading",
			Currency:      "HKD",
			AvailableCash: decimal.NewFromInt(1000000),
			NetAssets:     decimal.NewFromInt(1000000),
			Positions:     map[string]decimal.Decimal{},
		},
	}

	eng := NewEngineWithDeps(cfgMgr, db, nil, feed, nil)
	defer eng.Close()
	eng.broker = broker
	eng.now = func() time.Time { return now }

	// 1. Buying 1 lot of 00700.HK (~HK$34,460) exceeds 35% single-position limit (HK$17,500) -> rejected!
	if _, err := eng.ExecuteManualOrder("BUY", "hk00700", 35000.0, "over single pos cap"); err == nil {
		t.Fatalf("expected rejection for 00700.HK 1-lot exceeding 35%% single position cap")
	}

	// 2. Buying HK$10,000 of 09988.HK (lot=100, ~HK$8,155/lot) -> rounds cleanly to exactly 100 shares (1 lot)
	trBuy, err := eng.ExecuteManualOrder("BUY", "hk09988", 10000.0, "buy 1 lot 9988")
	if err != nil {
		t.Fatalf("valid HK board-lot BUY failed: %v", err)
	}
	if len(broker.submitted) != 1 || broker.submitted[0].Quantity != 100 {
		t.Fatalf("expected 1 broker BUY order of 100 shares (1 lot), got %+v", broker.submitted)
	}
	if trBuy.Shares != "100.000000" {
		t.Fatalf("expected 100.000000 shares, got %s", trBuy.Shares)
	}

	// 3. Requesting HK$60,000 (> HK$50,000 cap) -> strictly blocked despite HK$1,000,000 broker cash!
	if _, err := eng.ExecuteManualOrder("BUY", "hk03033", 60000.0, "over HK budget cap"); err == nil || !strings.Contains(err.Error(), "交易上限风控") {
		t.Fatalf("expected HK budget cap rejection, got: %v", err)
	}

	// 4. Selling 09988.HK flattens exact 100 shares (1 board lot)
	trSell, err := eng.FlattenPosition("hk09988")
	if err != nil || trSell.Shares != "100.000000" {
		t.Fatalf("expected HK flatten of 100 shares, got tr=%+v err=%v", trSell, err)
	}
}

func TestCleanJSONOutputTrailingTag(t *testing.T) {
	raw := `{"action":"HOLD","symbol":"","reason":"测试{\"nested\":1}"}</answer><|end|>`
	got := cleanJSONOutput(raw)
	want := `{"action":"HOLD","symbol":"","reason":"测试{\"nested\":1}"}`
	if got != want {
		t.Fatalf("cleanJSONOutput mismatch:\n got=%s\nwant=%s", got, want)
	}
}

func TestEstimateOrderFeeHKAndUS(t *testing.T) {
	// HK stock (03690.HK) HK$10,000: HK$15 platform + HK$10 stamp (0.10%) + HK$2 min CCASS = HK$27
	stockFee := EstimateOrderFee("hk03690", decimal.NewFromInt(10000), true, decimal.NewFromFloat(0.0005))
	if stockFee.StringFixed(2) != "27.00" {
		t.Fatalf("expected HK stock fee 27.00, got %s", stockFee.StringFixed(2))
	}
	// HK ETF (03033.HK) HK$10,000: stamp-duty exempt -> HK$15 platform + HK$2 min CCASS = HK$17
	etfFee := EstimateOrderFee("hk03033", decimal.NewFromInt(10000), true, decimal.NewFromFloat(0.0005))
	if etfFee.StringFixed(2) != "17.00" {
		t.Fatalf("expected HK ETF fee 17.00, got %s", etfFee.StringFixed(2))
	}
	// US stock on Longbridge $100: $0.99 platform + $0.01 min regulatory = $1.00
	usFee := EstimateOrderFee("usNVDA", decimal.NewFromInt(100), true, decimal.NewFromFloat(0.0005))
	if usFee.StringFixed(2) != "1.00" {
		t.Fatalf("expected US Longbridge fee 1.00, got %s", usFee.StringFixed(2))
	}
}

func TestAntiOvertradingGuardrails(t *testing.T) {
	e := &Engine{}
	now := time.Date(2026, 12, 23, 14, 45, 0, 0, hongKong)

	// 1. Same-symbol BUY within 30m -> blocked (anti-split)
	snap := EngineSnapshot{
		Trades: []storage.LiveTrade{
			{Side: "BUY", Symbol: "hk07552", ExecutedAt: now.Add(-5 * time.Minute)},
		},
	}
	if err := e.checkAntiOvertrading(now, "hk", "BUY", "hk07552", snap); err == nil || !strings.Contains(err.Error(), "冷却风控") {
		t.Fatalf("expected same-symbol BUY cooldown rejection, got %v", err)
	}

	// 2. Non-stop-loss SELL within 60m of BUY (even at -1.8%, above -2.5% hard stop) -> blocked (anti-churn)
	snap.Positions = []LivePositionView{{Symbol: "hk07552", UnrealizedPct: -1.8}}
	if err := e.checkAntiOvertrading(now, "hk", "SELL", "hk07552", snap); err == nil || !strings.Contains(err.Error(), "持仓冷却风控") {
		t.Fatalf("expected non-stop-loss SELL cooldown rejection at -1.8%%, got %v", err)
	}

	// 3. Hard stop-loss SELL (<= -2.5%) MUST bypass cooldown!
	snap.Positions = []LivePositionView{{Symbol: "hk07552", UnrealizedPct: -2.8}}
	if err := e.checkAntiOvertrading(now, "hk", "SELL", "hk07552", snap); err != nil {
		t.Fatalf("expected hard stop-loss SELL to bypass cooldown, got %v", err)
	}

	// 4. Global 30m flip cooldown after SELL -> blocks buying another stock 15m later
	snapFlip := EngineSnapshot{
		Trades: []storage.LiveTrade{
			{Side: "SELL", Symbol: "hk07552", RealizedPnL: "12.00", ExecutedAt: now.Add(-15 * time.Minute)},
		},
	}
	if err := e.checkAntiOvertrading(now, "hk", "BUY", "hk03690", snapFlip); err == nil || !strings.Contains(err.Error(), "反手冷静期") {
		t.Fatalf("expected flip cooldown rejection, got %v", err)
	}

	// 5. Same-day stopped-out re-entry ban -> blocks re-buying MP even 90m after losing SELL!
	usNow := time.Date(2026, 12, 23, 11, 30, 0, 0, newYork)
	snapWhipsaw := EngineSnapshot{
		Trades: []storage.LiveTrade{
			{Side: "SELL", Symbol: "usMP", RealizedPnL: "-2.11", ExecutedAt: usNow.Add(-90 * time.Minute)},
		},
	}
	if err := e.checkAntiOvertrading(usNow, "us", "BUY", "usMP", snapWhipsaw); err == nil || !strings.Contains(err.Error(), "止损禁买回风控") {
		t.Fatalf("expected same-day stopped-out re-entry ban for usMP, got %v", err)
	}

	// 6. Daily 2-buy hard cap -> blocks 3rd BUY of the day
	snapMax := EngineSnapshot{
		Trades: []storage.LiveTrade{
			{Side: "BUY", Symbol: "hk03033", ExecutedAt: now.Add(-200 * time.Minute)},
			{Side: "BUY", Symbol: "hk09988", ExecutedAt: now.Add(-120 * time.Minute)},
		},
	}
	if err := e.checkAntiOvertrading(now, "hk", "BUY", "hk01211", snapMax); err == nil || !strings.Contains(err.Error(), "防高频风控") {
		t.Fatalf("expected daily buy cap rejection, got %v", err)
	}
}

func TestPerMarketIsolationHKAndUS(t *testing.T) {
	dir := t.TempDir()
	cfgMgr, err := config.NewManager(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	_ = cfgMgr.Update(func(c *config.Config) {
		c.LiveMarket = config.LiveMarketHK
		c.LiveExecutionMode = config.LiveModeLocal
	})
	db, err := storage.Open(filepath.Join(dir, "live.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	eng := NewEngineWithDeps(cfgMgr, db, nil, nil, nil)
	defer eng.Close()

	// Seed HK discoveries, sentiment, and broker info
	eng.mu.Lock()
	eng.discoveriesByMkt["hk"] = []DiscoveredStock{{Symbol: "hk00700", Name: "腾讯控股", ChangePct: 4.5}}
	eng.sentimentByMkt["hk"] = SentimentReport{Summary: "港股科技强势领涨"}
	eng.brokerInfoByMkt["hk"] = BrokerAccountInfo{Connected: true, Currency: "HKD", AvailableCash: decimal.NewFromInt(1000000)}
	eng.discoveriesByMkt["us"] = []DiscoveredStock{{Symbol: "usNVDA", Name: "英伟达", ChangePct: 3.2}}
	eng.sentimentByMkt["us"] = SentimentReport{Summary: "美股 AI 算力催化"}
	eng.brokerInfoByMkt["us"] = BrokerAccountInfo{Connected: true, Currency: "USD", AvailableCash: decimal.NewFromInt(2000)}
	eng.mu.Unlock()

	hkSnap := eng.SnapshotState()
	if hkSnap.Market != config.LiveMarketHK || hkSnap.Currency != "HKD" {
		t.Fatalf("expected HK snapshot, got market=%s curr=%s", hkSnap.Market, hkSnap.Currency)
	}
	if len(hkSnap.Discoveries) != 1 || hkSnap.Discoveries[0].Symbol != "hk00700" {
		t.Fatalf("expected HK discoveries only, got %+v", hkSnap.Discoveries)
	}
	if hkSnap.Sentiment.Summary != "港股科技强势领涨" || hkSnap.BrokerInfo.Currency != "HKD" {
		t.Fatalf("unexpected HK sentiment/broker: %+v / %+v", hkSnap.Sentiment, hkSnap.BrokerInfo)
	}

	// Switch to US: every per-market field must switch cleanly with zero HK leakage
	_ = cfgMgr.Update(func(c *config.Config) { c.LiveMarket = config.LiveMarketUS })
	eng.RefreshMode()
	usSnap := eng.SnapshotState()
	if usSnap.Market != config.LiveMarketUS || usSnap.Currency != "USD" || usSnap.BenchmarkSymbol != "usQQQ" {
		t.Fatalf("expected US snapshot, got market=%s curr=%s bench=%s", usSnap.Market, usSnap.Currency, usSnap.BenchmarkSymbol)
	}
	if len(usSnap.Discoveries) != 1 || usSnap.Discoveries[0].Symbol != "usNVDA" {
		t.Fatalf("expected US discoveries only, got %+v", usSnap.Discoveries)
	}
	if usSnap.Sentiment.Summary != "美股 AI 算力催化" || usSnap.BrokerInfo.Currency != "USD" {
		t.Fatalf("unexpected US sentiment/broker: %+v / %+v", usSnap.Sentiment, usSnap.BrokerInfo)
	}

	// Cross-market ToggleLiveSubscription works for both HK and US regardless of active market!
	addedHK, err := eng.ToggleLiveSubscription("01299.HK")
	if err != nil || !addedHK || !eng.IsLiveSubscribed("hk01299") {
		t.Fatalf("expected hk01299 added to HK live pool while US is active, got added=%v err=%v", addedHK, err)
	}
	removedHK, err := eng.ToggleLiveSubscription("hk01299")
	if err != nil || removedHK || eng.IsLiveSubscribed("hk01299") {
		t.Fatalf("expected hk01299 removed from HK live pool, got added=%v err=%v", removedHK, err)
	}
	if _, err := eng.ToggleLiveSubscription("sh600519"); err == nil {
		t.Fatalf("expected CN A-share live subscription to return clear error")
	}

	// Raising budget cap in config must immediately reconcile SQLite InitialCash & Cash
	_ = cfgMgr.Update(func(c *config.Config) {
		c.LiveExecutionMode = config.LiveModeLongbridge
		c.LiveMaxBudgetUSD = 100
	})
	eng.RefreshMode()
	s1 := eng.SnapshotState()
	if s1.Cash.StringFixed(2) != "100.00" || s1.InitialCash.StringFixed(2) != "100.00" {
		t.Fatalf("expected initial $100 budget, got cash=%s init=%s", s1.Cash.StringFixed(2), s1.InitialCash.StringFixed(2))
	}
	_ = cfgMgr.Update(func(c *config.Config) { c.LiveMaxBudgetUSD = 500 })
	eng.RefreshMode()
	s2 := eng.SnapshotState()
	if s2.Cash.StringFixed(2) != "500.00" || s2.InitialCash.StringFixed(2) != "500.00" {
		t.Fatalf("expected reconciled $500 budget, got cash=%s init=%s", s2.Cash.StringFixed(2), s2.InitialCash.StringFixed(2))
	}

	// If real broker available cash ($220) is smaller than configured cap ($500),
	// BudgetRemainingUSD MUST clamp to real broker available cash ($220).
	eng.mu.Lock()
	eng.brokerInfoByMkt["us"] = BrokerAccountInfo{Connected: true, Currency: "USD", AvailableCash: decimal.NewFromInt(220)}
	eng.mu.Unlock()
	s3 := eng.SnapshotState()
	if s3.BudgetRemainingUSD.StringFixed(2) != "220.00" {
		t.Fatalf("expected BudgetRemainingUSD clamped to broker cash 220.00, got %s", s3.BudgetRemainingUSD.StringFixed(2))
	}
}

func TestUSLongbridgeShareSizingAndCostWall(t *testing.T) {
	dir := t.TempDir()
	cfgMgr, err := config.NewManager(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	_ = cfgMgr.Update(func(c *config.Config) {
		c.LiveMarket = config.LiveMarketUS
		c.LiveExecutionMode = config.LiveModeLongbridge
		c.LiveMaxBudgetUSD = 500
		c.LiveMaxPositionPct = 35
		c.LiveWatchlist = []string{"usMP", "usQQQ"}
	})
	db, err := storage.Open(filepath.Join(dir, "live.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Date(2026, 12, 23, 10, 15, 0, 0, newYork)
	feed := &mockFeed{
		status: FeedStatus{Connected: true, Subscribed: 2},
		quotes: map[string]QuoteSnapshot{
			"usMP":  {Symbol: "usMP", Last: decimal.NewFromFloat(43.47), Bid1: decimal.NewFromFloat(43.45), Ask1: decimal.NewFromFloat(43.47), QuoteTime: now, ReceivedAt: now},
			"usQQQ": {Symbol: "usQQQ", Last: decimal.NewFromFloat(672.00), QuoteTime: now, ReceivedAt: now},
		},
	}
	broker := &mockBroker{
		info: BrokerAccountInfo{
			Connected:     true,
			Channel:       "lb_papertrading",
			Currency:      "USD",
			AvailableCash: decimal.NewFromInt(1000000),
			NetAssets:     decimal.NewFromInt(1000000),
			Positions:     map[string]decimal.Decimal{},
		},
	}

	eng := NewEngineWithDeps(cfgMgr, db, nil, feed, nil)
	defer eng.Close()
	eng.broker = broker
	eng.now = func() time.Time { return now }

	// 1. Small $87 order (2 shares of MP -> 2.38% round-trip cost > 1.50% hard wall) MUST be rejected!
	if _, err := eng.ExecuteManualOrder("BUY", "usMP", 87.0, "tiny costly order"); err == nil || !strings.Contains(err.Error(), "交易成本风控") {
		t.Fatalf("expected hard 1.50%% round-trip cost wall rejection for $87 MP order, got: %v", err)
	}

	// 2. Concentrated $220 order (55% cap on $500 small pool -> 5 shares @ $43.47 = $217.35, ~1.01% round-trip cost) MUST fill all 5 shares!
	tr, err := eng.ExecuteManualOrder("BUY", "usMP", 220.0, "5 shares MP")
	if err != nil {
		t.Fatalf("expected valid 5-share MP BUY on small $500 pool, got err: %v", err)
	}
	if len(broker.submitted) != 1 || broker.submitted[0].Quantity != 5 {
		t.Fatalf("expected 5 shares submitted to broker, got %+v", broker.submitted)
	}
	if tr.Shares != "5.000000" {
		t.Fatalf("expected 5.000000 shares filled, got %s", tr.Shares)
	}
}

func TestSwingStrategyRiskPolicy(t *testing.T) {
	// 1. Small US Longbridge pool ($500) concentrates up to 55% to keep fixed $0.99 fee < 1%
	smallCfg := config.Config{LiveExecutionMode: config.LiveModeLongbridge, LiveMaxBudgetUSD: 500, LiveMaxPositionPct: 35}
	if got := EffectiveMaxPositionPct(smallCfg, config.LiveMarketUS); got != 55 {
		t.Fatalf("expected 55%% effective cap for $500 US pool, got %.1f%%", got)
	}
	bigCfg := config.Config{LiveExecutionMode: config.LiveModeLongbridge, LiveMaxBudgetUSD: 5000, LiveMaxPositionPct: 35}
	if got := EffectiveMaxPositionPct(bigCfg, config.LiveMarketUS); got != 35 {
		t.Fatalf("expected 35%% effective cap for $5000 US pool, got %.1f%%", got)
	}

	// 2. ATR dynamic stop scales smoothly between -2.5% (low-vol ETF) and -6.0% (high-vol stock)
	if s := ComputeDynamicStopPct(0.6); s != -2.5 {
		t.Fatalf("expected -2.5%% floor stop for low-vol ETF, got %.2f%%", s)
	}
	if s := ComputeDynamicStopPct(2.4); s != -4.8 {
		t.Fatalf("expected -4.8%% dynamic stop for 2.4%% hourly ATR, got %.2f%%", s)
	}
	if s := ComputeDynamicStopPct(5.0); s != -6.0 {
		t.Fatalf("expected -6.0%% cap stop for extreme vol, got %.2f%%", s)
	}

	// 3. Trailing stop activates at +2.5% (breakeven +0.5%) and trails winners >= +5%
	if _, active := ComputeTrailingFloorPct(1.8, 1.5); active {
		t.Fatalf("trailing stop must not activate below +2.5%%")
	}
	if fl, active := ComputeTrailingFloorPct(3.2, 1.5); !active || fl != 0.5 {
		t.Fatalf("expected breakeven +0.5%% floor at +3.2%% peak, got active=%v floor=%.2f", active, fl)
	}
	if fl, active := ComputeTrailingFloorPct(7.5, 1.5); !active || fl != 5.7 {
		t.Fatalf("expected trailing floor 5.7%% at +7.5%% peak, got active=%v floor=%.2f", active, fl)
	}

	// 4. Anti-chasing blocks chasing MP at +7.74% near top of range (last night's mistake!)
	mpChased := snapshotTickerPayload{Symbol: "MP", Last: 44.20, VWAP: 43.00, ChangePct: 7.74, RangePosPct: 91.0, RSI6: 74}
	if err := CheckEntryQuality("usMP", mpChased); err == nil || !strings.Contains(err.Error(), "防追高风控") {
		t.Fatalf("expected anti-chase rejection for MP +7.74%%, got %v", err)
	}
	// Clean +2.2% pullback entry in daily uptrend passes
	cleanEntry := snapshotTickerPayload{Symbol: "NVDA", Last: 138.0, VWAP: 137.4, ChangePct: 2.2, RangePosPct: 62.0, RSI6: 58, DailyTrend: "uptrend", DistFromMA20DayPct: 3.1}
	if err := CheckEntryQuality("usNVDA", cleanEntry); err != nil {
		t.Fatalf("expected clean uptrend pullback entry to pass, got %v", err)
	}
	// Deep daily downtrend (-7% below MA20) rejected for non-hedge stocks
	downtrend := snapshotTickerPayload{Symbol: "TSLA", Last: 310.0, ChangePct: 1.1, RangePosPct: 55, DailyTrend: "downtrend", DistFromMA20DayPct: -7.2}
	if err := CheckEntryQuality("usTSLA", downtrend); err == nil || !strings.Contains(err.Error(), "趋势过滤风控") {
		t.Fatalf("expected deep downtrend rejection, got %v", err)
	}

	// 5. Fee-inflated unrealized loss (-2.4% with only -1.2% actual price drop) does NOT breach hard stop!
	now := time.Now()
	pos := LivePositionView{Symbol: "usMP", AvgCost: decimal.NewFromFloat(43.97), LastPrice: decimal.NewFromFloat(42.95), UnrealizedPct: -2.32}
	rm := computePositionRisk(now, pos, decimal.NewFromFloat(43.47), now.Add(-20*time.Minute), 0, 2.2, true)
	if rm.BreachedHardStop {
		t.Fatalf("expected -1.2%% price dip on 2.2%%-ATR stock NOT to breach dynamic stop %.2f%%", rm.DynamicStopPct)
	}
}
