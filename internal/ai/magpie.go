package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dyike/CortexGo/internal/config"
)

// MagpieGatewayInfo describes a locally discovered Magpie gateway instance.
type MagpieGatewayInfo struct {
	Addr    string `json:"addr"`
	BaseURL string `json:"base_url"`
	Version string `json:"version"`
	Serves  string `json:"serves"`
	PID     int    `json:"pid"`
	Source  string `json:"source"`
}

// MagpieModel represents a model or routing group exposed by Magpie's /v1/models endpoint.
type MagpieModel struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	MagpieLabel string `json:"magpie_label"`
	OwnedBy     string `json:"owned_by"`
	Reasoning   bool   `json:"reasoning"`
	ToolCall    bool   `json:"tool_call"`
}

// NormalizeMagpieBaseURL normalizes a user-supplied Magpie address or URL into
// an OpenAI-compatible base URL ending in "/v1".
func NormalizeMagpieBaseURL(raw string) string {
	u := strings.TrimSpace(raw)
	if u == "" {
		return config.DefaultMagpieBaseURL
	}
	if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		u = "http://" + u
	}
	u = strings.TrimRight(u, "/")
	if !strings.HasSuffix(u, "/v1") {
		u += "/v1"
	}
	return u
}

// DiscoverMagpieGateway inspects MAGPIE_ADDR and Magpie's local gateway.json
// to locate the running Magpie gateway automatically.
func DiscoverMagpieGateway() (MagpieGatewayInfo, bool) {
	if addr := strings.TrimSpace(os.Getenv("MAGPIE_ADDR")); addr != "" {
		return MagpieGatewayInfo{
			Addr:    addr,
			BaseURL: NormalizeMagpieBaseURL(addr),
			Source:  "env:MAGPIE_ADDR",
		}, true
	}

	candidates := magpieGatewayConfigPaths()
	for _, p := range candidates {
		if info, ok := readMagpieGatewayFile(p); ok {
			return info, true
		}
	}
	return MagpieGatewayInfo{}, false
}

func magpieGatewayConfigPaths() []string {
	var paths []string
	if dir, err := os.UserConfigDir(); err == nil && dir != "" {
		paths = append(paths, filepath.Join(dir, "magpie", "gateway.json"))
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		fallback := filepath.Join(home, ".config", "magpie", "gateway.json")
		if len(paths) == 0 || paths[0] != fallback {
			paths = append(paths, fallback)
		}
	}
	return paths
}

func readMagpieGatewayFile(path string) (MagpieGatewayInfo, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return MagpieGatewayInfo{}, false
	}
	var raw struct {
		Addr    string `json:"addr"`
		PID     int    `json:"pid"`
		Serves  string `json:"serves"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return MagpieGatewayInfo{}, false
	}
	addr := strings.TrimSpace(raw.Addr)
	if addr == "" {
		return MagpieGatewayInfo{}, false
	}
	return MagpieGatewayInfo{
		Addr:    addr,
		BaseURL: NormalizeMagpieBaseURL(addr),
		Version: raw.Version,
		Serves:  raw.Serves,
		PID:     raw.PID,
		Source:  path,
	}, true
}

// FetchMagpieModels queries Magpie's OpenAI-compatible GET /v1/models endpoint
// and returns all available models and routing groups.
func FetchMagpieModels(ctx context.Context, baseURL, apiKey string) ([]MagpieModel, error) {
	endpoint := NormalizeMagpieBaseURL(baseURL) + "/models"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("构建 Magpie 请求失败: %w", err)
	}
	if key := strings.TrimSpace(apiKey); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	req.Header.Set("Accept", "application/json")

	client := &http.Client{Timeout: 8 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("连接 Magpie 网关 (%s) 失败: %w", endpoint, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("读取 Magpie 模型列表失败: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(body))
		if len(msg) > 200 {
			msg = msg[:200] + "…"
		}
		return nil, fmt.Errorf("Magpie 返回 HTTP %d: %s", resp.StatusCode, msg)
	}

	var parsed struct {
		Data []MagpieModel `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("解析 Magpie 模型列表失败: %w", err)
	}
	return parsed.Data, nil
}
