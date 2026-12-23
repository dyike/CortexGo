package livetrade

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/dyike/CortexGo/internal/config"
	"github.com/dyike/CortexGo/internal/storage"
)

func TestNextDecisionTime(t *testing.T) {
	for _, tc := range []struct{ now, next string }{
		{"2026-12-18 09:29", "2026-12-18 09:35:03"},
		{"2026-12-18 09:30", "2026-12-18 09:35:03"},
		{"2026-12-18 15:54", "2026-12-18 15:55:03"},
		{"2026-12-18 15:55", "2026-12-21 09:35:03"},
		{"2026-12-19 11:00", "2026-12-21 09:35:03"},
		{"2026-04-03 10:00", "2026-04-06 09:35:03"},
		{"2026-07-03 12:00", "2026-07-06 09:35:03"},
		{"2026-11-26 10:00", "2026-11-27 09:35:03"},
		{"2026-11-27 13:00", "2026-11-30 09:35:03"},
		{"2026-12-24 13:00", "2026-12-28 09:35:03"},
		{"2027-12-31 10:00", "2027-12-31 10:05:03"},
	} {
		now, err := time.ParseInLocation("2006-01-02 15:04", tc.now, newYork)
		if err != nil {
			t.Fatal(err)
		}
		got := nextDecisionTime(now.UTC(), 5).In(newYork).Format(time.DateTime)
		if got != tc.next {
			t.Errorf("%s: got %s, want %s", tc.now, got, tc.next)
		}
	}
	friday := time.Date(2026, 3, 6, 21, 0, 0, 0, time.UTC)
	if got := nextDecisionTime(friday, 5).UTC(); got != time.Date(2026, 3, 9, 13, 35, 3, 0, time.UTC) {
		t.Errorf("DST weekend: %v", got)
	}
}

