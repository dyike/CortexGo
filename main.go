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
	startPage := flag.String("page", "", "optional initial page ID to open")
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
	if *startPage != "" {
		application.SelectPage(*startPage)
	}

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

	if window.NativeApplicationMenu() {
		_ = window.SetApplicationMenu(
			window.MenuItem{
				Title: "CortexGo",
				Role:  window.MenuApplication,
				Children: []window.MenuItem{
					{
						ID:       "app.settings",
						Title:    "设置…",
						Shortcut: "Cmd+,",
						OnSelect: func() { application.SelectPage("settings") },
					},
					{Separator: true},
					{
						ID:       "app.quit",
						Title:    "退出 CortexGo",
						Shortcut: "Cmd+Q",
						OnSelect: window.Quit,
					},
				},
			},
			window.MenuItem{
				Title: "编辑",
				Role:  window.MenuEdit,
				Children: []window.MenuItem{
					{Title: "撤销", Shortcut: "Cmd+Z", Action: window.MenuUndo},
					{Title: "重做", Shortcut: "Shift+Cmd+Z", Action: window.MenuRedo},
					{Separator: true},
					{Title: "剪切", Shortcut: "Cmd+X", Action: window.MenuCut},
					{Title: "复制", Shortcut: "Cmd+C", Action: window.MenuCopy},
					{Title: "粘贴", Shortcut: "Cmd+V", Action: window.MenuPaste},
					{Title: "全选", Shortcut: "Cmd+A", Action: window.MenuSelectAll},
				},
			},
		)
	}

	window.Open(opts)
	window.Main()
}
