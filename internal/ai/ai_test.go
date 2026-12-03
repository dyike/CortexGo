package ai

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/openmodu/modu/pkg/agent"
	"github.com/openmodu/modu/pkg/types"

	"github.com/dyike/CortexGo/internal/config"
	"github.com/dyike/CortexGo/internal/market"
	"github.com/dyike/CortexGo/internal/storage"
)

func TestRegisterDeepSeekRequiresKey(t *testing.T) {
	cfg := config.Default()
	if _, err := RegisterDeepSeek(cfg, ""); err == nil {
		t.Fatalf("expected error when API key is empty")
	}

	cfg.DeepSeekAPIKey = "sk-test-dummy"
	m, err := RegisterDeepSeek(cfg, "")
	if err != nil {
		t.Fatalf("RegisterDeepSeek: %v", err)
	}
	if m.ID != config.DefaultFastModel || m.ProviderID != "deepseek" {
		t.Fatalf("unexpected model: %+v", m)
	}
}

func TestRegisterMagpieAllowsNoKey(t *testing.T) {
	cfg := config.Default()
	cfg.AIProvider = config.AIProviderMagpie
	cfg.MagpieBaseURL = "http://127.0.0.1:3425/v1"
	cfg.MagpieAPIKey = ""
	cfg.FastModel = "group/smart-split"

	if !cfg.IsAIConfigured() {
		t.Fatalf("expected Magpie config without key to report IsAIConfigured() == true")
	}

	m, err := RegisterProvider(cfg, "")
	if err != nil {
		t.Fatalf("RegisterProvider(magpie): %v", err)
	}
	if m.ID != "group/smart-split" || m.ProviderID != ProviderNameMagpie {
		t.Fatalf("unexpected model: %+v", m)
	}
}

func TestNormalizeMagpieBaseURL(t *testing.T) {
	cases := map[string]string{
		"":                           config.DefaultMagpieBaseURL,
		"127.0.0.1:3425":             "http://127.0.0.1:3425/v1",
		"http://127.0.0.1:3425/":     "http://127.0.0.1:3425/v1",
		"http://127.0.0.1:3425/v1/":  "http://127.0.0.1:3425/v1",
		"https://gw.example.com":     "https://gw.example.com/v1",
		"https://gw.example.com/v1":  "https://gw.example.com/v1",
	}
	for in, want := range cases {
		if got := NormalizeMagpieBaseURL(in); got != want {
			t.Errorf("NormalizeMagpieBaseURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFetchMagpieModels(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"group/smart-split","display_name":"Smart Split","reasoning":true,"tool_call":true},{"id":"deepseek/deepseek-flash","display_name":"DeepSeek Flash","tool_call":true}]}`))
	}))
	defer srv.Close()

	models, err := FetchMagpieModels(context.Background(), srv.URL, "mgp-test-key")
	if err != nil {
		t.Fatalf("FetchMagpieModels: %v", err)
	}
	if gotAuth != "Bearer mgp-test-key" {
		t.Fatalf("expected Bearer auth header, got %q", gotAuth)
	}
	if len(models) != 2 || models[0].ID != "group/smart-split" || models[1].ID != "deepseek/deepseek-flash" {
		t.Fatalf("unexpected models: %+v", models)
	}
}

func TestReadMagpieGatewayFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "gateway.json")
	if err := os.WriteFile(p, []byte(`{"addr":"127.0.0.1:4321","pid":123,"serves":"app","version":"0.1.999"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	info, ok := readMagpieGatewayFile(p)
	if !ok {
		t.Fatalf("expected gateway file to be parsed")
	}
	if info.BaseURL != "http://127.0.0.1:4321/v1" || info.Version != "0.1.999" {
		t.Fatalf("unexpected gateway info: %+v", info)
	}
}

func TestMessagePartTimelineOrderAndPersistence(t *testing.T) {
	rec := &partRecorder{}
	rec.appendText(PartKindThinking, "先查")
	rec.appendText(PartKindThinking, "行情")
	rec.appendText(PartKindText, "好的，先查实时行情。")
	rec.startTool("get_realtime_quote", `{"symbol":"sh600519"}`)
	rec.endTool("get_realtime_quote", "1500.00", false)
	rec.appendText(PartKindText, "当前报价 1500。")

	parts, traces, reasoning, text := rec.snapshot()
	if len(parts) != 4 {
		t.Fatalf("expected 4 ordered parts, got %d: %+v", len(parts), parts)
	}
	if parts[0].Kind != PartKindThinking || parts[0].Text != "先查行情" {
		t.Fatalf("part[0] mismatch: %+v", parts[0])
	}
	if parts[1].Kind != PartKindText || parts[1].Text != "好的，先查实时行情。" {
		t.Fatalf("part[1] mismatch: %+v", parts[1])
	}
	if parts[2].Kind != PartKindTool || parts[2].Tool == nil || !parts[2].Tool.Done || parts[2].Tool.Result != "1500.00" {
		t.Fatalf("part[2] mismatch: %+v", parts[2])
	}
	if parts[3].Kind != PartKindText || parts[3].Text != "当前报价 1500。" {
		t.Fatalf("part[3] mismatch: %+v", parts[3])
	}
	if len(traces) != 1 || reasoning != "先查行情" || text != "好的，先查实时行情。\n\n当前报价 1500。" {
		t.Fatalf("unexpected snapshot: traces=%+v reasoning=%q text=%q", traces, reasoning, text)
	}

	raw := MarshalMessageMeta(parts)
	restored := ParseMessageMeta(raw, reasoning, text)
	if len(restored) != 4 || restored[2].Kind != PartKindTool || restored[3].Text != "当前报价 1500。" {
		t.Fatalf("round-trip restore mismatch: %+v", restored)
	}

	// Legacy []ToolTrace fallback
	legacy := ParseMessageMeta(`[{"name":"get_quote","done":true}]`, "old reason", "old body")
	if len(legacy) != 3 || legacy[0].Kind != PartKindTool || legacy[1].Kind != PartKindThinking || legacy[2].Kind != PartKindText {
		t.Fatalf("legacy parse mismatch: %+v", legacy)
	}
}

func TestLiveMagpieGateway(t *testing.T) {
	if os.Getenv("CORTEX_LIVE_MAGPIE") != "1" {
		t.Skip("set CORTEX_LIVE_MAGPIE=1 to run live Magpie gateway check")
	}
	info, ok := DiscoverMagpieGateway()
	if !ok {
		t.Fatalf("DiscoverMagpieGateway returned false")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	models, err := FetchMagpieModels(ctx, info.BaseURL, "")
	if err != nil {
		t.Fatalf("FetchMagpieModels(%s): %v", info.BaseURL, err)
	}
	if len(models) == 0 {
		t.Fatalf("expected at least 1 model from Magpie")
	}
	t.Logf("Discovered Magpie %s (%s) with %d models", info.Version, info.BaseURL, len(models))

	cfg := config.Default()
	cfg.AIProvider = config.AIProviderMagpie
	cfg.MagpieBaseURL = info.BaseURL
	cfg.FastModel = config.DefaultMagpieFastModel
	model, err := RegisterProvider(cfg, cfg.FastModel)
	if err != nil {
		t.Fatalf("RegisterProvider: %v", err)
	}
	ag := agent.NewAgent(types.Config{
		InitialState: &types.State{
			SystemPrompt: "Reply with OK only.",
			Model:        model,
		},
	})
	var got string
	unsub := ag.Subscribe(func(ev types.Event) {
		if ev.Type == types.EventTypeMessageUpdate && ev.StreamEvent != nil && ev.StreamEvent.Type == types.EventTextDelta {
			got += ev.StreamEvent.Delta
		}
	})
	defer unsub()
	if err := ag.Prompt(ctx, "Say OK"); err != nil {
		t.Fatalf("ag.Prompt via Magpie: %v", err)
	}
	if got == "" {
		t.Fatalf("expected non-empty streamed response from Magpie")
	}
	t.Logf("Magpie streamed reply: %q", got)
}

func TestBuildStockTools(t *testing.T) {
	db, err := storage.Open(":memory:")
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	defer db.Close()

	tools := BuildStockTools(market.NewService(), db)
	if len(tools) != 11 {
		t.Fatalf("expected 11 stock tools, got %d", len(tools))
	}
	for _, tool := range tools {
		if tool.Name() == "" || tool.Description() == "" || tool.Parameters() == nil {
			t.Fatalf("invalid tool metadata: %s", tool.Name())
		}
	}
}
