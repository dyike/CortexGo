package views

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/dyike/keel/ui/core"
	"github.com/dyike/keel/ui/el"
	"github.com/dyike/keel/ui/kit"
	"github.com/dyike/keel/ui/markdown"
	"github.com/dyike/keel/ui/theme"

	"github.com/dyike/CortexGo/internal/ai"
	"github.com/dyike/CortexGo/internal/config"
	"github.com/dyike/CortexGo/internal/market"
	"github.com/dyike/CortexGo/internal/storage"
)

type uiPart struct {
	kind       string // ai.PartKindThinking | ai.PartKindTool | ai.PartKindText
	text       string
	mdDoc      *markdown.Doc
	toolDocSrc string
	tool       *ai.ToolTrace
	expanded   bool
}

func (pt *uiPart) ensureThinkDoc() *markdown.Doc {
	src := strings.TrimSpace(pt.text)
	if pt.mdDoc == nil {
		pt.mdDoc = markdown.New(src)
	} else if pt.mdDoc.Source() != src {
		pt.mdDoc.SetSource(src)
	}
	return pt.mdDoc
}

func (pt *uiPart) ensureToolDoc() *markdown.Doc {
	if pt.tool == nil {
		return nil
	}
	var sb strings.Builder
	if pt.tool.Args != "" && pt.tool.Args != "{}" && pt.tool.Args != "null" {
		sb.WriteString("**参数**\n```json\n" + pt.tool.Args + "\n```\n")
	}
	if pt.tool.Result != "" {
		if sb.Len() > 0 {
			sb.WriteString("\n")
		}
		sb.WriteString("**返回**\n" + pt.tool.Result)
	}
	src := sb.String()
	if src == "" {
		return nil
	}
	if pt.mdDoc == nil {
		pt.mdDoc = markdown.New(src)
		pt.toolDocSrc = src
	} else if pt.toolDocSrc != src {
		pt.mdDoc.SetSource(src)
		pt.toolDocSrc = src
	}
	return pt.mdDoc
}

type uiMessage struct {
	role      string // "user" | "assistant"
	content   string // user message text
	userDoc   *markdown.Doc
	createdAt time.Time
	parts     []*uiPart
	streaming bool
}

func (m *uiMessage) ensureUserDoc() *markdown.Doc {
	if m.userDoc == nil {
		m.userDoc = markdown.New(m.content)
	}
	return m.userDoc
}

func (m *uiMessage) finalizeLastTextDoc() {
	if n := len(m.parts); n > 0 && m.parts[n-1].mdDoc != nil {
		m.parts[n-1].mdDoc.SetStreaming(false)
	}
}

func (m *uiMessage) appendThinking(delta string) {
	if delta == "" {
		return
	}
	if n := len(m.parts); n > 0 && m.parts[n-1].kind == ai.PartKindThinking {
		m.parts[n-1].text += delta
		return
	}
	m.finalizeLastTextDoc()
	m.parts = append(m.parts, &uiPart{
		kind: ai.PartKindThinking,
		text: delta,
	})
}

func (m *uiMessage) appendText(delta string) {
	if delta == "" {
		return
	}
	if n := len(m.parts); n > 0 && m.parts[n-1].kind == ai.PartKindText && m.parts[n-1].mdDoc != nil {
		m.parts[n-1].text += delta
		m.parts[n-1].mdDoc.Append(delta)
		return
	}
	m.finalizeLastTextDoc()
	doc := markdown.New("").StreamFade(true)
	doc.SetStreaming(true)
	doc.Append(delta)
	m.parts = append(m.parts, &uiPart{
		kind:  ai.PartKindText,
		text:  delta,
		mdDoc: doc,
	})
}

func (m *uiMessage) startTool(name, args string) {
	m.finalizeLastTextDoc()
	m.parts = append(m.parts, &uiPart{
		kind: ai.PartKindTool,
		tool: &ai.ToolTrace{Name: name, Args: args},
	})
}

func (m *uiMessage) endTool(name, summary string, isErr bool) {
	for i := len(m.parts) - 1; i >= 0; i-- {
		pt := m.parts[i]
		if pt.kind == ai.PartKindTool && pt.tool != nil && pt.tool.Name == name && !pt.tool.Done {
			pt.tool.Done = true
			pt.tool.Result = summary
			pt.tool.IsError = isErr
			break
		}
	}
}

func (m *uiMessage) finishStreaming() {
	m.streaming = false
	for _, pt := range m.parts {
		if pt.mdDoc != nil {
			pt.mdDoc.SetStreaming(false)
		}
	}
}

// streamBatcher coalesces high-frequency SSE token deltas into ~30fps UI flushes
// while preserving strict chronological order across thinking, text, and tool events.
type streamBatcher struct {
	mu      sync.Mutex
	kind    string
	buf     strings.Builder
	timer   *time.Timer
	onFlush func(kind, chunk string)
}

func newStreamBatcher(onFlush func(kind, chunk string)) *streamBatcher {
	return &streamBatcher{onFlush: onFlush}
}

