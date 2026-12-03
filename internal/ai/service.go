package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/openmodu/modu/pkg/agent"
	"github.com/openmodu/modu/pkg/types"

	"github.com/dyike/CortexGo/internal/config"
	"github.com/dyike/CortexGo/internal/market"
	"github.com/dyike/CortexGo/internal/storage"
)

// ToolTrace records a single tool invocation during an assistant turn.
type ToolTrace struct {
	Name    string `json:"name"`
	Args    string `json:"args,omitempty"`
	Result  string `json:"result,omitempty"`
	Done    bool   `json:"done"`
	IsError bool   `json:"is_error,omitempty"`
}

const (
	PartKindThinking = "thinking"
	PartKindTool     = "tool"
	PartKindText     = "text"
)

// MessagePart represents one ordered segment in an assistant turn timeline
// (thinking, tool call, or text response) preserved in exact arrival order.
type MessagePart struct {
	Kind string     `json:"kind"` // "thinking" | "tool" | "text"
	Text string     `json:"text,omitempty"`
	Tool *ToolTrace `json:"tool,omitempty"`
}

type messageMetaV2 struct {
	Version int           `json:"version"`
	Parts   []MessagePart `json:"parts"`
}

// MarshalMessageMeta encodes ordered timeline parts into ChatMessage.MetaJSON.
func MarshalMessageMeta(parts []MessagePart) string {
	if len(parts) == 0 {
		return ""
	}
	b, err := json.Marshal(messageMetaV2{Version: 2, Parts: parts})
	if err != nil {
		return ""
	}
	return string(b)
}

// ParseMessageMeta decodes ChatMessage.MetaJSON into ordered MessageParts.
// Supports both v2 timeline metadata and legacy []ToolTrace arrays.
func ParseMessageMeta(metaJSON, fallbackReasoning, fallbackContent string) []MessagePart {
	raw := strings.TrimSpace(metaJSON)
	if strings.HasPrefix(raw, "{") {
		var v2 messageMetaV2
		if err := json.Unmarshal([]byte(raw), &v2); err == nil && len(v2.Parts) > 0 {
			return v2.Parts
		}
	}

	var parts []MessagePart
	if strings.HasPrefix(raw, "[") {
		var legacy []ToolTrace
		if err := json.Unmarshal([]byte(raw), &legacy); err == nil {
			for i := range legacy {
				tr := legacy[i]
				parts = append(parts, MessagePart{Kind: PartKindTool, Tool: &tr})
			}
		}
	}
	if fallbackReasoning != "" {
		parts = append(parts, MessagePart{Kind: PartKindThinking, Text: fallbackReasoning})
	}
	if fallbackContent != "" {
		parts = append(parts, MessagePart{Kind: PartKindText, Text: fallbackContent})
	}
	return parts
}

type partRecorder struct {
	mu    sync.Mutex
	parts []MessagePart
}

func (r *partRecorder) appendText(kind, delta string) {
	if delta == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if n := len(r.parts); n > 0 && r.parts[n-1].Kind == kind {
		r.parts[n-1].Text += delta
		return
	}
	r.parts = append(r.parts, MessagePart{Kind: kind, Text: delta})
}

func (r *partRecorder) startTool(name, args string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	tr := &ToolTrace{Name: name, Args: args}
	r.parts = append(r.parts, MessagePart{Kind: PartKindTool, Tool: tr})
}

func (r *partRecorder) endTool(name, summary string, isErr bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.parts) - 1; i >= 0; i-- {
		if r.parts[i].Kind == PartKindTool && r.parts[i].Tool != nil && r.parts[i].Tool.Name == name && !r.parts[i].Tool.Done {
			r.parts[i].Tool.Done = true
			r.parts[i].Tool.Result = summary
			r.parts[i].Tool.IsError = isErr
			break
		}
	}
}

