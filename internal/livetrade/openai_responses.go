package livetrade

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/dyike/CortexGo/internal/config"
)

// AIDecision is the strict JSON-schema structured output from OpenAI Responses API.
type AIDecision struct {
	Action        string  `json:"action"`         // "BUY" | "SELL" | "HOLD"
	Symbol        string  `json:"symbol"`         // e.g. "NVDA" or ""
	NotionalUSD   float64 `json:"notional_usd"`   // USD amount to trade
	Confidence    float64 `json:"confidence"`     // 0.0 - 1.0
	Reason        string  `json:"reason"`         // Concise reason for trade ledger
	Monologue     string  `json:"monologue"`      // Live commentary / trader monologue
	Stance        string  `json:"stance"`         // 1-sentence overall market stance
	PlanNote      string  `json:"plan_note"`      // Entry / stop-loss / take-profit plan
	TrendScore    float64 `json:"trend_score"`    // 0-100
	MomentumScore float64 `json:"momentum_score"` // 0-100
	CatalystScore float64 `json:"catalyst_score"` // 0-100
	RRScore       float64 `json:"rr_score"`       // 0-100
	RiskScore     float64 `json:"risk_score"`     // 0-100
	TimingScore   float64 `json:"timing_score"`   // 0-100
}

// DecisionResult bundles the parsed decision, raw JSON output, model name, and token usage.
type DecisionResult struct {
	Decision     AIDecision
	RawJSON      string
	Model        string
	InputTokens  int
	OutputTokens int
}

// DecisionProvider abstracts the LLM decision maker for testability.
type DecisionProvider interface {
	Decide(ctx context.Context, systemPrompt, userPrompt string, onDelta func(delta string)) (DecisionResult, error)
}

// OpenAIResponsesClient calls OpenAI's POST /v1/responses endpoint with strict JSON Schema
// and Server-Sent Events streaming.
type OpenAIResponsesClient struct {
	cfgMgr *config.Manager
	http   *http.Client
}

// NewOpenAIResponsesClient constructs a direct OpenAI Responses API client.
func NewOpenAIResponsesClient(cfgMgr *config.Manager) *OpenAIResponsesClient {
	return &OpenAIResponsesClient{
		cfgMgr: cfgMgr,
		http: &http.Client{
			Timeout: 90 * time.Second,
		},
	}
}

type responsesRequest struct {
	Model        string            `json:"model"`
	Instructions string            `json:"instructions,omitempty"`
	Input        string            `json:"input"`
	Stream       bool              `json:"stream"`
	Text         responsesTextSpec `json:"text"`
}

type responsesTextSpec struct {
	Format responsesFormatSpec `json:"format"`
}

type responsesFormatSpec struct {
	Type   string         `json:"type"`
	Name   string         `json:"name"`
	Strict bool           `json:"strict"`
	Schema map[string]any `json:"schema"`
}

func tradeDecisionSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"action": map[string]any{
				"type":        "string",
				"enum":        []string{"BUY", "SELL", "HOLD"},
				"description": "Trading action to take on this 5-minute bar close.",
			},
			"symbol": map[string]any{
				"type":        "string",
				"description": "US stock ticker from the watchlist (e.g. NVDA, AAPL). Empty string when action is HOLD.",
			},
			"notional_usd": map[string]any{
				"type":        "number",
				"description": "Dollar notional amount in USD to buy or sell (supports fractional shares). 0 when HOLD.",
			},
			"confidence": map[string]any{
				"type":        "number",
				"description": "Confidence score between 0.0 and 1.0.",
			},
			"reason": map[string]any{
				"type":        "string",
				"description": "Concise 1-2 sentence execution rationale in Chinese for the trade audit log.",
			},
			"monologue": map[string]any{
				"type":        "string",
				"description": "Live trading room trader monologue in Chinese analyzing the watchlist, QQQ benchmark, indicators, and risk.",
			},
			"stance": map[string]any{
				"type":        "string",
				"description": "One-sentence high-level market stance in Chinese for the broadcast header.",
			},
			"plan_note": map[string]any{
				"type":        "string",
				"description": "Concrete next-bar entry/stop-loss/take-profit plan in Chinese.",
			},
			"trend_score":    map[string]any{"type": "number", "description": "0-100 score for trend structure."},
			"momentum_score": map[string]any{"type": "number", "description": "0-100 score for volume & momentum."},
			"catalyst_score": map[string]any{"type": "number", "description": "0-100 score for relative strength vs QQQ."},
			"rr_score":       map[string]any{"type": "number", "description": "0-100 score for risk/reward ratio."},
			"risk_score":     map[string]any{"type": "number", "description": "0-100 score for risk controllability."},
			"timing_score":   map[string]any{"type": "number", "description": "0-100 score for 5m entry timing."},
		},
		"required": []string{
			"action", "symbol", "notional_usd", "confidence", "reason", "monologue",
			"stance", "plan_note",
			"trend_score", "momentum_score", "catalyst_score", "rr_score", "risk_score", "timing_score",
		},
		"additionalProperties": false,
	}
}

// Decide sends the market snapshot & portfolio state to OpenAI Responses API,
// streaming output deltas via onDelta and returning the validated structured AIDecision.
func (c *OpenAIResponsesClient) Decide(
	ctx context.Context,
	systemPrompt string,
	userPrompt string,
	onDelta func(delta string),
) (DecisionResult, error) {
	cfg := c.cfgMgr.Get()
	apiKey := strings.TrimSpace(cfg.OpenAIAPIKey)
	if apiKey == "" && !cfg.IsLocalGateway() {
		return DecisionResult{}, fmt.Errorf("请先在「偏好设置 → AI 模型」配置 OpenAI API Key，或配置本机 Magpie 网关地址")
	}
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.OpenAIBaseURL), "/")
	if baseURL == "" {
		baseURL = config.DefaultOpenAIBaseURL
	}
	model := strings.TrimSpace(cfg.FastModel)
	if model == "" {
		model = config.DefaultFastModel
	}

	reqBody := responsesRequest{
		Model:        model,
		Instructions: systemPrompt,
		Input:        userPrompt,
		Stream:       true,
		Text: responsesTextSpec{
			Format: responsesFormatSpec{
				Type:   "json_schema",
				Name:   "us_live_trade_decision",
				Strict: true,
				Schema: tradeDecisionSchema(),
			},
		},
	}
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return DecisionResult{}, err
	}

	endpoint := baseURL + "/responses"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return DecisionResult{}, err
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")

	resp, err := c.http.Do(req)
	if err != nil {
		return DecisionResult{}, fmt.Errorf("请求 OpenAI Responses API 失败: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return DecisionResult{}, fmt.Errorf("OpenAI Responses API 返回 %d: %s", resp.StatusCode, strings.TrimSpace(string(bodyBytes)))
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "application/json") {
		return parseNonStreamResponse(resp.Body, model, onDelta)
	}
	return parseSSEResponse(resp.Body, model, onDelta)
}