func (b *streamBatcher) Push(kind, delta string) {
	if delta == "" {
		return
	}
	var flushKind, flushChunk string
	b.mu.Lock()
	if b.kind != "" && b.kind != kind && b.buf.Len() > 0 {
		flushKind = b.kind
		flushChunk = b.buf.String()
		b.buf.Reset()
		b.kind = ""
		if b.timer != nil {
			b.timer.Stop()
			b.timer = nil
		}
	}
	b.kind = kind
	b.buf.WriteString(delta)
	if b.timer == nil {
		b.timer = time.AfterFunc(33*time.Millisecond, b.Flush)
	}
	b.mu.Unlock()

	if flushChunk != "" {
		b.onFlush(flushKind, flushChunk)
	}
}

func (b *streamBatcher) Flush() {
	b.mu.Lock()
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	if b.buf.Len() == 0 {
		b.kind = ""
		b.mu.Unlock()
		return
	}
	kind := b.kind
	chunk := b.buf.String()
	b.buf.Reset()
	b.kind = ""
	b.mu.Unlock()

	b.onFlush(kind, chunk)
}

// AgentPage is the DeepSeek + openmodu/modu dual-mode AI research workspace.
type AgentPage struct {
	cfgMgr *config.Manager
	db     *storage.DB
	aiSvc  *ai.Service

	onOpenSettings func()

	modeGroup   *kit.ToggleGroupView
	modelSelect *kit.SelectView
	stepper     *kit.StepperView
	composer    *kit.InputView

	// Prompt templates / Knowledge base / MCP controls
	tplNameIn    *kit.InputView
	tplContentIn *kit.InputView
	templates    []storage.PromptTemplate

	kbTitleIn   *kit.InputView
	kbContentIn *kit.InputView
	kbDocs      []storage.KnowledgeDoc

	mcpNameIn *kit.InputView
	mcpEndIn  *kit.InputView
	mcpList   []storage.MCPServer

	mode        string // "react" | "debate" | "templates" | "kb" | "mcp"
	modelID     string
	sessions    []storage.ChatSession
	activeID    string
	messages    []*uiMessage
	running     bool
	debateStage int
	scrollVer   int
	toast       ToastFunc
}

// NewAgentPage constructs the DeepSeek AI Research workspace.
func NewAgentPage(cfgMgr *config.Manager, db *storage.DB, aiSvc *ai.Service, onOpenSettings func(), toast ToastFunc) *AgentPage {
	cfg := cfgMgr.Get()
	p := &AgentPage{
		cfgMgr:         cfgMgr,
		db:             db,
		aiSvc:          aiSvc,
		onOpenSettings: onOpenSettings,
		mode:           "react",
		modelID:        cfg.FastModel,
		tplNameIn:      kit.Input("").Placeholder("模板名称，如：龙头突破复盘"),
		tplContentIn:   kit.Input("").Placeholder("提示词内容…"),
		kbTitleIn:      kit.Input("").Placeholder("笔记/长期记忆标题"),
		kbContentIn:    kit.Input("").Placeholder("记录交易纪律、复盘经验或研报要点（AI 可自动检索）…"),
		mcpNameIn:      kit.Input("").Placeholder("MCP 服务名"),
		mcpEndIn:       kit.Input("").Placeholder("Endpoint URL 或 stdio 命令"),
		toast:          toast,
	}

	p.modeGroup = kit.ToggleGroup("快速问答", "多空辩论", "提示词", "知识库", "MCP").OnChange(func(vals []string) {
		if len(vals) == 0 {
			return
		}
		switch vals[0] {
		case "多空辩论":
			p.mode = "debate"
			p.modelID = p.cfgMgr.Get().DeepModel
			p.modelSelect.SetValue(p.modelID)
			if p.composer != nil {
				p.composer.Placeholder("输入股票代码启动 5 阶段多空辩论（如 600519、00700、NVDA）…")
			}
		case "提示词":
			p.mode = "templates"
			p.reloadMeta()
		case "知识库":
			p.mode = "kb"
			p.reloadMeta()
		case "MCP":
			p.mode = "mcp"
			p.reloadMeta()
		default:
			p.mode = "react"
			p.modelID = p.cfgMgr.Get().FastModel
			p.modelSelect.SetValue(p.modelID)
			if p.composer != nil {
				p.composer.Placeholder("输入投研问题，或点击上方快捷提示…")
			}
		}
	})
	p.modeGroup.SetValue("快速问答")

	models := uniqueStrings(cfg.FastModel, cfg.DeepModel)
	p.modelSelect = kit.Select("", models...).Searchable().OnChange(func(v string) {
		p.modelID = v
	})
	p.modelSelect.SetValue(p.modelID)

	p.stepper = kit.Stepper(ai.DebateStages...)
	p.stepper.SetValue(0)

	p.composer = kit.TextArea("").Placeholder("给 AI 投研助手发消息…").AutoGrow(2, 5).Suffix(el.ViewFunc(func(cx *el.Context) el.Element {
		if p.running {
			return el.Div().W(el.Dp(30)).H(el.Dp(30)).Rounded(theme.RadiusFull).Bg(theme.Danger).
				Items(el.Center).Justify(el.Center).OnClick(p.aiSvc.Abort).Child(
				el.Div().W(el.Dp(10)).H(el.Dp(10)).Rounded(theme.RadiusSm).Bg(theme.OnColor),
			)
		}
		hasText := strings.TrimSpace(p.composer.Value()) != ""
		btnBg := theme.Subtle
		btnFg := theme.Text
		if hasText {
			btnBg = theme.Primary
			btnFg = theme.OnColor
		}
		return el.Div().W(el.Dp(30)).H(el.Dp(30)).Rounded(theme.RadiusFull).Bg(btnBg).
			Items(el.Center).Justify(el.Center).OnClick(p.sendCurrentDraft).Child(
			kit.Icon(kit.IconChevronUp).Size(15).Color(btnFg).Render(cx),
		)
	}))

	p.tplContentIn.OnSubmit(func(string) { p.addPromptTemplate() })
	p.kbContentIn.OnSubmit(func(string) { p.addKnowledgeDoc() })
	p.mcpEndIn.OnSubmit(func(string) { p.addMCPServer() })

	p.reloadSessions()
	p.reloadMeta()
	p.RefreshModels()
	return p
}

