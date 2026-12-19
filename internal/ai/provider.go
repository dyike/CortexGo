package ai

import (
	"fmt"
	"strings"

	"github.com/openmodu/modu/pkg/providers"
	"github.com/openmodu/modu/pkg/providers/openai"
	"github.com/openmodu/modu/pkg/types"

	"github.com/dyike/CortexGo/internal/config"
)

const ProviderNameResponses = "openai-responses"

// RegisterProvider registers the unified OpenAI Responses API provider (compatible with
// OpenAI official API and local/shared Magpie gateway) in modu's global registry.
func RegisterProvider(cfg config.Config, modelID string) (*types.Model, error) {
	baseURL := strings.TrimSpace(cfg.OpenAIBaseURL)
	if baseURL == "" {
		baseURL = config.DefaultOpenAIBaseURL
	}
	baseURL = NormalizeMagpieBaseURL(baseURL)

	apiKey := strings.TrimSpace(cfg.OpenAIAPIKey)
	if apiKey == "" {
		if cfg.IsLocalGateway() {
			// Local loopback gateways (e.g. Magpie) allow unauthenticated calls;
			// supply a non-empty placeholder for OpenAI clients.
			apiKey = "local-gateway"
		} else {
			return nil, fmt.Errorf("请先在「偏好设置 → AI 模型 (Responses)」配置 Base URL 与 API Key")
		}
	}

	if modelID == "" {
		modelID = strings.TrimSpace(cfg.FastModel)
	}
	if modelID == "" {
		modelID = config.DefaultFastModel
	}

	providers.Register(openai.NewResponses(
		ProviderNameResponses,
		openai.WithBaseURL(baseURL),
		openai.WithAPIKey(apiKey),
	))

	return &types.Model{
		ID:         modelID,
		Name:       modelID,
		ProviderID: ProviderNameResponses,
	}, nil
}

// RegisterDeepSeek is kept as a thin alias to RegisterProvider for backward compatibility.
func RegisterDeepSeek(cfg config.Config, modelID string) (*types.Model, error) {
	return RegisterProvider(cfg, modelID)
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