func (r *partRecorder) snapshot() (parts []MessagePart, traces []ToolTrace, reasoning string, text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	parts = make([]MessagePart, 0, len(r.parts))
	var reasonParts, textParts []string
	for _, p := range r.parts {
		cp := p
		if p.Tool != nil {
			tr := *p.Tool
			cp.Tool = &tr
			traces = append(traces, tr)
		}
		parts = append(parts, cp)
		switch p.Kind {
		case PartKindThinking:
			if s := strings.TrimSpace(p.Text); s != "" {
				reasonParts = append(reasonParts, s)
			}
		case PartKindText:
			if s := strings.TrimSpace(p.Text); s != "" {
				textParts = append(textParts, s)
			}
		}
	}
	return parts, traces, strings.Join(reasonParts, "\n\n---\n\n"), strings.Join(textParts, "\n\n")
}

// StreamCallbacks receives real-time updates from modu Agent runs.
// Callbacks are invoked from background goroutines; UI callers should marshal via core.Update.
type StreamCallbacks struct {
	OnThinkingDelta func(delta string)
	OnTextDelta     func(delta string)
	OnToolStart     func(name string, args string)
	OnToolEnd       func(name string, summary string, isErr bool)
	OnStageChange   func(stageIdx int, stageTitle string)
	OnStageOutput   func(stageTitle string, content string)
	OnDone          func(reasoning, content string, tools []ToolTrace)
	OnError         func(err error)
}

// Service orchestrates DeepSeek + modu Agent sessions and multi-agent debate runs.
type Service struct {
	cfgMgr    *config.Manager
	db        *storage.DB
	marketSvc *market.Service

	mu          sync.Mutex
	activeAgent *agent.Agent
	cancelFn    context.CancelFunc
}

// NewService creates an AI Service backed by modu/pkg/agent.
func NewService(cfgMgr *config.Manager, db *storage.DB, marketSvc *market.Service) *Service {
	return &Service{
		cfgMgr:    cfgMgr,
		db:        db,
		marketSvc: marketSvc,
	}
}

// Abort cancels any currently running DeepSeek Agent or Debate run.
func (s *Service) Abort() {
	s.mu.Lock()
	a := s.activeAgent
	cancel := s.cancelFn
	s.mu.Unlock()
	if a != nil {
		a.Abort()
	}
	if cancel != nil {
		cancel()
	}
}

func (s *Service) setActive(a *agent.Agent, cancel context.CancelFunc) {
	s.mu.Lock()
	s.activeAgent = a
	s.cancelFn = cancel
	s.mu.Unlock()
}

func (s *Service) clearActive() {
	s.mu.Lock()
	s.activeAgent = nil
	s.cancelFn = nil
	s.mu.Unlock()
}

