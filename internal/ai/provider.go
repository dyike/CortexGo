package ai

import (
	"fmt"
	"strings"

	"github.com/openmodu/modu/pkg/providers"
	"github.com/openmodu/modu/pkg/providers/deepseek"
	"github.com/openmodu/modu/pkg/providers/openai"
	"github.com/openmodu/modu/pkg/types"

	"github.com/dyike/CortexGo/internal/config"
)

const ProviderNameMagpie = "magpie"

// RegisterProvider registers the active AI provider (Magpie gateway or DeepSeek direct)
// in modu's global registry and returns the configured types.Model.
func RegisterProvider(cfg config.Config, modelID string) (*types.Model, error) {
	if cfg.AIProvider == config.AIProviderMagpie {
		return registerMagpie(cfg, modelID)
	}
	return registerDeepSeekDirect(cfg, modelID)
}

// RegisterDeepSeek registers the active AI provider in modu's global registry.
// Kept for backward compatibility; dispatches to Magpie when configured.
func RegisterDeepSeek(cfg config.Config, modelID string) (*types.Model, error) {
	return RegisterProvider(cfg, modelID)
}

func registerMagpie(cfg config.Config, modelID string) (*types.Model, error) {
	baseURL := strings.TrimSpace(cfg.MagpieBaseURL)
	if baseURL == "" {
		if info, ok := DiscoverMagpieGateway(); ok {
			baseURL = info.BaseURL
		} else {
			baseURL = config.DefaultMagpieBaseURL
		}
	}
	baseURL = NormalizeMagpieBaseURL(baseURL)

	apiKey := strings.TrimSpace(cfg.MagpieAPIKey)
	if apiKey == "" {
		// Local Magpie gateway allows unauthenticated loopback calls;
		// supply a non-empty placeholder for OpenAI-compatible clients.
		apiKey = "magpie-local"
	}

	if modelID == "" {
		modelID = strings.TrimSpace(cfg.FastModel)
	}
	if modelID == "" {
		modelID = config.DefaultMagpieFastModel
	}

	providers.Register(openai.New(
		ProviderNameMagpie,
		openai.WithBaseURL(baseURL),
		openai.WithAPIKey(apiKey),
	))

	return &types.Model{
		ID:         modelID,
		Name:       modelID,
		ProviderID: ProviderNameMagpie,
	}, nil
}

func registerDeepSeekDirect(cfg config.Config, modelID string) (*types.Model, error) {
	apiKey := strings.TrimSpace(cfg.DeepSeekAPIKey)
	if apiKey == "" {
		return nil, fmt.Errorf("请先在「设置」页面配置 DeepSeek API Key，或切换为 Magpie 网关")
	}
	baseURL := strings.TrimSpace(cfg.DeepSeekBaseURL)
	if baseURL == "" {
		baseURL = config.DefaultDeepSeekBaseURL
	}
	if modelID == "" {
		modelID = cfg.FastModel
	}
	if modelID == "" {
		modelID = config.DefaultFastModel
	}

	if baseURL == config.DefaultDeepSeekBaseURL {
		providers.Register(deepseek.New(apiKey))
	} else {
		providers.Register(openai.New(
			providers.ProviderNameDeepSeek,
			openai.WithBaseURL(baseURL),
			openai.WithAPIKey(apiKey),
		))
	}

	return &types.Model{
		ID:         modelID,
		Name:       modelID,
		ProviderID: providers.ProviderNameDeepSeek,
	}, nil
}

const SystemPromptReAct = `你是 CortexGo 的专业中文证券投研助手，由 DeepSeek 驱动。
你的职责是基于实时行情、K线技术指标、大盘指数与用户自选池数据，给出客观、清晰、结构化的投研分析。

工作准则：
1. 当用户询问具体股票、ETF、大盘或自选股时，务必优先调用工具获取最新实时行情与技术指标，禁止凭空编造价格或指标数据。
2. 分析结论请用简洁清晰的 Markdown 呈现，包含：核心结论、行情与量价概况、技术面信号（均线/MACD/KDJ/RSI/布林带）、风险提示与观察位。
3. 保持理性克制，明确指出不确定性与风险点，结尾附注「以上分析仅供参考，不构成投资建议」。`
