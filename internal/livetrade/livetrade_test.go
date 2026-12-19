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
}

func (m *mockFeed) Start(ctx context.Context, symbols []string) error         { return nil }
func (m *mockFeed) UpdateSymbols(ctx context.Context, symbols []string) error { return nil }
func (m *mockFeed) Stop()                                                     {}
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
	c, _ := market.NormalizeSymbol(symbol)
	return m.bars[c], nil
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

	now := time.Now()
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
}