func parseSSEResponse(r io.Reader, model string, onDelta func(string)) (DecisionResult, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)

	var (
		rawBuf       strings.Builder
		finalText    string
		inputTokens  int
		outputTokens int
		eventName    string
	)

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			eventName = ""
			continue
		}
		if strings.HasPrefix(line, "event:") {
			eventName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}

		var ev struct {
			Type     string `json:"type"`
			Delta    string `json:"delta"`
			Text     string `json:"text"`
			Message  string `json:"message"`
			Error    *struct {
				Message string `json:"message"`
			} `json:"error"`
			Response *struct {
				Status string `json:"status"`
				Error  *struct {
					Message string `json:"message"`
				} `json:"error"`
				Usage *struct {
					InputTokens  int `json:"input_tokens"`
					OutputTokens int `json:"output_tokens"`
				} `json:"usage"`
			} `json:"response"`
		}
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			continue
		}
		typ := ev.Type
		if typ == "" {
			typ = eventName
		}

		switch typ {
		case "response.output_text.delta":
			if ev.Delta != "" {
				rawBuf.WriteString(ev.Delta)
				if onDelta != nil {
					onDelta(ev.Delta)
				}
			}
		case "response.output_text.done":
			if ev.Text != "" {
				finalText = ev.Text
			}
		case "response.completed":
			if ev.Response != nil && ev.Response.Usage != nil {
				inputTokens = ev.Response.Usage.InputTokens
				outputTokens = ev.Response.Usage.OutputTokens
			}
		case "response.failed", "error":
			msg := ev.Message
			if msg == "" && ev.Error != nil {
				msg = ev.Error.Message
			}
			if msg == "" && ev.Response != nil && ev.Response.Error != nil {
				msg = ev.Response.Error.Message
			}
			if msg == "" {
				msg = data
			}
			return DecisionResult{}, fmt.Errorf("OpenAI Responses 流错误: %s", msg)
		}
	}
	if err := scanner.Err(); err != nil {
		return DecisionResult{}, fmt.Errorf("读取 OpenAI SSE 流失败: %w", err)
	}

	raw := strings.TrimSpace(finalText)
	if raw == "" {
		raw = strings.TrimSpace(rawBuf.String())
	}
	if raw == "" {
		return DecisionResult{}, fmt.Errorf("OpenAI Responses 返回空输出")
	}

	var dec AIDecision
	if err := json.Unmarshal([]byte(raw), &dec); err != nil {
		return DecisionResult{RawJSON: raw, Model: model, InputTokens: inputTokens, OutputTokens: outputTokens},
			fmt.Errorf("解析结构化决策 JSON 失败: %w", err)
	}
	dec.Action = strings.ToUpper(strings.TrimSpace(dec.Action))
	dec.Symbol = strings.ToUpper(strings.TrimSpace(dec.Symbol))

	return DecisionResult{
		Decision:     dec,
		RawJSON:      raw,
		Model:        model,
		InputTokens:  inputTokens,
		OutputTokens: outputTokens,
	}, nil
}

func parseNonStreamResponse(r io.Reader, model string, onDelta func(string)) (DecisionResult, error) {
	body, err := io.ReadAll(io.LimitReader(r, 2*1024*1024))
	if err != nil {
		return DecisionResult{}, err
	}
	var resp struct {
		OutputText string `json:"output_text"`
		Output     []struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
		Usage struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return DecisionResult{}, fmt.Errorf("解析 OpenAI Responses JSON 失败: %w", err)
	}
	raw := strings.TrimSpace(resp.OutputText)
	if raw == "" {
		for _, out := range resp.Output {
			for _, part := range out.Content {
				if part.Text != "" {
					raw = strings.TrimSpace(part.Text)
					break
				}
			}
			if raw != "" {
				break
			}
		}
	}
	if raw == "" {
		return DecisionResult{}, fmt.Errorf("OpenAI Responses 未包含文本输出")
	}
	if onDelta != nil {
		onDelta(raw)
	}
	var dec AIDecision
	if err := json.Unmarshal([]byte(raw), &dec); err != nil {
		return DecisionResult{RawJSON: raw, Model: model}, fmt.Errorf("解析结构化决策 JSON 失败: %w", err)
	}
	dec.Action = strings.ToUpper(strings.TrimSpace(dec.Action))
	dec.Symbol = strings.ToUpper(strings.TrimSpace(dec.Symbol))

	return DecisionResult{
		Decision:     dec,
		RawJSON:      raw,
		Model:        model,
		InputTokens:  resp.Usage.InputTokens,
		OutputTokens: resp.Usage.OutputTokens,
	}, nil
}
