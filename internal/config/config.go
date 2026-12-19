package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	DefaultOpenAIBaseURL = "https://api.openai.com/v1"
	DefaultMagpieBaseURL = "http://127.0.0.1:3425/v1"
	DefaultFastModel     = "gpt-4.1-mini"
	DefaultDeepModel     = "gpt-4o"
)

// DefaultLiveWatchlist returns the default US stocks pool for the $100 AI live trading room.
func DefaultLiveWatchlist() []string {
	return []string{"usNVDA", "usAAPL", "usTSLA", "usMSFT", "usMETA", "usAMZN", "usAMD", "usPLTR"}
}

// Config holds all application settings.
// AI uses a single unified OpenAI Responses API configuration (compatible with OpenAI official & Magpie gateway).
type Config struct {
	// Unified AI settings (OpenAI Responses API protocol)
	OpenAIBaseURL string `json:"openai_base_url"`
	OpenAIAPIKey  string `json:"openai_api_key"`
	FastModel     string `json:"fast_model"`
	DeepModel     string `json:"deep_model"`
	MaxTokens     int    `json:"max_tokens"`

	// UI & Market settings
	Theme          string `json:"theme"`           // "dark" | "light"
	ColorScheme    string `json:"color_scheme"`    // "cn" (红涨绿跌) | "us" (绿涨红跌)
	RefreshSeconds int    `json:"refresh_seconds"` // Quote polling interval during market hours
	NotifyEnabled  bool   `json:"notify_enabled"`  // Native desktop notifications
	PrivacyMode    bool   `json:"privacy_mode"`    // Mask sensitive holdings, cost, shares & PnL by default
	DataDir        string `json:"data_dir"`        // SQLite & cache directory

	// Webhook bot notifications (Feishu / DingTalk)
	FeishuWebhook   string `json:"feishu_webhook"`
	FeishuSecret    string `json:"feishu_secret"`
	DingTalkWebhook string `json:"dingtalk_webhook"`
	DingTalkSecret  string `json:"dingtalk_secret"`

	// AI Live Trading (Longbridge OpenAPI + simulated matching risk params)
	LongbridgeAppKey      string   `json:"longbridge_app_key"`
	LongbridgeAppSecret   string   `json:"longbridge_app_secret"`
	LongbridgeAccessToken string   `json:"longbridge_access_token"`
	LiveInitialCash       float64  `json:"live_initial_cash"`
	LiveIntervalMinutes   int      `json:"live_interval_minutes"`
	LiveStaleSeconds      int      `json:"live_stale_seconds"`
	LiveSlippageBps       float64  `json:"live_slippage_bps"`
	LiveFeeRate           float64  `json:"live_fee_rate"`
	LiveMaxPositionPct    float64  `json:"live_max_position_pct"`
	LiveWatchlist         []string `json:"live_watchlist"`
	LiveBenchmark         string   `json:"live_benchmark"`
}

// Default returns sensible out-of-the-box defaults.
func Default() Config {
	dataDir := defaultDataDir()
	return Config{
		OpenAIBaseURL:       DefaultOpenAIBaseURL,
		FastModel:           DefaultFastModel,
		DeepModel:           DefaultDeepModel,
		MaxTokens:           8192,
		Theme:               "dark",
		ColorScheme:         "cn",
		RefreshSeconds:      5,
		NotifyEnabled:       true,
		PrivacyMode:         true,
		DataDir:             dataDir,
		LiveInitialCash:     100.0,
		LiveIntervalMinutes: 5,
		LiveStaleSeconds:    30,
		LiveSlippageBps:     5.0,
		LiveFeeRate:         0.0005,
		LiveMaxPositionPct:  35.0,
		LiveWatchlist:       DefaultLiveWatchlist(),
		LiveBenchmark:       "usQQQ",
	}
}

// IsLocalGateway reports whether OpenAIBaseURL points to a local loopback gateway (e.g. Magpie).
func (c Config) IsLocalGateway() bool {
	u := strings.ToLower(strings.TrimSpace(c.OpenAIBaseURL))
	return strings.Contains(u, "://127.0.0.1") || strings.Contains(u, "://localhost") || strings.Contains(u, "://[::1]")
}

// IsAIConfigured reports whether the unified OpenAI Responses endpoint is ready to accept requests.
// Local loopback gateways (e.g. Magpie) require no API key.
func (c Config) IsAIConfigured() bool {
	if strings.TrimSpace(c.OpenAIAPIKey) != "" {
		return true
	}
	return c.IsLocalGateway()
}