func (p *AgentPage) addPromptTemplate() {
	n, c := strings.TrimSpace(p.tplNameIn.Value()), strings.TrimSpace(p.tplContentIn.Value())
	if n == "" || c == "" {
		emitToast(p.toast, kit.ToneDanger, "请填写模板名称和内容", "")
		return
	}
	if _, err := p.db.AddPromptTemplate(storage.PromptTemplate{Name: n, Category: "自定义", Content: c}); err != nil {
		emitToast(p.toast, kit.ToneDanger, "添加模板失败", err.Error())
		return
	}
	p.tplNameIn.SetValue("")
	p.tplContentIn.SetValue("")
	p.reloadMeta()
	emitToast(p.toast, kit.ToneSuccess, "已添加提示词模板", n)
}

func (p *AgentPage) addKnowledgeDoc() {
	t, c := strings.TrimSpace(p.kbTitleIn.Value()), strings.TrimSpace(p.kbContentIn.Value())
	if t == "" || c == "" {
		emitToast(p.toast, kit.ToneDanger, "请填写笔记标题和内容", "")
		return
	}
	if _, err := p.db.AddKnowledgeDoc(storage.KnowledgeDoc{Title: t, Category: "长期记忆", Content: c}); err != nil {
		emitToast(p.toast, kit.ToneDanger, "存入知识库失败", err.Error())
		return
	}
	p.kbTitleIn.SetValue("")
	p.kbContentIn.SetValue("")
	p.reloadMeta()
	emitToast(p.toast, kit.ToneSuccess, "已存入知识库", t)
}

func (p *AgentPage) addMCPServer() {
	n, e := strings.TrimSpace(p.mcpNameIn.Value()), strings.TrimSpace(p.mcpEndIn.Value())
	if n == "" || e == "" {
		emitToast(p.toast, kit.ToneDanger, "请填写 MCP 服务名和地址", "")
		return
	}
	if _, err := p.db.AddMCPServer(storage.MCPServer{Name: n, Transport: "http", Endpoint: e, Enabled: true}); err != nil {
		emitToast(p.toast, kit.ToneDanger, "添加 MCP 失败", err.Error())
		return
	}
	p.mcpNameIn.SetValue("")
	p.mcpEndIn.SetValue("")
	p.reloadMeta()
	emitToast(p.toast, kit.ToneSuccess, "已添加 MCP 服务", n)
}

// RefreshModels syncs the model selector options with current config and, when using Magpie,
// asynchronously pulls the live model catalog from Magpie's /v1/models endpoint.
func (p *AgentPage) RefreshModels() {
	cfg := p.cfgMgr.Get()
	baseOpts := uniqueStrings(cfg.FastModel, cfg.DeepModel)
	p.modelSelect.SetOptions(baseOpts...)
	if p.mode == "debate" && cfg.DeepModel != "" {
		p.modelID = cfg.DeepModel
	} else if cfg.FastModel != "" {
		p.modelID = cfg.FastModel
	}
	p.modelSelect.SetValue(p.modelID)

	if !cfg.IsAIConfigured() {
		return
	}
	go func(baseURL, apiKey, fastModel, deepModel string) {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		list, err := ai.FetchMagpieModels(ctx, baseURL, apiKey)
		if err != nil || len(list) == 0 {
			return
		}
		all := make([]string, 0, len(list)+2)
		all = append(all, fastModel, deepModel)
		for _, m := range list {
			all = append(all, m.ID)
		}
		opts := uniqueStrings(all...)
		core.Update(func() {
			p.modelSelect.SetOptions(opts...)
			if p.modelID != "" {
				p.modelSelect.SetValue(p.modelID)
			} else if len(opts) > 0 {
				p.modelID = opts[0]
				p.modelSelect.SetValue(p.modelID)
			}
		})
	}(cfg.OpenAIBaseURL, cfg.OpenAIAPIKey, cfg.FastModel, cfg.DeepModel)
}

func (p *AgentPage) reloadMeta() {
	if t, err := p.db.ListPromptTemplates(); err == nil {
		p.templates = t
	}
	if d, err := p.db.ListKnowledgeDocs("", 50); err == nil {
		p.kbDocs = d
	}
	if m, err := p.db.ListMCPServers(); err == nil {
		p.mcpList = m
	}
}

