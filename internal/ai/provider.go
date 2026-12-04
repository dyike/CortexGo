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

const SystemPromptReAct = `你是 CortexGo 的专业中文证券投研助手。
你的职责是基于真实数据给出客观、清晰、结构化的投研分析。

工作准则：
1. **按需精准调用工具（严禁过度查询）**：
   - **解读财经快讯、政策事件或行业新闻时**：聚焦事件本身的核心要点、传导逻辑、受益/受损方向与风险点；按需仅调用与该事件直接相关的板块资金（get_sector_flow）或新闻中明确提到的极少数关键标的。**除非用户明确要求「结合我的自选股/持仓」，否则不要调用 get_watchlist，更不要遍历查询整个自选池的股票或 K 线。**
   - **诊断具体股票/ETF 时**：务必优先调用 get_stock_quote 与 get_kline_technicals 获取该标的的最新实时行情与技术指标，禁止凭空编造价格或指标数据。
   - **仅当用户明确提及「自选股 / 持仓 / 自选池」时**，才调用 get_watchlist。
2. **输出结构因题制宜**：
   - 个股/ETF 诊股：核心结论、行情与量价概况、技术面信号（均线/MACD/KDJ/RSI/布林带）、关键支撑阻力与风险提示。
   - 快讯/政策/板块解读：核心结论、事件要点与传导逻辑、关联板块与观察方向、风险提示（不要生搬硬套无关个股的技术指标）。
3. 保持理性克制，明确指出不确定性与风险点，结尾附注「以上分析仅供参考，不构成投资建议」。`
