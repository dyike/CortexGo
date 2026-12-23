package main

import (
	"path/filepath"
	"testing"

	"github.com/dyike/keel/ui/el"
	"github.com/dyike/keel/ui/window"

	"github.com/dyike/CortexGo/internal/app"
	"github.com/dyike/CortexGo/internal/config"
	"github.com/dyike/CortexGo/internal/market"
	"github.com/dyike/CortexGo/internal/storage"
)

func TestAppHeadlessRenderAllPages(t *testing.T) {
	tmp := t.TempDir()
	cfgMgr, err := config.NewManager(filepath.Join(tmp, "config.json"))
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	db, err := storage.Open(":memory:")
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	defer db.Close()

	application := app.New(cfgMgr, db, market.NewService())
	defer application.Close()

	w := window.OpenHeadless(window.Options{
		Title:   "CortexGo Test",
		Width:   1280,
		Height:  820,
		Content: el.Root(application),
	})
	defer w.Close()

	pages := []string{"watchlist", "kline", "market", "agent", "monitor", "trading", "livetrade", "settings"}
	for _, id := range pages {
		application.SelectPage(id)
		pngBytes, err := w.Screenshot()
		if err != nil {
			t.Fatalf("Screenshot(%s): %v", id, err)
		}
		if len(pngBytes) < 1024 {
			t.Fatalf("expected valid PNG screenshot for %s, got %d bytes", id, len(pngBytes))
		}
	}
}