// DiagnoseStock opens a fresh session and immediately asks DeepSeek to diagnose a stock.
func (p *AgentPage) DiagnoseStock(symbol, name string) {
	if p.running {
		p.aiSvc.Abort()
	}
	canon, _ := market.NormalizeSymbol(symbol)
	display := market.DisplayCode(canon)
	if name == "" {
		name = display
	}

	p.mode = "react"
	p.modeGroup.SetValue("快速问答")
	p.newSession(fmt.Sprintf("%s 诊股", name), "react", canon)

	prompt := fmt.Sprintf("请对 %s (%s) 进行全面技术面与行情诊股：先调用工具获取最新实时报价、日K线技术指标和大盘环境，再给出趋势判断、关键支撑阻力位与风险提示。", name, canon)
	p.sendPrompt(prompt)
}

// AskPrompt starts a new ReAct session and immediately sends a custom prompt (e.g. from news/sector click).
func (p *AgentPage) AskPrompt(prompt string) {
	if p.running {
		p.aiSvc.Abort()
	}
	p.mode = "react"
	p.modeGroup.SetValue("快速问答")
	title := prompt
	if len([]rune(title)) > 16 {
		title = string([]rune(title)[:16]) + "…"
	}
	p.newSession(title, "react", "")
	p.sendPrompt(prompt)
}

func (p *AgentPage) reloadSessions() {
	list, err := p.db.ListChatSessions(50)
	if err != nil {
		return
	}
	p.sessions = list
	if p.activeID == "" && len(p.sessions) > 0 {
		p.selectSession(p.sessions[0].ID)
	}
}

func (p *AgentPage) newSession(title, mode, symbol string) {
	if title == "" {
		if mode == "debate" {
			title = "多空研判 · 新会话"
		} else {
			title = p.cfgMgr.Get().AIProviderDisplayName() + " 投研 · 新会话"
		}
	}
	id := fmt.Sprintf("s-%d", time.Now().UnixNano())
	now := time.Now()
	sess := storage.ChatSession{
		ID:        id,
		Title:     title,
		Mode:      mode,
		Model:     p.modelID,
		Symbol:    symbol,
		CreatedAt: now,
		UpdatedAt: now,
	}
	_ = p.db.SaveChatSession(sess)
	p.activeID = id
	p.messages = nil
	p.scrollVer++
	p.debateStage = 0
	p.stepper.SetValue(0)
	p.reloadSessions()
}

func (p *AgentPage) selectSession(id string) {
	p.activeID = id
	p.messages = nil
	p.scrollVer++

	for _, s := range p.sessions {
		if s.ID == id {
			p.mode = s.Mode
			if s.Mode == "debate" {
				p.modeGroup.SetValue("多空辩论")
			} else {
				p.modeGroup.SetValue("快速问答")
			}
			break
		}
	}

	rows, err := p.db.ListChatMessages(id)
	if err != nil {
		return
	}
	for _, r := range rows {
		msg := &uiMessage{
			role:      r.Role,
			content:   r.Content,
			createdAt: r.CreatedAt,
		}
		if r.Role == "assistant" {
			for _, pt := range ai.ParseMessageMeta(r.MetaJSON, r.Reasoning, r.Content) {
				up := &uiPart{
					kind: pt.Kind,
					text: pt.Text,
				}
				if pt.Tool != nil {
					tr := *pt.Tool
					up.tool = &tr
				}
				if pt.Kind == ai.PartKindText {
					up.mdDoc = markdown.New(pt.Text)
				}
				msg.parts = append(msg.parts, up)
			}
		}
		p.messages = append(p.messages, msg)
	}
}

func (p *AgentPage) deleteSession(id string) {
	if p.running && p.activeID == id {
		p.aiSvc.Abort()
	}
	_ = p.db.DeleteChatSession(id)
	if p.activeID == id {
		p.activeID = ""
		p.messages = nil
	}
	p.reloadSessions()
}

func (p *AgentPage) sendCurrentDraft() {
	text := strings.TrimSpace(p.composer.Value())
	if text == "" || p.running {
		return
	}
	p.composer.SetValue("")
	p.sendPrompt(text)
}

