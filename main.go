package main

import (
	"flag"
	"log"
	"os"
	"path/filepath"

	"github.com/dyike/keel/ui/el"
	"github.com/dyike/keel/ui/kit"
	"github.com/dyike/keel/ui/window"

	"github.com/dyike/CortexGo/internal/app"
	"github.com/dyike/CortexGo/internal/config"
	"github.com/dyike/CortexGo/internal/market"
	"github.com/dyike/CortexGo/internal/storage"
)

func main() {
	screenshot := flag.String("screenshot", "", "render a headless screenshot PNG and exit")
	configPath := flag.String("config", "", "optional path to config.json")
	flag.Parse()

	cfgMgr, err := config.NewManager(*configPath)
	if err != nil {
		log.Fatalf("init config: %v", err)
	}
	dbPath := filepath.Join(cfgMgr.Get().DataDir, "cortexgo.db")
	db, err := storage.Open(dbPath)
	if err != nil {
		log.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()

	marketSvc := market.NewService()
	application := app.New(cfgMgr, db, marketSvc)
	defer application.Close()

	opts := window.Options{
		Title:               "CortexGo · DeepSeek AI 股票投研终端",
		Width:               1280,
		Height:              820,
		MinWidth:            820,
		MinHeight:           540,
		Frameless:           true,
		NativeTrafficLights: true,
		TrafficLightLayout: &window.TrafficLightLayout{
			Height:  kit.AppShellTitleBarHeight,
			Left:    16,
			Spacing: 20,
		},
		Content: el.Root(application),
	}

	if *screenshot != "" {
		w := window.OpenHeadless(opts)
		defer w.Close()
		pngBytes, err := w.Screenshot()
		if err != nil {
			log.Fatalf("screenshot: %v", err)
		}
		if err := os.WriteFile(*screenshot, pngBytes, 0o644); err != nil {
			log.Fatalf("write screenshot: %v", err)
		}
		return
	}

	window.Open(opts)
	window.Main()
}
