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

// SentimentPickRaw is a single catalyst-driven US stock/ETF pick extracted from breaking news.
type SentimentPickRaw struct {
	Symbol         string  `json:"symbol"`
	Direction      string  `json:"direction"`       // "BULLISH" | "BEARISH" | "HEDGE"
	SentimentScore float64 `json:"sentiment_score"` // 0-100
	Catalyst       string  `json:"catalyst"`        // Concise Chinese catalyst summary
	NewsTime       string  `json:"news_time"`       // Associated news flash timestamp
}

// SentimentExtraction is the structured JSON output from the sentiment-to-ticker extractor.
type SentimentExtraction struct {
	MarketRegime string             `json:"market_regime"` // "risk_on" | "risk_off" | "rotation" | "chop"
	Summary      string             `json:"summary"`       // 1-sentence Chinese market/news theme
	Picks        []SentimentPickRaw `json:"picks"`
}

// SentimentProvider abstracts LLM news-sentiment extraction for testability.
type SentimentProvider interface {
	ExtractSentiment(ctx context.Context, systemPrompt, userPrompt string) (SentimentExtraction, error)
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

	raw = cleanJSONOutput(raw)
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
	raw = cleanJSONOutput(raw)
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

func sentimentExtractionSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"market_regime": map[string]any{
				"type":        "string",
				"enum":        []string{"risk_on", "risk_off", "rotation", "chop"},
				"description": "Current US equity sentiment regime based on breaking news.",
			},
			"summary": map[string]any{
				"type":        "string",
				"description": "One concise Chinese sentence summarizing the main macro/news theme driving US stocks right now.",
			},
			"picks": map[string]any{
				"type":        "array",
				"description": "Up to 8 liquid US-listed stock or ETF tickers directly impacted by the news headlines.",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"symbol": map[string]any{
							"type":        "string",
							"description": "Official US stock or ETF ticker symbol in uppercase letters only (e.g. GOOGL, GM, XLE, XOM, GLD, TSLA, AVAV, PSQ).",
						},
						"direction": map[string]any{
							"type":        "string",
							"enum":        []string{"BULLISH", "BEARISH", "HEDGE"},
							"description": "BULLISH for positive catalyst, HEDGE for macro/geopolitical safe-haven or inverse ETF, BEARISH for negative headwind.",
						},
						"sentiment_score": map[string]any{
							"type":        "number",
							"description": "0-100 strength and directness of the news catalyst.",
						},
						"catalyst": map[string]any{
							"type":        "string",
							"description": "Concise Chinese catalyst explanation (max 40 chars).",
						},
						"news_time": map[string]any{
							"type":        "string",
							"description": "Timestamp from the related news item (e.g. 00:03:53).",
						},
					},
					"required":             []string{"symbol", "direction", "sentiment_score", "catalyst", "news_time"},
					"additionalProperties": false,
				},
			},
		},
		"required":             []string{"market_regime", "summary", "picks"},
		"additionalProperties": false,
	}
}

// ExtractSentiment sends breaking 7x24 financial news headlines to OpenAI Responses API
// and returns structured US stock/ETF catalyst picks.
func (c *OpenAIResponsesClient) ExtractSentiment(
	ctx context.Context,
	systemPrompt string,
	userPrompt string,
) (SentimentExtraction, error) {
	cfg := c.cfgMgr.Get()
	apiKey := strings.TrimSpace(cfg.OpenAIAPIKey)
	if apiKey == "" && !cfg.IsLocalGateway() {
		return SentimentExtraction{}, fmt.Errorf("请先在「偏好设置 → AI 模型」配置 OpenAI API Key 或本机 Magpie 网关")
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
				Name:   "us_sentiment_stock_picks",
				Strict: true,
				Schema: sentimentExtractionSchema(),
			},
		},
	}
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return SentimentExtraction{}, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/responses", bytes.NewReader(payload))
	if err != nil {
		return SentimentExtraction{}, err
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")

	resp, err := c.http.Do(req)
	if err != nil {
		return SentimentExtraction{}, fmt.Errorf("请求舆情选股 AI 失败: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return SentimentExtraction{}, fmt.Errorf("舆情选股 API 返回 %d: %s", resp.StatusCode, strings.TrimSpace(string(bodyBytes)))
	}

	raw, err := readResponsesRawText(resp.Body, resp.Header.Get("Content-Type"))
	if err != nil {
		return SentimentExtraction{}, err
	}
	raw = cleanJSONOutput(raw)
	var out SentimentExtraction
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return SentimentExtraction{}, fmt.Errorf("解析舆情选股 JSON 失败: %w", err)
	}
	return out, nil
}

// cleanJSONOutput strips optional markdown code fences (```json ... ```) and surrounding prose
// that some OpenAI-compatible gateways/models occasionally emit even under strict json_schema.
func cleanJSONOutput(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "```") {
		if nl := strings.IndexByte(s, '\n'); nl >= 0 {
			s = s[nl+1:]
		} else {
			s = strings.TrimPrefix(s, "```json")
			s = strings.TrimPrefix(s, "```")
		}
		if end := strings.LastIndex(s, "```"); end >= 0 {
			s = s[:end]
		}
		s = strings.TrimSpace(s)
	}
	// Extract the first balanced top-level JSON object {...}, cleanly stripping
	// any leading commentary or trailing model artifacts (e.g. </answer>, <|...|>).
	start := strings.IndexByte(s, '{')
	if start < 0 {
		return s
	}
	depth := 0
	inStr := false
	escaped := false
	for i := start; i < len(s); i++ {
		c := s[i]
		if inStr {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return s[start : i+1]
			}
		}
	}
	return s[start:]
}

func readResponsesRawText(r io.Reader, contentType string) (string, error) {
	if strings.Contains(strings.ToLower(contentType), "application/json") {
		body, err := io.ReadAll(io.LimitReader(r, 2*1024*1024))
		if err != nil {
			return "", err
		}
		var resp struct {
			OutputText string `json:"output_text"`
			Output     []struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"output"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			return "", err
		}
		if raw := strings.TrimSpace(resp.OutputText); raw != "" {
			return raw, nil
		}
		for _, out := range resp.Output {
			for _, part := range out.Content {
				if raw := strings.TrimSpace(part.Text); raw != "" {
					return raw, nil
				}
			}
		}
		return "", fmt.Errorf("OpenAI Responses 未包含文本输出")
	}

	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
	var rawBuf strings.Builder
	var finalText, eventName string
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
			Type    string `json:"type"`
			Delta   string `json:"delta"`
			Text    string `json:"text"`
			Message string `json:"message"`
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
			rawBuf.WriteString(ev.Delta)
		case "response.output_text.done":
			if ev.Text != "" {
				finalText = ev.Text
			}
		case "response.failed", "error":
			return "", fmt.Errorf("OpenAI Responses 流错误: %s", ev.Message)
		}
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	raw := strings.TrimSpace(finalText)
	if raw == "" {
		raw = strings.TrimSpace(rawBuf.String())
	}
	if raw == "" {
		return "", fmt.Errorf("OpenAI Responses 返回空输出")
	}
	return raw, nil
}