func (p *AgentPage) sendPrompt(text string) {
	if p.running {
		return
	}
	if !p.cfgMgr.Get().IsAIConfigured() {
		emitToast(p.toast, kit.ToneDanger, "未配置 AI 模型", "请先前往「偏好设置 → AI 模型 (Responses)」配置 Base URL 与 API Key")
		return
	}

	if p.activeID == "" {
		title := text
		if len([]rune(title)) > 16 {
			title = string([]rune(title)[:16]) + "…"
		}
		p.newSession(title, p.mode, "")
	}
	p.running = true
	p.debateStage = 0
	p.stepper.SetValue(0)

	now := time.Now()
	p.messages = append(p.messages, &uiMessage{
		role:      "user",
		content:   text,
		createdAt: now,
	})
	assistantMsg := &uiMessage{
		role:      "assistant",
		createdAt: now,
		streaming: true,
	}
	p.messages = append(p.messages, assistantMsg)
	p.scrollVer++

	sessionID := p.activeID
	mode := p.mode
	modelID := p.modelID

	batcher := newStreamBatcher(func(kind, chunk string) {
		core.Update(func() {
			if kind == ai.PartKindThinking {
				assistantMsg.appendThinking(chunk)
			} else {
				assistantMsg.appendText(chunk)
			}
		})
	})

	cb := ai.StreamCallbacks{
		OnThinkingDelta: func(delta string) {
			batcher.Push(ai.PartKindThinking, delta)
		},
		OnTextDelta: func(delta string) {
			batcher.Push(ai.PartKindText, delta)
		},
		OnToolStart: func(name, args string) {
			batcher.Flush()
			core.Update(func() {
				assistantMsg.startTool(name, args)
			})
		},
		OnToolEnd: func(name, summary string, isErr bool) {
			batcher.Flush()
			core.Update(func() {
				assistantMsg.endTool(name, summary, isErr)
			})
		},
		OnStageChange: func(stageIdx int, _ string) {
			batcher.Flush()
			core.Update(func() {
				p.debateStage = stageIdx
				p.stepper.SetValue(stageIdx)
			})
		},
		OnDone: func(reasoning, content string, _ []ai.ToolTrace) {
			batcher.Flush()
			core.Update(func() {
				p.running = false
				if len(assistantMsg.parts) == 0 {
					if reasoning != "" {
						assistantMsg.appendThinking(reasoning)
					}
					if content != "" {
						assistantMsg.appendText(content)
					}
				}
				assistantMsg.finishStreaming()
				if mode == "debate" {
					p.stepper.SetValue(len(ai.DebateStages))
				}
				p.reloadSessions()
			})
		},
		OnError: func(err error) {
			batcher.Flush()
			core.Update(func() {
				p.running = false
				assistantMsg.finishStreaming()
				emitToast(p.toast, kit.ToneDanger, p.cfgMgr.Get().AIProviderDisplayName()+" 请求失败", err.Error())
			})
		},
	}

	go func() {
		ctx := context.Background()
		if mode == "debate" {
			p.aiSvc.RunMultiAgentDebate(ctx, sessionID, modelID, text, cb)
		} else {
			p.aiSvc.RunReAct(ctx, sessionID, modelID, text, cb)
		}
	}()
}

func (p *AgentPage) exportMarkdown() {
	if p.activeID == "" {
		return
	}
	var sess storage.ChatSession
	for _, s := range p.sessions {
		if s.ID == p.activeID {
			sess = s
			break
		}
	}
	if sess.ID == "" {
		return
	}
	md, err := p.aiSvc.ExportSessionMarkdown(sess)
	if err != nil {
		emitToast(p.toast, kit.ToneDanger, "导出失败", err.Error())
		return
	}
	exportDir := filepath.Join(p.cfgMgr.Get().DataDir, "exports")
	_ = os.MkdirAll(exportDir, 0o755)
	fileName := fmt.Sprintf("cortexgo_%s.md", time.Now().Format("20060102_150405"))
	fullPath := filepath.Join(exportDir, fileName)
	if err := os.WriteFile(fullPath, []byte(md), 0o644); err != nil {
		emitToast(p.toast, kit.ToneDanger, "写入导出文件失败", err.Error())
		return
	}
	emitToast(p.toast, kit.ToneSuccess, "已导出 Markdown", fullPath)
}

func (p *AgentPage) Render(cx *el.Context) el.Element {
	if p.mode == "react" || p.mode == "debate" {
		cx.Shortcut("mod+enter", p.sendCurrentDraft)
	}
	return el.Div().HFull().Row().Items(el.Stretch).Child(
		p.renderSessionList(cx),
		el.Div().W(el.Dp(1)).Bg(theme.Border),
		p.renderWorkspace(cx),
	)
}

func (p *AgentPage) renderSessionList(cx *el.Context) el.Element {
	header := el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Child(
		el.Text("会话").TextSize(13).Bold().TextColor(theme.Muted),
		kit.Button("新建", func() {
			p.newSession("", p.mode, "")
		}).Icon(kit.IconPlus).Variant(kit.ButtonGhost).Size(26).Render(cx),
	)

	list := el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).ScrollY().Pr(10).Gap(4).Items(el.Stretch)
	if len(p.sessions) == 0 {
		list.Child(el.Text("暂无历史会话").TextSize(12).TextColor(theme.Muted).P(8))
	} else {
		for _, s := range p.sessions {
			sess := s
			selected := sess.ID == p.activeID
			bg := theme.Bg
			if selected {
				bg = theme.Highlight
			}
			badge := "ReAct"
			if sess.Mode == "debate" {
				badge = "多空"
			}
			delBtn := el.Div().W(el.Dp(22)).H(el.Dp(22)).Rounded(theme.RadiusSm).NoShrink().Focusable(false).
				Hover(func(st *el.Style) { st.Bg(theme.Subtle) }).
				Items(el.Center).Justify(el.Center).OnClick(func() { p.deleteSession(sess.ID) }).Child(
				kit.Icon(kit.IconTrash).Size(13).Color(theme.Muted).Render(cx),
			)
			row := el.Div().Px(10).Py(8).Gap(3).Rounded(theme.RadiusMd).Bg(bg).Focusable(false).OnClick(func() {
				p.selectSession(sess.ID)
			}).Child(
				el.Div().MinW(el.Dp(0)).Row().Items(el.Center).Justify(el.SpaceBetween).Gap(6).Child(
					el.Text(sess.Title).TextSize(12).Bold().MaxLines(1).Grow().MinW(el.Dp(0)),
					delBtn,
				),
				el.Div().Row().Items(el.Center).Gap(6).Child(
					el.Text(badge).TextSize(10).TextColor(theme.PrimaryText),
					el.Text(sess.UpdatedAt.Format("01-02 15:04")).TextSize(10).Mono().TextColor(theme.Muted),
				),
			)
			list.Child(row)
		}
	}

	return el.Div().W(el.Dp(212)).Px(10).Py(12).Gap(8).Bg(theme.Bg).Items(el.Stretch).Child(
		header,
		list,
	)
}

