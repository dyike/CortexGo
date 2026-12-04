package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	AIProviderDeepSeek = "deepseek"
	AIProviderMagpie   = "magpie"

	DefaultDeepSeekBaseURL = "https://api.deepseek.com/v1"
	DefaultMagpieBaseURL   = "http://127.0.0.1:3425/v1"
	DefaultFastModel       = "deepseek-flash"
	DefaultDeepModel       = "deepseek-v4-pro"
	DefaultMagpieFastModel = "deepseek/deepseek-flash"
	DefaultMagpieDeepModel = "deepseek/deepseek-v4-pro"
)

// Config holds all application settings.
type Config struct {
	// AI provider settings ("deepseek" | "magpie")
	AIProvider      string `json:"ai_provider"`
	DeepSeekAPIKey  string `json:"deepseek_api_key"`
	DeepSeekBaseURL string `json:"deepseek_base_url"`
	MagpieBaseURL   string `json:"magpie_base_url"`
	MagpieAPIKey    string `json:"magpie_api_key"`
	FastModel       string `json:"fast_model"`
	DeepModel       string `json:"deep_model"`
	MaxTokens       int    `json:"max_tokens"`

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
}

// Default returns sensible out-of-the-box defaults.
func Default() Config {
	dataDir := defaultDataDir()
	return Config{
		AIProvider:      AIProviderDeepSeek,
		DeepSeekBaseURL: DefaultDeepSeekBaseURL,
		MagpieBaseURL:   DefaultMagpieBaseURL,
		FastModel:       DefaultFastModel,
		DeepModel:       DefaultDeepModel,
		MaxTokens:       8192,
		Theme:           "dark",
		ColorScheme:     "cn",
		RefreshSeconds:  5,
		NotifyEnabled:   true,
		PrivacyMode:     true,
		DataDir:         dataDir,
	}
}

// IsAIConfigured reports whether the active AI provider is ready to accept requests.
// Local Magpie gateway requires no API key; DeepSeek direct requires DeepSeekAPIKey.
func (c Config) IsAIConfigured() bool {
	if c.AIProvider == AIProviderMagpie {
		return strings.TrimSpace(c.MagpieBaseURL) != ""
	}
	return strings.TrimSpace(c.DeepSeekAPIKey) != ""
}

// AIProviderDisplayName returns a concise human-readable label for the active provider.
func (c Config) AIProviderDisplayName() string {
	if c.AIProvider == AIProviderMagpie {
		return "Magpie"
	}
	return "DeepSeek"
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
	m.cfg = normalize(cfg)
	m.applyEnv()
	return nil
}

func (m *Manager) applyEnv() {
	if m.cfg.DeepSeekAPIKey == "" {
		if v := os.Getenv("DEEPSEEK_API_KEY"); v != "" {
			m.cfg.DeepSeekAPIKey = v
		}
	}
	if v := os.Getenv("DEEPSEEK_BASE_URL"); v != "" && m.cfg.DeepSeekBaseURL == DefaultDeepSeekBaseURL {
		m.cfg.DeepSeekBaseURL = v
	}
	if m.cfg.MagpieAPIKey == "" {
		if v := os.Getenv("MAGPIE_API_KEY"); v != "" {
			m.cfg.MagpieAPIKey = v
		}
	}
	if m.cfg.MagpieBaseURL == DefaultMagpieBaseURL {
		if v := strings.TrimSpace(os.Getenv("MAGPIE_BASE_URL")); v != "" {
			m.cfg.MagpieBaseURL = v
		} else if addr := strings.TrimSpace(os.Getenv("MAGPIE_ADDR")); addr != "" {
			if !strings.HasPrefix(addr, "http://") && !strings.HasPrefix(addr, "https://") {
				addr = "http://" + addr
			}
			m.cfg.MagpieBaseURL = strings.TrimRight(addr, "/") + "/v1"
		}
	}
}

func normalize(cfg Config) Config {
	if cfg.AIProvider != AIProviderMagpie && cfg.AIProvider != AIProviderDeepSeek {
		cfg.AIProvider = AIProviderDeepSeek
	}
	if cfg.DeepSeekBaseURL == "" {
		cfg.DeepSeekBaseURL = DefaultDeepSeekBaseURL
	}
	if cfg.MagpieBaseURL == "" {
		cfg.MagpieBaseURL = DefaultMagpieBaseURL
	}
	if cfg.FastModel == "" {
		if cfg.AIProvider == AIProviderMagpie {
			cfg.FastModel = DefaultMagpieFastModel
		} else {
			cfg.FastModel = DefaultFastModel
		}
	}
	if cfg.DeepModel == "" {
		if cfg.AIProvider == AIProviderMagpie {
			cfg.DeepModel = DefaultMagpieDeepModel
		} else {
			cfg.DeepModel = DefaultDeepModel
		}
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