// RunReAct executes a single multi-turn prompt using modu/pkg/agent with stock tools.
// Prior conversation history is loaded from SQLite so multi-turn memory persists across restarts.
func (s *Service) RunReAct(ctx context.Context, sessionID, modelID, userPrompt string, cb StreamCallbacks) {
	cfg := s.cfgMgr.Get()
	model, err := RegisterDeepSeek(cfg, modelID)
	if err != nil {
		if cb.OnError != nil {
			cb.OnError(err)
		}
		return
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Restore previous messages into modu initial state for multi-turn context
	var initialMsgs []types.AgentMessage
	if prev, err := s.db.ListChatMessages(sessionID); err == nil {
		for _, m := range prev {
			switch m.Role {
			case "user":
				initialMsgs = append(initialMsgs, types.UserMessage{
					Role:      "user",
					Content:   m.Content,
					Timestamp: m.CreatedAt.UnixMilli(),
				})
			case "assistant":
				if m.Content != "" {
					initialMsgs = append(initialMsgs, types.AssistantMessage{
						Role:       "assistant",
						Content:    []types.ContentBlock{&types.TextContent{Type: "text", Text: m.Content}},
						ProviderID: model.ProviderID,
						Model:      model.ID,
						Timestamp:  m.CreatedAt.UnixMilli(),
					})
				}
			}
		}
	}

	// Persist user message immediately
	_, _ = s.db.AppendChatMessage(storage.ChatMessage{
		SessionID: sessionID,
		Role:      "user",
		Content:   userPrompt,
		CreatedAt: time.Now(),
	})

	ag := agent.NewAgent(types.Config{
		InitialState: &types.State{
			SystemPrompt: SystemPromptReAct,
			Model:        model,
			Tools:        BuildStockTools(s.marketSvc, s.db),
			Messages:     initialMsgs,
		},
	})
	s.setActive(ag, cancel)
	defer s.clearActive()

	rec := &partRecorder{}

	unsub := ag.Subscribe(func(ev types.Event) {
		switch ev.Type {
		case types.EventTypeMessageUpdate:
			if ev.StreamEvent == nil {
				return
			}
			switch ev.StreamEvent.Type {
			case types.EventThinkingDelta:
				if ev.StreamEvent.Delta != "" {
					rec.appendText(PartKindThinking, ev.StreamEvent.Delta)
					if cb.OnThinkingDelta != nil {
						cb.OnThinkingDelta(ev.StreamEvent.Delta)
					}
				}
			case types.EventTextDelta:
				if ev.StreamEvent.Delta != "" {
					rec.appendText(PartKindText, ev.StreamEvent.Delta)
					if cb.OnTextDelta != nil {
						cb.OnTextDelta(ev.StreamEvent.Delta)
					}
				}
			}
		case types.EventTypeToolExecutionStart:
			argsJSON, _ := json.Marshal(ev.Args)
			argStr := string(argsJSON)
			rec.startTool(ev.ToolName, argStr)
			if cb.OnToolStart != nil {
				cb.OnToolStart(ev.ToolName, argStr)
			}
		case types.EventTypeToolExecutionEnd:
			summary := extractToolText(ev.Result)
			if len(summary) > 220 {
				summary = summary[:220] + "…"
			}
			rec.endTool(ev.ToolName, summary, ev.IsError)
			if cb.OnToolEnd != nil {
				cb.OnToolEnd(ev.ToolName, summary, ev.IsError)
			}
		}
	})
	defer unsub()

	err = ag.Prompt(runCtx, userPrompt)
	if err != nil {
		if cb.OnError != nil {
			cb.OnError(err)
		}
		return
	}

	parts, traces, finalReasoning, finalText := rec.snapshot()
	if finalText == "" {
		// Fallback: read last assistant message from agent state
		msgs := ag.GetState().Messages
		for i := len(msgs) - 1; i >= 0; i-- {
			if am, ok := msgs[i].(types.AssistantMessage); ok {
				for _, blk := range am.Content {
					if tc, ok := blk.(*types.TextContent); ok {
						finalText += tc.Text
					}
				}
				break
			}
		}
		if finalText != "" {
			parts = append(parts, MessagePart{Kind: PartKindText, Text: finalText})
		}
	}

	_, _ = s.db.AppendChatMessage(storage.ChatMessage{
		SessionID: sessionID,
		Role:      "assistant",
		Reasoning: finalReasoning,
		Content:   finalText,
		MetaJSON:  MarshalMessageMeta(parts),
		CreatedAt: time.Now(),
	})

	if cb.OnDone != nil {
		cb.OnDone(finalReasoning, finalText, traces)
	}
}

func extractToolText(res any) string {
	tr, ok := res.(types.ToolResult)
	if !ok {
		return fmt.Sprint(res)
	}
	var parts []string
	for _, c := range tr.Content {
		if tc, ok := c.(*types.TextContent); ok && tc.Text != "" {
			parts = append(parts, tc.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// ExportSessionMarkdown formats a session's messages into a clean Markdown report.
func (s *Service) ExportSessionMarkdown(session storage.ChatSession) (string, error) {
	msgs, err := s.db.ListChatMessages(session.ID)
	if err != nil {
		return "", err
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("# %s\n\n", session.Title))
	sb.WriteString(fmt.Sprintf("- 模式: `%s` | 模型: `%s` | 时间: %s\n\n---\n\n",
		session.Mode, session.Model, session.UpdatedAt.Format("2006-01-02 15:04")))
	for _, m := range msgs {
		switch m.Role {
		case "user":
			sb.WriteString("## 提问\n\n" + m.Content + "\n\n")
		case "assistant":
			if m.Reasoning != "" {
				sb.WriteString("<details><summary>思考过程</summary>\n\n" + m.Reasoning + "\n\n</details>\n\n")
			}
			sb.WriteString("## DeepSeek 分析\n\n" + m.Content + "\n\n---\n\n")
		}
	}
	return sb.String(), nil
}