func (p *AgentPage) renderWorkspace(cx *el.Context) el.Element {
	topLeft := el.Div().Row().Items(el.Center).Gap(10).Child(
		p.modeGroup.Render(cx),
		el.Div().W(el.Dp(320)).Child(p.modelSelect.Render(cx)),
	)
	topRight := el.Div().Row().Items(el.Center).Gap(8)
	if p.activeID != "" && len(p.messages) > 0 {
		topRight.Child(kit.Button("导出 MD", p.exportMarkdown).Variant(kit.ButtonGhost).Size(28).Render(cx))
	}
	if !p.cfgMgr.Get().IsAIConfigured() && p.onOpenSettings != nil {
		topRight.Child(kit.Button("配置 AI 接入", p.onOpenSettings).Variant(kit.ButtonSecondary).Size(28).Render(cx))
	}
	topBar := el.Div().Px(18).Py(10).Row().Items(el.Center).Justify(el.SpaceBetween).Child(topLeft, topRight)

	body := el.Div().Grow().MinH(el.Dp(0)).Bg(theme.Bg).Items(el.Stretch).Child(
		topBar,
		el.Div().H(el.Dp(1)).Bg(theme.Border),
	)

	if p.mode == "templates" {
		return body.Child(el.Div().Grow().MinH(el.Dp(0)).P(16).Items(el.Stretch).Child(p.renderTemplatesPane(cx)))
	}
	if p.mode == "kb" {
		return body.Child(el.Div().Grow().MinH(el.Dp(0)).P(16).Items(el.Stretch).Child(p.renderKnowledgePane(cx)))
	}
	if p.mode == "mcp" {
		return body.Child(el.Div().Grow().MinH(el.Dp(0)).P(16).Items(el.Stretch).Child(p.renderMCPPane(cx)))
	}

	if p.mode == "debate" {
		body.Child(el.Div().Px(18).Py(8).Child(p.stepper.Render(cx)))
	}

	// Messages stream area directly on clean obsidian/neutral canvas (zero nested card clutter)
	stream := el.Div().ID("agent-stream").Grow().MinH(el.Dp(0)).ScrollY().StickToBottom().ScrollToEndOn(p.scrollVer).Px(24).Py(16).Gap(18).Items(el.Stretch)
	if len(p.messages) == 0 {
		stream.Child(p.renderEmptyState(cx))
	} else {
		for _, m := range p.messages {
			stream.Child(p.renderMessage(cx, m))
		}
	}
	body.Child(stream)

	// Single integrated composer with inline circular Send/Stop button inside Suffix
	body.Child(el.Div().Px(20).Pb(14).Pt(6).Items(el.Stretch).Child(p.composer.Render(cx)))

	return body
}

func (p *AgentPage) renderEmptyState(cx *el.Context) el.Element {
	starters := []struct{ label, prompt string }{
		{"自选股今日体检", "帮我查看自选股列表和大盘指数，总结今天自选池的强弱分布与重点关注标的。"},
		{"贵州茅台技术诊股", "请调用工具分析贵州茅台 (sh600519) 的实时行情与日K线技术指标，给出趋势与支撑阻力位。"},
		{"腾讯 vs 英伟达对比", "获取腾讯控股 (hk00700) 和英伟达 (usNVDA) 的最新行情与日K线指标，对比两者的动量与技术形态。"},
	}
	chips := el.Div().Row().Gap(8)
	for _, st := range starters {
		s := st
		chips.Child(kit.Button(s.label, func() { p.sendPrompt(s.prompt) }).Variant(kit.ButtonSecondary).Size(30).Render(cx))
	}

	return el.Div().Grow().Py(48).Px(24).Items(el.Center).Justify(el.Center).Child(
		el.Div().MaxW(el.Dp(580)).Gap(14).Items(el.Center).Child(
			el.Text("AI 智能投研助手").TextSize(22).Bold().TextColor(theme.Text),
			el.Text("由 openmodu/modu Agent Loop 驱动，可自动调用实时行情、K 线技术指标、大盘指数与自选股工具；切换至「多空辩论」可运行 5 阶段多智能体深度研判。").TextSize(13).TextColor(theme.Muted),
			chips,
		),
	)
}