func TestRoomClosesAndResumes(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.NewManager(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	db, err := storage.Open(filepath.Join(dir, "live.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	feed := &mockFeed{}
	// A nil provider makes any unexpected model request fail the test.
	e := NewEngineWithDeps(cfg, db, nil, feed, nil)
	defer e.Close()
	closeAt := time.Date(2026, 12, 18, 16, 0, 0, 0, newYork)
	now := closeAt.Add(-time.Second)
	e.now = func() time.Time { return now }
	if err := e.StartFeed(); err != nil {
		t.Fatal(err)
	}
	feed.onBars = func() { now = closeAt }
	if _, err = e.RunDecisionCycle(context.Background()); err != ErrMarketClosed {
		t.Fatalf("crossed close: %v", err)
	}
	e.syncSession()
	if err = e.StartFeed(); err != ErrMarketClosed {
		t.Fatalf("feed: %v", err)
	}
	if err = e.StartAuto(); err != ErrMarketClosed {
		t.Fatalf("auto: %v", err)
	}
	if _, err = e.RunDecisionCycle(context.Background()); err != ErrMarketClosed {
		t.Fatalf("manual: %v", err)
	}
	snap := e.SnapshotState()
	if !snap.MarketClosed || snap.FeedStatus.Connected || snap.Deciding || len(snap.Decisions) != 0 || len(snap.EquityPoints) != 0 {
		t.Fatal("closed room should be idle with unchanged ledger")
	}
	now = snap.SessionOpen
	e.syncSession()
	if snap = e.SnapshotState(); snap.MarketClosed || !snap.FeedStatus.Connected || snap.AutoRunning {
		t.Fatal("only the feed should resume")
	}
}

func TestHKEXSessionsAndLunchBreak(t *testing.T) {
	for _, tc := range []struct {
		now       string
		wantPhase string
		wantOpen  string
		wantClose string
		wantNext  string
	}{
		{"2026-12-23 08:50", "closed", "2026-12-23 09:30", "2026-12-23 12:00", "2026-12-23 09:35:03"},
		{"2026-12-23 09:35", "open_drive", "2026-12-23 09:30", "2026-12-23 12:00", "2026-12-23 09:40:03"},
		{"2026-12-23 10:15", "morning_session", "2026-12-23 09:30", "2026-12-23 12:00", "2026-12-23 10:20:03"},
		{"2026-12-23 11:56", "morning_session", "2026-12-23 09:30", "2026-12-23 12:00", "2026-12-23 13:05:03"},
		{"2026-12-23 12:15", "lunch_break", "2026-12-23 13:00", "2026-12-23 16:00", "2026-12-23 13:05:03"},
		{"2026-12-23 13:05", "afternoon_open", "2026-12-23 13:00", "2026-12-23 16:00", "2026-12-23 13:10:03"},
		{"2026-12-23 14:20", "afternoon_session", "2026-12-23 13:00", "2026-12-23 16:00", "2026-12-23 14:25:03"},
		{"2026-12-23 15:50", "closing_bell", "2026-12-23 13:00", "2026-12-23 16:00", "2026-12-23 15:55:03"},
		{"2026-12-23 16:05", "closed", "2026-12-24 09:30", "2026-12-24 12:00", "2026-12-24 09:35:03"},
		// Dec 24 is half-day (morning only); Dec 25-26 Christmas + Dec 27 Sun -> Dec 28 09:30
		{"2026-12-24 12:05", "closed", "2026-12-28 09:30", "2026-12-28 12:00", "2026-12-28 09:35:03"},
	} {
		now, err := time.ParseInLocation("2006-01-02 15:04", tc.now, hongKong)
		if err != nil {
			t.Fatal(err)
		}
		open, close := sessionAtForMarket("hk", now)
		phase, _, _, _ := sessionPhaseForMarket("hk", now)
		next := nextDecisionTimeForMarket("hk", now, 5)
		if phase != tc.wantPhase {
			t.Errorf("%s: phase=%s want %s", tc.now, phase, tc.wantPhase)
		}
		if got := open.In(hongKong).Format("2006-01-02 15:04"); got != tc.wantOpen {
			t.Errorf("%s: open=%s want %s", tc.now, got, tc.wantOpen)
		}
		if got := close.In(hongKong).Format("2006-01-02 15:04"); got != tc.wantClose {
			t.Errorf("%s: close=%s want %s", tc.now, got, tc.wantClose)
		}
		if got := next.In(hongKong).Format(time.DateTime); got != tc.wantNext {
			t.Errorf("%s: next=%s want %s", tc.now, got, tc.wantNext)
		}
	}
}

func TestResolveLiveMarketAuto(t *testing.T) {
	cases := []struct {
		hkt  string
		pref string
		want string
	}{
		{"2026-12-23 05:10", "auto", "hk"}, // US just closed -> HK opens next (09:30)
		{"2026-12-23 09:00", "auto", "hk"}, // HK pre-open
		{"2026-12-23 10:30", "auto", "hk"}, // HK morning session
		{"2026-12-23 12:30", "auto", "hk"}, // HK lunch break -> stay on HK
		{"2026-12-23 14:30", "auto", "hk"}, // HK afternoon session
		{"2026-12-23 16:05", "auto", "us"}, // HK just closed -> US opens next (22:30)
		{"2026-12-23 23:00", "auto", "us"}, // US regular session
		{"2026-12-24 03:30", "auto", "us"}, // US late session
		{"2026-12-23 10:30", "us", "us"},   // Manual override US
		{"2026-12-23 23:00", "hk", "hk"},   // Manual override HK
	}
	for _, tc := range cases {
		now, err := time.ParseInLocation("2006-01-02 15:04", tc.hkt, hongKong)
		if err != nil {
			t.Fatal(err)
		}
		if got := ResolveLiveMarket(tc.pref, now); got != tc.want {
			t.Errorf("ResolveLiveMarket(%q, %s HKT) = %q, want %q", tc.pref, tc.hkt, got, tc.want)
		}
	}
}
