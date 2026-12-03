package monitor

import (
	"testing"
	"time"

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
