package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/dyike/keel/native/tray"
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

func TestSystemTrayMenuAndIcon(t *testing.T) {
	for _, tpl := range []bool{false, true} {
		img := buildTrayIcon(tpl)
		if img == nil || img.Bounds().Dx() != 64 || img.Bounds().Dy() != 64 {
			t.Fatalf("unexpected tray icon bounds for template=%v: %v", tpl, img)
		}
	}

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

	tc := &trayController{
		application: application,
		openWindow:  func(string) {},
		stopCh:      make(chan struct{}),
	}
	items := tc.buildMenu()
	if len(items) < 6 {
		t.Fatalf("expected rich tray menu, got %d items", len(items))
	}

	seen := make(map[string]bool)
	var walk func([]tray.MenuItem)
	walk = func(list []tray.MenuItem) {
		for _, it := range list {
			if it.Separator {
				continue
			}
			if strings.TrimSpace(it.Title) == "" {
				t.Fatalf("empty tray menu title for id=%q", it.ID)
			}
			if it.ID != "" {
				if seen[it.ID] {
					t.Fatalf("duplicate tray menu id %q", it.ID)
				}
				seen[it.ID] = true
			}
			walk(it.Children)
		}
	}
	walk(items)
	for _, req := range []string{"status", "show", "page.livetrade", "live.auto", "privacy", "settings", "quit"} {
		if !seen[req] {
			t.Fatalf("missing required tray menu item %q", req)
		}
	}
}