// AIProviderDisplayName returns a concise human-readable label for the active AI endpoint.
func (c Config) AIProviderDisplayName() string {
	if c.IsLocalGateway() {
		return "Magpie · Responses"
	}
	return "OpenAI Responses"
}

// IsLongbridgeConfigured reports whether Longbridge OpenAPI credentials are present.
func (c Config) IsLongbridgeConfigured() bool {
	return strings.TrimSpace(c.LongbridgeAppKey) != "" &&
		strings.TrimSpace(c.LongbridgeAppSecret) != "" &&
		strings.TrimSpace(c.LongbridgeAccessToken) != ""
}

// IsOpenAIConfigured reports whether the OpenAI Responses endpoint is configured.
func (c Config) IsOpenAIConfigured() bool {
	return c.IsAIConfigured()
}

func defaultConfigDir() string {
	if dir, err := os.UserConfigDir(); err == nil && dir != "" {
		return filepath.Join(dir, "CortexGo")
	}
	return filepath.Join(".", ".cortexgo")
}

func defaultDataDir() string {
	return filepath.Join(defaultConfigDir(), "data")
}

// Manager provides thread-safe config load/save.
type Manager struct {
	mu   sync.RWMutex
	path string
	cfg  Config
}

// NewManager loads config from disk (or creates defaults if missing).
func NewManager(path string) (*Manager, error) {
	if path == "" {
		path = filepath.Join(defaultConfigDir(), "config.json")
	}
	m := &Manager{
		path: path,
		cfg:  Default(),
	}
	if err := m.load(); err != nil {
		return nil, err
	}
	return m, nil
}

// legacyFields supports seamless one-way migration from older config.json files.
type legacyFields struct {
	AIProvider      string `json:"ai_provider"`
	MagpieBaseURL   string `json:"magpie_base_url"`
	MagpieAPIKey    string `json:"magpie_api_key"`
	DeepSeekBaseURL string `json:"deepseek_base_url"`
	DeepSeekAPIKey  string `json:"deepseek_api_key"`
	OpenAIModel     string `json:"openai_model"`
}

func (m *Manager) load() error {
	data, err := os.ReadFile(m.path)
	if err != nil {
		if os.IsNotExist(err) {
			m.applyEnv()
			return m.saveLocked()
		}
		return err
	}
	cfg := Default()
	if err := json.Unmarshal(data, &cfg); err != nil {
		return err
	}

	// Migrate legacy Magpie / DeepSeek fields into unified OpenAI Responses config if needed
	var leg legacyFields
	_ = json.Unmarshal(data, &leg)
	if cfg.OpenAIAPIKey == "" && (cfg.OpenAIBaseURL == "" || cfg.OpenAIBaseURL == DefaultOpenAIBaseURL) {
		if leg.AIProvider == "magpie" && strings.TrimSpace(leg.MagpieBaseURL) != "" {
			cfg.OpenAIBaseURL = strings.TrimSpace(leg.MagpieBaseURL)
			cfg.OpenAIAPIKey = strings.TrimSpace(leg.MagpieAPIKey)
		} else if strings.TrimSpace(leg.DeepSeekAPIKey) != "" {
			cfg.OpenAIAPIKey = strings.TrimSpace(leg.DeepSeekAPIKey)
			if strings.TrimSpace(leg.DeepSeekBaseURL) != "" {
				cfg.OpenAIBaseURL = strings.TrimSpace(leg.DeepSeekBaseURL)
			}
		}
	}
	if strings.TrimSpace(leg.OpenAIModel) != "" && cfg.FastModel == DefaultFastModel {
		cfg.FastModel = strings.TrimSpace(leg.OpenAIModel)
	}

	m.cfg = normalize(cfg)
	m.applyEnv()
	return nil
}

