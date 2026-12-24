package monitor

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dyike/CortexGo/internal/config"
	"github.com/dyike/CortexGo/internal/storage"
)

func TestAlertAndReviewPersistence(t *testing.T) {
	db, err := storage.Open(":memory:")
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	defer db.Close()

	id, err := db.AddAlertRule(storage.AlertRule{
		Symbol:    "sh600519",
		Name:      "贵州茅台",
		Kind:      "price_above",
		Threshold: 1800,
		Enabled:   true,
	})
	if err != nil || id <= 0 {
		t.Fatalf("AddAlertRule: id=%d err=%v", id, err)
	}

	rules, err := db.ListAlertRules()
	if err != nil || len(rules) != 1 || !rules[0].Enabled {
		t.Fatalf("ListAlertRules: %+v err=%v", rules, err)
	}

	if err := db.SetAlertRuleEnabled(id, false); err != nil {
		t.Fatalf("SetAlertRuleEnabled: %v", err)
	}

	_, err = db.AppendSignalLog(storage.SignalLog{
		Symbol:    "sh600519",
		Name:      "贵州茅台",
		Direction: "buy",
		Title:     "日K共振B点",
		Detail:    "MACD金叉",
		Price:     1650.5,
		CreatedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("AppendSignalLog: %v", err)
	}
	logs, err := db.ListSignalLogs(10)
	if err != nil || len(logs) != 1 {
		t.Fatalf("ListSignalLogs: %+v err=%v", logs, err)
	}

	repID, err := db.SaveReviewReport(storage.ReviewReport{
		ReportDate: "2026-12-03",
		Kind:       "daily",
		Title:      "2026-12-03 每日复盘",
		Content:    "# 复盘内容",
		Model:      "deepseek-v4-pro",
	})
	if err != nil || repID <= 0 {
		t.Fatalf("SaveReviewReport: %v", err)
	}
	reps, err := db.ListReviewReports(10)
	if err != nil || len(reps) != 1 {
		t.Fatalf("ListReviewReports: %+v err=%v", reps, err)
	}
}

func TestTradeReviewDailyWeeklyMonthly(t *testing.T) {
	dir := t.TempDir()
	cfgMgr, err := config.NewManager(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	// Disable AI so deterministic quantitative review path is tested cleanly offline
	_ = cfgMgr.Update(func(c *config.Config) {
		c.OpenAIBaseURL = ""
		c.OpenAIAPIKey = ""
	})
	db, err := storage.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	acc, err := db.GetOrCreateLiveAccount(storage.BrokerHKLiveAccountName, "100000.000000", "hk02800")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 24, 16, 15, 0, 0, time.Local)
	decID, err := db.InsertLiveDecision(storage.LiveDecision{
		AccountID: acc.ID,
		BarTime:   "2026-12-24 10:30",
		Model:     "deepseek",
		Action:    "BUY",
		Symbol:    "hk00857",
		Status:    "filled",
		Reason:    "油气趋势启动",
		Monologue: "中国石油放量站上VWAP，买1手2000股。",
		CreatedAt: now.Add(-5 * time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.ExecuteLiveFillTx(storage.LiveFillTxInput{
		AccountID:      acc.ID,
		DecisionID:     decID,
		NewCash:        "80562.900000",
		PositionSymbol: "hk00857",
		NewShares:      "2000.000000",
		NewAvgCost:     "9.718550",
		Trade: storage.LiveTrade{
			AccountID:   acc.ID,
			DecisionID:  decID,
			Side:        "BUY",
			Symbol:      "hk00857",
			Shares:      "2000.000000",
			FillPrice:   "9.700000",
			NotionalUSD: "19400.000000",
			FeeUSD:      "37.100000",
			RealizedPnL: "0.000000",
			CashAfter:   "80562.900000",
			ExecutedAt:  now.Add(-5 * time.Hour),
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	eng := NewEngine(cfgMgr, db, nil)
	for _, kind := range []string{"daily", "weekly", "monthly"} {
		rep, err := eng.GenerateTradeReview(context.Background(), kind, now, nil)
		if err != nil {
			t.Fatalf("GenerateTradeReview(%s): %v", kind, err)
		}
		if rep.ID <= 0 || rep.Kind != kind {
			t.Fatalf("unexpected report metadata: %+v", rep)
		}
		if !strings.Contains(rep.Content, "00857.HK") || !strings.Contains(rep.Content, "37.10") {
			t.Fatalf("expected real trade & fee in %s report, got:\n%s", kind, rep.Content)
		}
	}

	if !IsLastWeekdayOfMonth(time.Date(2026, 12, 31, 16, 0, 0, 0, time.Local)) {
		t.Fatalf("2026-12-31 (Thu) must be last weekday of month")
	}
	if IsLastWeekdayOfMonth(time.Date(2026, 12, 24, 16, 0, 0, 0, time.Local)) {
		t.Fatalf("2026-12-24 must not be last weekday of month")
	}
}
