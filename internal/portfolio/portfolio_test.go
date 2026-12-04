package portfolio

import (
	"strings"
	"testing"
	"time"

	"github.com/dyike/CortexGo/internal/market"
	"github.com/dyike/CortexGo/internal/storage"
)

func TestCalcPositionSize(t *testing.T) {
	res := CalcPositionSize(PositionSizingInput{
		TotalEquity:   100000,
		RiskPct:       2.0, // max loss 2000
		EntryPrice:    20.0,
		StopLossPrice: 18.0, // risk per share = 2.0 -> 1000 shares = 20000 (20% cap)
		TargetPrice:   26.0, // reward = 6.0 -> R:R = 3.0
		MaxPosPct:     25.0,
		Market:        "CN",
	})
	if res.RecommendedShares != 1000 {
		t.Fatalf("expected 1000 shares, got %.0f", res.RecommendedShares)
	}
	if res.RiskRewardRatio < 2.99 || res.RiskRewardRatio > 3.01 {
		t.Fatalf("expected R:R 3.0, got %.2f", res.RiskRewardRatio)
	}
	if res.MaxLossAmount != 2000 {
		t.Fatalf("expected max loss 2000, got %.2f", res.MaxLossAmount)
	}
}

func TestPaperTradingLifecycleAndAttribution(t *testing.T) {
	db, err := storage.Open(":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	eng := NewEngine(db)
	day1 := time.Date(2026, 5, 10, 10, 0, 0, 0, time.Local)
	day2 := day1.Add(48 * time.Hour)

	// Buy 1000 shares @ 20
	if _, err := eng.ExecuteOrder(OrderRequest{
		Symbol:   "600519",
		Name:     "测试股",
		Side:     "buy",
		Price:    20.0,
		Shares:   1000,
		Strategy: "resonance",
		At:       day1,
	}); err != nil {
		t.Fatalf("buy failed: %v", err)
	}

	// Same-day sell should fail due to A-share T+1
	if _, err := eng.ExecuteOrder(OrderRequest{
		Symbol: "600519",
		Side:   "sell",
		Price:  21.0,
		Shares: 500,
		At:     day1,
	}); err == nil {
		t.Fatalf("expected T+1 error on same-day sell")
	}

	// Next-day sell at profit
	tr, err := eng.ExecuteOrder(OrderRequest{
		Symbol:   "600519",
		Side:     "sell",
		Price:    23.0,
		Shares:   1000,
		Strategy: "resonance",
		At:       day2,
	})
	if err != nil {
		t.Fatalf("sell failed: %v", err)
	}
	if tr.RealizedPnL <= 2900 {
		t.Fatalf("expected realized pnl ~2980, got %.2f", tr.RealizedPnL)
	}

	sum, err := eng.Summary(map[string]market.Quote{})
	if err != nil {
		t.Fatalf("summary failed: %v", err)
	}
	if sum.TotalEquity <= 102900 {
		t.Fatalf("expected equity > 102900, got %.2f", sum.TotalEquity)
	}

	trades, _ := db.ListPaperTrades(sum.Account.ID, 50)
	rep := ComputeAttribution(trades)
	if rep.ClosedTrades != 1 || rep.WinRatePct != 100 {
		t.Fatalf("unexpected attribution: %+v", rep)
	}
}

func TestImportBrokerCSV(t *testing.T) {
	db, err := storage.Open(":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	eng := NewEngine(db)
	csvData := `日期,代码,名称,方向,价格,数量,策略,备注
2026-04-01,600036,招商银行,买入,35.0,500,ma_cross,突破建仓
2026-04-08,600036,招商银行,卖出,38.0,500,ma_cross,止盈
`
	n, err := eng.ImportBrokerCSV(strings.NewReader(csvData))
	if err != nil {
		t.Fatalf("import csv: %v", err)
	}
	if n != 2 {
		t.Fatalf("expected 2 imported trades, got %d", n)
	}
}