func (m *Manager) applyEnv() {
	if m.cfg.OpenAIAPIKey == "" {
		if v := strings.TrimSpace(os.Getenv("OPENAI_API_KEY")); v != "" {
			m.cfg.OpenAIAPIKey = v
		} else if v := strings.TrimSpace(os.Getenv("MAGPIE_API_KEY")); v != "" {
			m.cfg.OpenAIAPIKey = v
		}
	}
	if m.cfg.OpenAIBaseURL == DefaultOpenAIBaseURL {
		if v := strings.TrimSpace(os.Getenv("OPENAI_BASE_URL")); v != "" {
			m.cfg.OpenAIBaseURL = v
		} else if v := strings.TrimSpace(os.Getenv("MAGPIE_BASE_URL")); v != "" {
			m.cfg.OpenAIBaseURL = v
		} else if addr := strings.TrimSpace(os.Getenv("MAGPIE_ADDR")); addr != "" {
			if !strings.HasPrefix(addr, "http://") && !strings.HasPrefix(addr, "https://") {
				addr = "http://" + addr
			}
			m.cfg.OpenAIBaseURL = strings.TrimRight(addr, "/") + "/v1"
		}
	}
	if v := strings.TrimSpace(os.Getenv("OPENAI_MODEL")); v != "" && m.cfg.FastModel == DefaultFastModel {
		m.cfg.FastModel = v
	}

	if m.cfg.LongbridgeAppKey == "" {
		if v := strings.TrimSpace(os.Getenv("LONGPORT_APP_KEY")); v != "" {
			m.cfg.LongbridgeAppKey = v
		} else if v := strings.TrimSpace(os.Getenv("LONGBRIDGE_APP_KEY")); v != "" {
			m.cfg.LongbridgeAppKey = v
		}
	}
	if m.cfg.LongbridgeAppSecret == "" {
		if v := strings.TrimSpace(os.Getenv("LONGPORT_APP_SECRET")); v != "" {
			m.cfg.LongbridgeAppSecret = v
		} else if v := strings.TrimSpace(os.Getenv("LONGBRIDGE_APP_SECRET")); v != "" {
			m.cfg.LongbridgeAppSecret = v
		}
	}
	if m.cfg.LongbridgeAccessToken == "" {
		if v := strings.TrimSpace(os.Getenv("LONGPORT_ACCESS_TOKEN")); v != "" {
			m.cfg.LongbridgeAccessToken = v
		} else if v := strings.TrimSpace(os.Getenv("LONGBRIDGE_ACCESS_TOKEN")); v != "" {
			m.cfg.LongbridgeAccessToken = v
		}
	}
}

func normalize(cfg Config) Config {
	if strings.TrimSpace(cfg.OpenAIBaseURL) == "" {
		cfg.OpenAIBaseURL = DefaultOpenAIBaseURL
	}
	if strings.TrimSpace(cfg.FastModel) == "" {
		cfg.FastModel = DefaultFastModel
	}
	if strings.TrimSpace(cfg.DeepModel) == "" {
		cfg.DeepModel = DefaultDeepModel
	}
	if cfg.MaxTokens <= 0 {
		cfg.MaxTokens = 8192
	}
	if cfg.Theme != "light" && cfg.Theme != "dark" {
		cfg.Theme = "dark"
	}
	if cfg.ColorScheme != "cn" && cfg.ColorScheme != "us" {
		cfg.ColorScheme = "cn"
	}
	if cfg.RefreshSeconds < 3 {
		cfg.RefreshSeconds = 5
	}
	if cfg.DataDir == "" {
		cfg.DataDir = defaultDataDir()
	}
	if cfg.LiveInitialCash <= 0 {
		cfg.LiveInitialCash = 100.0
	}
	if cfg.LiveIntervalMinutes < 1 {
		cfg.LiveIntervalMinutes = 5
	}
	if cfg.LiveStaleSeconds < 5 {
		cfg.LiveStaleSeconds = 30
	}
	if cfg.LiveSlippageBps < 0 {
		cfg.LiveSlippageBps = 5.0
	}
	if cfg.LiveFeeRate < 0 {
		cfg.LiveFeeRate = 0.0005
	}
	if cfg.LiveMaxPositionPct <= 0 || cfg.LiveMaxPositionPct > 100 {
		cfg.LiveMaxPositionPct = 35.0
	}
	if len(cfg.LiveWatchlist) == 0 {
		cfg.LiveWatchlist = DefaultLiveWatchlist()
	}
	if strings.TrimSpace(cfg.LiveBenchmark) == "" {
		cfg.LiveBenchmark = "usQQQ"
	}
	return cfg
}

// Get returns a snapshot of the current config.
func (m *Manager) Get() Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg
}

// Path returns the config file path.
func (m *Manager) Path() string {
	return m.path
}

// Update replaces and persists the config.
func (m *Manager) Update(fn func(*Config)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	next := m.cfg
	fn(&next)
	m.cfg = normalize(next)
	return m.saveLocked()
}

func (m *Manager) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(m.path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(m.cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(m.path, data, 0o600)
}
