package storage

import (
	"testing"
)

func TestDBWatchlistAndChat(t *testing.T) {
	db, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	items, err := db.ListWatchlist()
	if err != nil {
		t.Fatalf("ListWatchlist: %v", err)
	}
	if len(items) == 0 {
		t.Fatalf("expected seeded watchlist items")
	}

	if err := db.UpsertWatchItem(WatchItem{
		Symbol:    "sz000001",
		Name:      "平安银行",
		Market:    "CN",
		GroupName: "银行",
		CostPrice: 10.5,
		Shares:    1000,
	}); err != nil {
		t.Fatalf("UpsertWatchItem: %v", err)
	}

	if err := db.DeleteWatchItem("sz000001"); err != nil {
		t.Fatalf("DeleteWatchItem: %v", err)
	}

	if err := db.SaveChatSession(ChatSession{
		ID:     "sess-1",
		Title:  "贵州茅台诊股",
		Mode:   "react",
		Model:  "deepseek-flash",
		Symbol: "sh600519",
	}); err != nil {
		t.Fatalf("SaveChatSession: %v", err)
	}

	if _, err := db.AppendChatMessage(ChatMessage{
		SessionID: "sess-1",
		Role:      "user",
		Content:   "分析一下茅台",
	}); err != nil {
		t.Fatalf("AppendChatMessage: %v", err)
	}

	msgs, err := db.ListChatMessages("sess-1")
	if err != nil || len(msgs) != 1 || msgs[0].Content != "分析一下茅台" {
		t.Fatalf("ListChatMessages got %+v, err=%v", msgs, err)
	}
}