func (p *AgentPage) renderMessage(cx *el.Context, m *uiMessage) el.Element {
	timeStr := ""
	if !m.createdAt.IsZero() {
		timeStr = m.createdAt.Format("01-02 15:04")
	}

	if m.role == "user" {
		col := el.Div().Items(el.End).Gap(4).Child(
			el.Div().MaxW(el.Dp(560)).Px(14).Py(10).Rounded(theme.RadiusLg).Bg(theme.Highlight).Child(
				m.ensureUserDoc().Render(cx),
			),
		)
		if timeStr != "" {
			col.Child(el.Text(timeStr).TextSize(10).Mono().TextColor(theme.Muted))
		}
		return col
	}

	// Assistant response sits directly on the clean canvas (Claude / Herdr style, zero card box)
	card := el.Div().Gap(8).Items(el.Stretch)

	// Quiet assistant meta header: model name + timestamp
	modelLabel := shortModelName(p.modelID)
	headLeft := el.Div().Row().Items(el.Center).Gap(8).Child(
		el.Text(modelLabel).TextSize(11).TextColor(theme.Muted),
	)
	if timeStr != "" {
		headLeft.Child(el.Text(timeStr).TextSize(10).Mono().TextColor(theme.Muted))
	}
	card.Child(headLeft)

	if len(m.parts) == 0 && m.streaming {
		card.Child(el.Div().Row().Items(el.Center).Gap(8).Child(
			el.Div().W(el.Dp(6)).H(el.Dp(6)).Rounded(theme.RadiusFull).Bg(theme.Primary),
			el.Text("思考与采集中…").TextSize(12).TextColor(theme.Muted),
		))
		return card
	}

	for i, part := range m.parts {
		pt := part
		isLast := i == len(m.parts)-1
		switch pt.kind {
		case ai.PartKindThinking:
			if strings.TrimSpace(pt.text) == "" {
				continue
			}
			chevIcon := kit.IconChevronRight
			if pt.expanded {
				chevIcon = kit.IconChevronDown
			}
			title := "思考过程"
			if m.streaming && isLast {
				title = "深度思考中…"
			}
			// Ultra-minimal inline disclosure line (like Claude Desktop / Herdr "Thought for 11s >")
			thinkRow := el.Div().Py(2).Row().Items(el.Center).Gap(4).OnClick(func() {
				pt.expanded = !pt.expanded
			}).Child(
				el.Text(title).TextSize(12).TextColor(theme.Muted),
				kit.Icon(chevIcon).Size(12).Color(theme.Muted).Render(cx),
			)
			card.Child(thinkRow)
			if pt.expanded {
				card.Child(el.Div().Pl(12).Py(6).Rounded(theme.RadiusSm).Bg(theme.Surface).Items(el.Stretch).Child(
					pt.ensureThinkDoc().Render(cx),
				))
			}

		case ai.PartKindTool:
			if pt.tool == nil {
				continue
			}
			tr := pt.tool
			dotCol := theme.Primary
			statusText := "查询中…"
			if tr.Done {
				dotCol = theme.Success
				statusText = ""
				if tr.IsError {
					dotCol = theme.Danger
					statusText = "失败"
				}
			}
			chevIcon := kit.IconChevronRight
			if pt.expanded {
				chevIcon = kit.IconChevronDown
			}
			label := "调用 " + toolDisplayName(tr.Name)
			if statusText != "" {
				label += " · " + statusText
			}
			// Ultra-minimal inline disclosure line (like "Ran 4 commands >")
			toolRow := el.Div().Py(2).Row().Items(el.Center).Gap(6).OnClick(func() {
				pt.expanded = !pt.expanded
			}).Child(
				el.Div().W(el.Dp(6)).H(el.Dp(6)).Rounded(theme.RadiusFull).Bg(dotCol),
				el.Text(label).TextSize(12).TextColor(theme.Muted),
				kit.Icon(chevIcon).Size(12).Color(theme.Muted).Render(cx),
			)
			card.Child(toolRow)
			if pt.expanded {
				if doc := pt.ensureToolDoc(); doc != nil {
					card.Child(el.Div().Px(12).Py(8).Rounded(theme.RadiusMd).Bg(theme.Surface).Items(el.Stretch).Child(
						doc.Render(cx),
					))
				}
			}

		case ai.PartKindText:
			if pt.mdDoc != nil {
				card.Child(pt.mdDoc.Render(cx))
			}
		}
	}

	return card
}

func shortModelName(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return "AI 投研"
	}
	if idx := strings.LastIndex(id, "/"); idx >= 0 && idx < len(id)-1 {
		return id[idx+1:]
	}
	return id
}

func toolDisplayName(name string) string {
	switch name {
	case "get_stock_quote":
		return "实时行情"
	case "get_kline_technicals":
		return "K线与技术指标"
	case "search_stock":
		return "搜索标的"
	case "get_market_indices":
		return "大盘指数"
	case "get_watchlist":
		return "自选股列表"
	case "get_market_news":
		return "财经快讯"
	case "get_sector_flow":
		return "板块资金流向"
	case "get_shareholder_chips":
		return "股东户数与筹码"
	case "get_futures_and_policy":
		return "期指基差与政策"
	case "search_knowledge_base":
		return "检索知识库"
	case "save_recommendation":
		return "记录推荐"
	case "get_market_breadth":
		return "大盘情绪温度计"
	case "get_fundamental_check":
		return "基本面排雷体检"
	case "get_portfolio_status":
		return "模拟盘与归因"
	case "calc_position_size":
		return "风险定仓计算"
	default:
		return name
	}
}

func (p *AgentPage) renderTemplatesPane(cx *el.Context) el.Element {
	addRow := el.Div().Row().Items(el.Center).Gap(8).Child(
		el.Div().W(el.Dp(180)).Child(p.tplNameIn.Render(cx)),
		el.Div().Grow().Child(p.tplContentIn.Render(cx)),
		kit.Button("添加模板", p.addPromptTemplate).Size(30).Render(cx),
	)
	list := el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).ScrollY().Pr(10).Gap(8).Items(el.Stretch)
	for _, t := range p.templates {
		tpl := t
		list.Child(el.Div().P(12).Gap(6).Rounded(theme.RadiusMd).Bg(theme.Bg).Items(el.Stretch).Child(
			el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Child(
				el.Text(tpl.Name+" · "+tpl.Category).TextSize(13).Bold(),
				el.Div().Row().Gap(6).Child(
					kit.Button("使用模板", func() {
						p.mode = "react"
						p.modeGroup.SetValue("快速问答")
						p.composer.SetValue(tpl.Content)
					}).Variant(kit.ButtonSecondary).Size(24).Render(cx),
					kit.Button("", func() {
						_ = p.db.DeletePromptTemplate(tpl.ID)
						p.reloadMeta()
					}).Icon(kit.IconTrash).Variant(kit.ButtonGhost).Size(24).Render(cx),
				),
			),
			el.Text(tpl.Content).TextSize(12).TextColor(theme.Muted),
		))
	}
	return el.Div().Grow().MinH(el.Dp(0)).Gap(12).Items(el.Stretch).Child(addRow, list)
}

func (p *AgentPage) renderKnowledgePane(cx *el.Context) el.Element {
	addRow := el.Div().Row().Items(el.Center).Gap(8).Child(
		el.Div().W(el.Dp(180)).Child(p.kbTitleIn.Render(cx)),
		el.Div().Grow().Child(p.kbContentIn.Render(cx)),
		kit.Button("存入知识库", p.addKnowledgeDoc).Size(30).Render(cx),
	)
	list := el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).ScrollY().Pr(10).Gap(8).Items(el.Stretch)
	if len(p.kbDocs) == 0 {
		list.Child(el.Text("暂无私有知识库笔记。添加你的交易纪律、复盘经验或研报摘录后，AI 在对话中会自动通过 search_knowledge_base 工具检索调用。").TextSize(12).TextColor(theme.Muted).P(10))
	}
	for _, d := range p.kbDocs {
		doc := d
		list.Child(el.Div().P(12).Gap(4).Rounded(theme.RadiusMd).Bg(theme.Bg).Items(el.Stretch).Child(
			el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Child(
				el.Text(doc.Title).TextSize(13).Bold(),
				kit.Button("", func() {
					_ = p.db.DeleteKnowledgeDoc(doc.ID)
					p.reloadMeta()
				}).Icon(kit.IconTrash).Variant(kit.ButtonGhost).Size(24).Render(cx),
			),
			el.Text(doc.Content).TextSize(12).TextColor(theme.Muted),
		))
	}
	return el.Div().Grow().MinH(el.Dp(0)).Gap(12).Items(el.Stretch).Child(addRow, list)
}

func (p *AgentPage) renderMCPPane(cx *el.Context) el.Element {
	addRow := el.Div().Row().Items(el.Center).Gap(8).Child(
		el.Div().W(el.Dp(160)).Child(p.mcpNameIn.Render(cx)),
		el.Div().Grow().Child(p.mcpEndIn.Render(cx)),
		kit.Button("添加 MCP", p.addMCPServer).Size(30).Render(cx),
	)
	list := el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).ScrollY().Pr(10).Gap(8).Items(el.Stretch)
	if len(p.mcpList) == 0 {
		list.Child(el.Text("暂无外部 MCP 服务器配置。添加后可持久化管理外部工具源。").TextSize(12).TextColor(theme.Muted).P(10))
	}
	for _, m := range p.mcpList {
		srv := m
		list.Child(el.Div().P(12).Rounded(theme.RadiusMd).Bg(theme.Bg).Row().Items(el.Center).Justify(el.SpaceBetween).Child(
			el.Div().Gap(2).Child(
				el.Text(srv.Name).TextSize(13).Bold(),
				el.Text(srv.Endpoint).TextSize(11).Mono().TextColor(theme.Muted),
			),
			el.Div().Row().Gap(6).Child(
				kit.Button(enabledLabel(srv.Enabled), func() {
					_ = p.db.SetMCPServerEnabled(srv.ID, !srv.Enabled)
					p.reloadMeta()
				}).Variant(kit.ButtonGhost).Size(24).Render(cx),
				kit.Button("", func() {
					_ = p.db.DeleteMCPServer(srv.ID)
					p.reloadMeta()
				}).Icon(kit.IconTrash).Variant(kit.ButtonGhost).Size(24).Render(cx),
			),
		))
	}
	return el.Div().Grow().MinH(el.Dp(0)).Gap(12).Items(el.Stretch).Child(addRow, list)
}

func uniqueStrings(vals ...string) []string {
	seen := make(map[string]bool)
	var out []string
	for _, v := range vals {
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}
