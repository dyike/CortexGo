package views

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/dyike/keel/ui/core"
	"github.com/dyike/keel/ui/el"
	"github.com/dyike/keel/ui/kit"
	"github.com/dyike/keel/ui/theme"

	"github.com/dyike/CortexGo/internal/ai"
	"github.com/dyike/CortexGo/internal/config"
	"github.com/dyike/CortexGo/internal/notify"
	"github.com/dyike/CortexGo/internal/ui"
)

// SettingsPage implements a clean, unified in-window Preferences panel
// using a single OpenAI Responses API configuration for both AI Research and Live Trading.
type SettingsPage struct {
	cfgMgr         *config.Manager
	onThemeChange  func(mode string)
	onConfigChange func()

	activeSection string // "general" | "ai" | "livetrade" | "bot" | "about"

	// Unified OpenAI Responses API settings (works with OpenAI official & Magpie gateway)
	baseURLIn    *kit.InputView
	apiKeyIn     *kit.InputView
	modelPickSel *kit.SelectView
	modelsStatus string
	models       []ai.MagpieModel
	fastModelIn  *kit.InputView
	deepModelIn  *kit.InputView
	maxTokensIn  *kit.InputView

	// General UI & market settings
	refreshIn     *kit.InputView
	themeSelect   *kit.SelectView
	schemeSelect  *kit.SelectView
	notifySwitch  *kit.SwitchView
	privacySwitch *kit.SwitchView

	// Webhooks
	feishuURLIn *kit.InputView
	feishuSecIn *kit.InputView
	dingURLIn   *kit.InputView
	dingSecIn   *kit.InputView

	// Broker & Market Data (Longbridge OpenAPI + dual-mode execution & budget cap)
	lbAppKeyIn       *kit.InputView
	lbAppSecretIn    *kit.InputView
	lbAccessTokenIn  *kit.InputView
	liveMarketSelect *kit.SelectView
	liveModeSelect   *kit.SelectView
	liveBudgetIn     *kit.InputView
	liveHKBudgetIn   *kit.InputView
	liveInitCashIn   *kit.InputView
	liveIntervalIn   *kit.InputView
	liveMaxPosIn     *kit.InputView

	toast ToastFunc
}

// NewSettingsPage creates the unified Preferences view bound to cfgMgr.
func NewSettingsPage(cfgMgr *config.Manager, onThemeChange func(mode string), onConfigChange func(), toast ToastFunc) *SettingsPage {
	cfg := cfgMgr.Get()
	s := &SettingsPage{
		cfgMgr:          cfgMgr,
		onThemeChange:   onThemeChange,
		onConfigChange:  onConfigChange,
		activeSection:   "general",
		baseURLIn:       kit.Input("").Placeholder(config.DefaultOpenAIBaseURL),
		apiKeyIn:        kit.Input("").Placeholder("sk-...（本机 Magpie 网关可留空）").Password(),
		modelPickSel:    kit.Select("").Searchable(),
		fastModelIn:     kit.Input("").Placeholder(config.DefaultFastModel),
		deepModelIn:     kit.Input("").Placeholder(config.DefaultDeepModel),
		maxTokensIn:     kit.Input("").Placeholder("8192"),
		refreshIn:       kit.Input("").Placeholder("5"),
		themeSelect:     kit.Select("", "暗色终端", "亮色洁净"),
		schemeSelect:    kit.Select("", "红涨绿跌 (A股)", "绿涨红跌 (港美)"),
		notifySwitch:    kit.Switch("", cfg.NotifyEnabled),
		privacySwitch:   kit.Switch("", cfg.PrivacyMode),
		feishuURLIn:     kit.Input("").Placeholder("https://open.feishu.cn/open-apis/bot/v2/hook/..."),
		feishuSecIn:     kit.Input("").Placeholder("留空则不签名").Password(),
		dingURLIn:       kit.Input("").Placeholder("https://oapi.dingtalk.com/robot/send?access_token=..."),
		dingSecIn:       kit.Input("").Placeholder("SEC...").Password(),
		lbAppKeyIn:       kit.Input("").Placeholder("LONGPORT_APP_KEY"),
		lbAppSecretIn:    kit.Input("").Placeholder("LONGPORT_APP_SECRET").Password(),
		lbAccessTokenIn:  kit.Input("").Placeholder("LONGPORT_ACCESS_TOKEN").Password(),
		liveMarketSelect: kit.Select("", "自动切换 (港股白天 / 美股夜间)", "仅港股 (HK · HKD)", "仅美股 (US · USD)"),
		liveModeSelect:   kit.Select("", "本地模拟撮合 (碎股)", "长桥交易接口 (整股/整手·限额)"),
		liveBudgetIn:     kit.Input("").Placeholder("100"),
		liveHKBudgetIn:   kit.Input("").Placeholder("50000"),
		liveInitCashIn:   kit.Input("").Placeholder("100"),
		liveIntervalIn:  kit.Input("").Placeholder("5"),
		liveMaxPosIn:    kit.Input("").Placeholder("35"),
		toast:           toast,
	}

	s.syncFromConfig(cfg)
	s.bindInstantPersistence()

	if cfg.IsLocalGateway() {
		s.fetchModelsWithToast(false)
	}
	return s
}

func (s *SettingsPage) syncFromConfig(cfg config.Config) {
	s.baseURLIn.SetValue(cfg.OpenAIBaseURL)
	s.apiKeyIn.SetValue(cfg.OpenAIAPIKey)
	s.fastModelIn.SetValue(cfg.FastModel)
	s.deepModelIn.SetValue(cfg.DeepModel)
	s.maxTokensIn.SetValue(strconv.Itoa(cfg.MaxTokens))
	s.refreshIn.SetValue(strconv.Itoa(cfg.RefreshSeconds))
	s.feishuURLIn.SetValue(cfg.FeishuWebhook)
	s.feishuSecIn.SetValue(cfg.FeishuSecret)
	s.dingURLIn.SetValue(cfg.DingTalkWebhook)
	s.dingSecIn.SetValue(cfg.DingTalkSecret)
	s.lbAppKeyIn.SetValue(cfg.LongbridgeAppKey)
	s.lbAppSecretIn.SetValue(cfg.LongbridgeAppSecret)
	s.lbAccessTokenIn.SetValue(cfg.LongbridgeAccessToken)
	switch cfg.LiveMarketPref() {
	case config.LiveMarketHK:
		s.liveMarketSelect.SetValue("仅港股 (HK · HKD)")
	case config.LiveMarketUS:
		s.liveMarketSelect.SetValue("仅美股 (US · USD)")
	default:
		s.liveMarketSelect.SetValue("自动切换 (港股白天 / 美股夜间)")
	}
	if cfg.IsLongbridgeExecution() {
		s.liveModeSelect.SetValue("长桥交易接口 (整股/整手·限额)")
	} else {
		s.liveModeSelect.SetValue("本地模拟撮合 (碎股)")
	}
	s.liveBudgetIn.SetValue(fmt.Sprintf("%.0f", cfg.EffectiveLiveBudgetUSD()))
	hkBudget := cfg.LiveHKMaxBudgetHKD
	if hkBudget <= 0 {
		hkBudget = 50000
	}
	s.liveHKBudgetIn.SetValue(fmt.Sprintf("%.0f", hkBudget))
	s.liveInitCashIn.SetValue(fmt.Sprintf("%.0f", cfg.LiveInitialCash))
	s.liveIntervalIn.SetValue(strconv.Itoa(cfg.LiveIntervalMinutes))
	s.liveMaxPosIn.SetValue(fmt.Sprintf("%.0f", cfg.LiveMaxPositionPct))
	s.notifySwitch.SetValue(cfg.NotifyEnabled)
	s.privacySwitch.SetValue(cfg.PrivacyMode)

	if cfg.Theme == "light" {
		s.themeSelect.SetValue("亮色洁净")
	} else {
		s.themeSelect.SetValue("暗色终端")
	}
	if cfg.ColorScheme == "us" {
		s.schemeSelect.SetValue("绿涨红跌 (港美)")
	} else {
		s.schemeSelect.SetValue("红涨绿跌 (A股)")
	}
	if s.modelsStatus == "" {
		s.modelsStatus = "支持 OpenAI 官方或本机 Magpie 网关（统一 /v1/responses 协议）"
	}
}

func (s *SettingsPage) bindInstantPersistence() {
	s.themeSelect.OnChange(func(val string) {
		mode := "dark"
		if val == "亮色洁净" {
			mode = "light"
		}
		ui.ApplyTheme(mode)
		_ = s.cfgMgr.Update(func(c *config.Config) { c.Theme = mode })
		if s.onThemeChange != nil {
			s.onThemeChange(mode)
		}
	})

	s.schemeSelect.OnChange(func(val string) {
		scheme := "cn"
		if val == "绿涨红跌 (港美)" {
			scheme = "us"
		}
		_ = s.cfgMgr.Update(func(c *config.Config) { c.ColorScheme = scheme })
	})

	s.notifySwitch.OnChange(func(on bool) {
		_ = s.cfgMgr.Update(func(c *config.Config) { c.NotifyEnabled = on })
	})

	s.privacySwitch.OnChange(func(on bool) {
		_ = s.cfgMgr.Update(func(c *config.Config) { c.PrivacyMode = on })
	})

	s.liveMarketSelect.OnChange(func(val string) {
		mkt := config.LiveMarketAuto
		switch {
		case strings.Contains(val, "仅港股"):
			mkt = config.LiveMarketHK
		case strings.Contains(val, "仅美股"):
			mkt = config.LiveMarketUS
		}
		_ = s.cfgMgr.Update(func(c *config.Config) { c.LiveMarket = mkt })
		if s.onConfigChange != nil {
			s.onConfigChange()
		}
	})

	s.liveModeSelect.OnChange(func(val string) {
		mode := config.LiveModeLocal
		if strings.HasPrefix(val, "长桥") {
			mode = config.LiveModeLongbridge
		}
		_ = s.cfgMgr.Update(func(c *config.Config) { c.LiveExecutionMode = mode })
		if s.onConfigChange != nil {
			s.onConfigChange()
		}
	})

	bindInput := func(in *kit.InputView, notifyAI bool) {
		in.OnChange(func(string) { s.persistSilent(notifyAI) })
		in.OnSubmit(func(string) { s.persistSilent(notifyAI) })
	}
	bindInput(s.baseURLIn, true)
	bindInput(s.apiKeyIn, true)
	bindInput(s.fastModelIn, true)
	bindInput(s.deepModelIn, true)
	bindInput(s.maxTokensIn, false)
	bindInput(s.refreshIn, false)
	bindInput(s.feishuURLIn, false)
	bindInput(s.feishuSecIn, false)
	bindInput(s.dingURLIn, false)
	bindInput(s.dingSecIn, false)
	bindInput(s.lbAppKeyIn, false)
	bindInput(s.lbAppSecretIn, false)
	bindInput(s.lbAccessTokenIn, false)
	bindInput(s.liveBudgetIn, true)
	bindInput(s.liveHKBudgetIn, true)
	bindInput(s.liveInitCashIn, false)
	bindInput(s.liveIntervalIn, false)
	bindInput(s.liveMaxPosIn, false)
}

// SelectSection switches the active Preferences sidebar section.
func (s *SettingsPage) SelectSection(section string) {
	switch section {
	case "general", "ai", "livetrade", "bot", "about":
		s.activeSection = section
	}
}

// SyncTheme updates the settings dropdown when the theme is toggled from the title bar.
func (s *SettingsPage) SyncTheme(mode string) {
	if mode == "light" {
		s.themeSelect.SetValue("亮色洁净")
	} else {
		s.themeSelect.SetValue("暗色终端")
	}
}

// SyncPrivacy updates the privacy switch when toggled from the title bar or shortcut.
func (s *SettingsPage) SyncPrivacy(on bool) {
	s.privacySwitch.SetValue(on)
}

func (s *SettingsPage) detectMagpie() {
	info, ok := ai.DiscoverMagpieGateway()
	if !ok {
		s.baseURLIn.SetValue(config.DefaultMagpieBaseURL)
		s.persistSilent(true)
		s.modelsStatus = "未检测到 gateway.json，已填入默认本机地址 " + config.DefaultMagpieBaseURL
		s.fetchModelsWithToast(true)
		return
	}
	s.baseURLIn.SetValue(info.BaseURL)
	s.persistSilent(true)
	ver := info.Version
	if ver != "" {
		ver = " v" + ver
	}
	s.modelsStatus = fmt.Sprintf("检测到本机 Magpie%s (%s)，正在拉取模型…", ver, info.Addr)
	s.fetchModelsWithToast(true)
}

func (s *SettingsPage) fetchModelsWithToast(notifyUser bool) {
	baseURL := ai.NormalizeMagpieBaseURL(s.baseURLIn.Value())
	apiKey := strings.TrimSpace(s.apiKeyIn.Value())
	s.baseURLIn.SetValue(baseURL)
	s.persistSilent(true)
	if notifyUser {
		s.modelsStatus = "正在拉取可用模型列表…"
	}

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		models, err := ai.FetchMagpieModels(ctx, baseURL, apiKey)
		core.Update(func() {
			if err != nil {
				s.modelsStatus = "拉取失败: " + err.Error()
				if notifyUser {
					emitToast(s.toast, kit.ToneDanger, "拉取模型失败", err.Error())
				}
				return
			}
			s.models = models
			ids := make([]string, 0, len(models))
			for _, m := range models {
				if m.ID != "" {
					ids = append(ids, m.ID)
				}
			}
			s.modelPickSel.SetOptions(ids...)
			if len(ids) > 0 && s.modelPickSel.Value() == "" {
				s.modelPickSel.SetValue(ids[0])
			}
			s.modelsStatus = fmt.Sprintf("已连接 (%s) · 共 %d 个可用模型", baseURL, len(ids))
			if notifyUser {
				emitToast(s.toast, kit.ToneSuccess, "已拉取模型列表", fmt.Sprintf("共发现 %d 个模型", len(ids)))
			}
		})
	}()
}

func (s *SettingsPage) persistSilent(notifyAI bool) {
	maxTok, err := strconv.Atoi(strings.TrimSpace(s.maxTokensIn.Value()))
	if err != nil || maxTok <= 0 {
		maxTok = 8192
	}
	refreshSec, err := strconv.Atoi(strings.TrimSpace(s.refreshIn.Value()))
	if err != nil || refreshSec < 3 {
		refreshSec = 5
	}

	_ = s.cfgMgr.Update(func(c *config.Config) {
		c.OpenAIBaseURL = strings.TrimSpace(s.baseURLIn.Value())
		c.OpenAIAPIKey = strings.TrimSpace(s.apiKeyIn.Value())
		c.FastModel = strings.TrimSpace(s.fastModelIn.Value())
		c.DeepModel = strings.TrimSpace(s.deepModelIn.Value())
		c.MaxTokens = maxTok
		c.RefreshSeconds = refreshSec
		c.FeishuWebhook = strings.TrimSpace(s.feishuURLIn.Value())
		c.FeishuSecret = strings.TrimSpace(s.feishuSecIn.Value())
		c.DingTalkWebhook = strings.TrimSpace(s.dingURLIn.Value())
		c.DingTalkSecret = strings.TrimSpace(s.dingSecIn.Value())
		c.LongbridgeAppKey = strings.TrimSpace(s.lbAppKeyIn.Value())
		c.LongbridgeAppSecret = strings.TrimSpace(s.lbAppSecretIn.Value())
		c.LongbridgeAccessToken = strings.TrimSpace(s.lbAccessTokenIn.Value())
		if v, err := strconv.ParseFloat(strings.TrimSpace(s.liveBudgetIn.Value()), 64); err == nil && v > 0 {
			c.LiveMaxBudgetUSD = v
		}
		if v, err := strconv.ParseFloat(strings.TrimSpace(s.liveHKBudgetIn.Value()), 64); err == nil && v > 0 {
			c.LiveHKMaxBudgetHKD = v
		}
		if v, err := strconv.ParseFloat(strings.TrimSpace(s.liveInitCashIn.Value()), 64); err == nil && v > 0 {
			c.LiveInitialCash = v
		}
		if v, err := strconv.Atoi(strings.TrimSpace(s.liveIntervalIn.Value())); err == nil && v >= 1 {
			c.LiveIntervalMinutes = v
		}
		if v, err := strconv.ParseFloat(strings.TrimSpace(s.liveMaxPosIn.Value()), 64); err == nil && v > 0 && v <= 100 {
			c.LiveMaxPositionPct = v
		}
	})
	if notifyAI && s.onConfigChange != nil {
		s.onConfigChange()
	}
}

func (s *SettingsPage) testWebhook() {
	s.persistSilent(false)
	cfg := s.cfgMgr.Get()
	if cfg.FeishuWebhook == "" && cfg.DingTalkWebhook == "" {
		emitToast(s.toast, kit.ToneDanger, "未配置 Webhook", "请先填写飞书或钉钉 Webhook 地址")
		return
	}
	emitToast(s.toast, kit.ToneInfo, "测试推送", "正在发送测试消息…")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		errs := notify.SendAll(ctx, cfg, "测试推送", "CortexGo 机器人推送配置测试成功！")
		core.Update(func() {
			if len(errs) > 0 {
				emitToast(s.toast, kit.ToneDanger, "测试推送失败", errs[0].Error())
			} else {
				emitToast(s.toast, kit.ToneSuccess, "测试推送成功", "飞书/钉钉机器人已收到测试消息")
			}
		})
	}()
}

// Render renders a unified, border-consistent Preferences panel inside the modal dialog.
func (s *SettingsPage) Render(cx *el.Context) el.Element {
	navItems := []struct {
		id    string
		label string
		icon  kit.IconName
	}{
		{"general", "通用与外观", kit.IconSettings},
		{"ai", "AI 模型", kit.IconFile},
		{"livetrade", "券商与行情", kit.IconCheck},
		{"bot", "推送机器人", kit.IconBell},
		{"about", "数据与关于", kit.IconInbox},
	}

	nav := el.Div().W(el.Dp(172)).P(8).Gap(4).Rounded(theme.RadiusMd).Bg(theme.Bg).Items(el.Stretch)
	for _, item := range navItems {
		it := item
		active := s.activeSection == it.id
		bg := theme.Bg
		fg := theme.Text
		iconCol := theme.Muted
		if active {
			bg = theme.Highlight
			fg = theme.PrimaryText
			iconCol = theme.PrimaryText
		}
		itemEl := el.Div().Px(10).Py(8).Rounded(theme.RadiusMd).Bg(bg).Focusable(false).Row().Items(el.Center).Gap(8).OnClick(func() {
			s.activeSection = it.id
		}).Child(
			kit.Icon(it.icon).Size(15).Color(iconCol).Render(cx),
			el.Text(it.label).TextSize(13).Bold().TextColor(fg),
		)
		if !active {
			itemEl.Hover(func(st *el.Style) { st.Bg(theme.Surface) })
		}
		nav.Child(itemEl)
	}

	var pane el.Element
	switch s.activeSection {
	case "ai":
		pane = s.renderAISection(cx)
	case "livetrade":
		pane = s.renderLiveTradeSection(cx)
	case "bot":
		pane = s.renderBotSection(cx)
	case "about":
		pane = s.renderAboutSection(cx)
	default:
		pane = s.renderGeneralSection(cx)
	}

	content := el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).ScrollY().Pr(10).Gap(14).Items(el.Stretch).Child(pane)

	return el.Div().HFull().Row().Gap(16).Items(el.Stretch).Child(nav, content)
}

func settingGroup(title string, rows ...el.Element) el.Element {
	box := el.Div().Px(14).Py(6).Rounded(theme.RadiusMd).Bg(theme.Bg).Items(el.Stretch)
	for i, r := range rows {
		if i > 0 {
			box.Child(el.Div().H(el.Dp(1)).Bg(theme.Border))
		}
		box.Child(r)
	}
	return el.Div().Gap(6).Items(el.Stretch).Child(
		el.Text(title).TextSize(12).Bold().TextColor(theme.Muted),
		box,
	)
}

func settingRow(label, desc string, ctrl el.Element) el.Element {
	left := el.Div().Grow().Gap(2).Child(
		el.Text(label).TextSize(13).Bold().TextColor(theme.Text),
	)
	if desc != "" {
		left.Child(el.Text(desc).TextSize(11).TextColor(theme.Muted))
	}
	return el.Div().Py(10).Row().Items(el.Center).Justify(el.SpaceBetween).Gap(12).Child(left, ctrl)
}

func (s *SettingsPage) renderGeneralSection(cx *el.Context) el.Element {
	return el.Div().Gap(16).Items(el.Stretch).Child(
		settingGroup("外观与交易习惯",
			settingRow("界面主题", "切换暗色终端或亮色洁净外观，实时生效",
				el.Div().W(el.Dp(176)).Child(s.themeSelect.Render(cx))),
			settingRow("涨跌配色习惯", "A 股习惯红涨绿跌，港美股习惯绿涨红跌",
				el.Div().W(el.Dp(176)).Child(s.schemeSelect.Render(cx))),
		),
		settingGroup("行情与隐私",
			settingRow("交易时段刷新间隔 (秒)", "仅在开盘时段轮询，休市自动休眠（最低 3 秒）",
				el.Div().W(el.Dp(100)).Child(s.refreshIn.Render(cx))),
			settingRow("系统桌面预警通知", "价格突破、移动止盈或共振信号触发时弹出提醒",
				s.notifySwitch.Render(cx)),
			settingRow("隐私保护模式", "默认脱敏隐藏持仓成本、股数与盈亏金额（快捷切换 ⌘⇧H）",
				s.privacySwitch.Render(cx)),
		),
	)
}

func (s *SettingsPage) renderAISection(cx *el.Context) el.Element {
	connRows := []el.Element{
		settingRow("Base URL", "OpenAI Responses 协议地址（官方或本机 Magpie 网关）",
			el.Div().W(el.Dp(290)).Child(s.baseURLIn.Render(cx))),
		settingRow("API Key", "支持 OPENAI_API_KEY 环境变量，本机 Magpie 可留空",
			el.Div().W(el.Dp(290)).Child(s.apiKeyIn.Render(cx))),
		settingRow("网关检测与模型列表", s.modelsStatus,
			el.Div().Row().Items(el.Center).Gap(6).Child(
				kit.Button("检测 Magpie", s.detectMagpie).Variant(kit.ButtonSecondary).Size(28).Render(cx),
				kit.Button("拉取模型", func() { s.fetchModelsWithToast(true) }).Variant(kit.ButtonGhost).Size(28).Render(cx),
			)),
	}
	if len(s.models) > 0 {
		pickerRow := el.Div().Py(10).Gap(8).Items(el.Stretch).Child(
			el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Child(
				el.Text("快捷应用模型").TextSize(13).Bold().TextColor(theme.Text),
				el.Text("从已拉取列表一键填入主力 / 深度模型").TextSize(11).TextColor(theme.Muted),
			),
			el.Div().Row().Items(el.Center).Gap(8).Child(
				el.Div().Grow().MinW(el.Dp(0)).Child(s.modelPickSel.Render(cx)),
				kit.Button("设为主力", func() {
					if v := strings.TrimSpace(s.modelPickSel.Value()); v != "" {
						s.fastModelIn.SetValue(v)
						s.persistSilent(true)
					}
				}).Variant(kit.ButtonSecondary).Size(30).Render(cx),
				kit.Button("设为深度", func() {
					if v := strings.TrimSpace(s.modelPickSel.Value()); v != "" {
						s.deepModelIn.SetValue(v)
						s.persistSilent(true)
					}
				}).Variant(kit.ButtonSecondary).Size(30).Render(cx),
			),
		)
		connRows = append(connRows, pickerRow)
	}

	return el.Div().Gap(16).Items(el.Stretch).Child(
		settingGroup("OpenAI Responses API（投研与直播共用）", connRows...),
		settingGroup("模型参数",
			settingRow("主力 / 直播模型", "用于快问、工具调用与 5m AI 直播交易决策",
				el.Div().W(el.Dp(290)).Child(s.fastModelIn.Render(cx))),
			settingRow("深度研判模型", "用于多空辩论与盘前/盘后复盘",
				el.Div().W(el.Dp(290)).Child(s.deepModelIn.Render(cx))),
			settingRow("最大输出 Tokens", "单次回复允许生成的最大 Token 上限",
				el.Div().W(el.Dp(100)).Child(s.maxTokensIn.Render(cx))),
		),
	)
}

func (s *SettingsPage) renderLiveTradeSection(cx *el.Context) el.Element {
	statusTxt := "未配置"
	statusCol := theme.Muted
	if s.cfgMgr.Get().IsLongbridgeConfigured() {
		statusTxt = "已配置"
		statusCol = theme.Success
	}
	return el.Div().Gap(16).Items(el.Stretch).Child(
		settingGroup("长桥证券 (Longbridge OpenAPI)",
			settingRow("连接状态", "支持环境变量 LONGPORT_APP_KEY / SECRET / ACCESS_TOKEN 自动加载",
				el.Text(statusTxt).TextSize(12).Bold().TextColor(statusCol)),
			settingRow("App Key", "长桥 OpenAPI App Key",
				el.Div().W(el.Dp(240)).Child(s.lbAppKeyIn.Render(cx))),
			settingRow("App Secret", "长桥 OpenAPI App Secret",
				el.Div().W(el.Dp(240)).Child(s.lbAppSecretIn.Render(cx))),
			settingRow("Access Token", "长桥 OpenAPI Access Token",
				el.Div().W(el.Dp(240)).Child(s.lbAccessTokenIn.Render(cx))),
		),
		settingGroup("下单执行模式与资金限额",
			settingRow("直播交易市场", "默认自动切换：白天跑港股（09:30-16:00），夜间跑美股（21:30/22:30-04:00/05:00）",
				el.Div().W(el.Dp(240)).Child(s.liveMarketSelect.Render(cx))),
			settingRow("执行模式", "本地模拟撮合（碎股不发单）或长桥交易接口（整股/整手实发至长桥模拟盘）",
				el.Div().W(el.Dp(220)).Child(s.liveModeSelect.Render(cx))),
			settingRow("长桥美股上限 (USD)", "硬上限隔离：即使长桥账户有 $2000，设 100 也最多只动用 $100",
				el.Div().W(el.Dp(100)).Child(s.liveBudgetIn.Render(cx))),
			settingRow("长桥港股上限 (HKD)", "港股硬上限隔离（默认 HK$50,000，按港交所整手下单）",
				el.Div().W(el.Dp(100)).Child(s.liveHKBudgetIn.Render(cx))),
		),
		settingGroup("模拟账户参数",
			settingRow("本地模拟本金 (USD)", "默认 $100，重置本地模拟账本后生效",
				el.Div().W(el.Dp(100)).Child(s.liveInitCashIn.Render(cx))),
			settingRow("AI 决策周期 (分钟)", "默认每 5 分钟 K 线收盘触发一次",
				el.Div().W(el.Dp(100)).Child(s.liveIntervalIn.Render(cx))),
			settingRow("单票最大仓位 (%)", "默认 35%（滑点 5 bps、过期阈值 30s 自动生效）",
				el.Div().W(el.Dp(100)).Child(s.liveMaxPosIn.Render(cx))),
		),
	)
}

func (s *SettingsPage) renderBotSection(cx *el.Context) el.Element {
	return el.Div().Gap(16).Items(el.Stretch).Child(
		settingGroup("飞书机器人",
			settingRow("飞书 Webhook", "群自定义机器人 Webhook 地址",
				el.Div().W(el.Dp(260)).Child(s.feishuURLIn.Render(cx))),
			settingRow("飞书签名密钥", "未开启签名校验可留空",
				el.Div().W(el.Dp(220)).Child(s.feishuSecIn.Render(cx))),
		),
		settingGroup("钉钉机器人",
			settingRow("钉钉 Webhook", "群自定义机器人 Webhook 地址",
				el.Div().W(el.Dp(260)).Child(s.dingURLIn.Render(cx))),
			settingRow("钉钉加签密钥", "SEC 开头的加签密钥，未开启可留空",
				el.Div().W(el.Dp(220)).Child(s.dingSecIn.Render(cx))),
			settingRow("连通性验证", "向已配置的飞书/钉钉群发送一条测试通知",
				kit.Button("发送测试推送", s.testWebhook).Variant(kit.ButtonSecondary).Size(28).Render(cx)),
		),
	)
}

func (s *SettingsPage) renderAboutSection(cx *el.Context) el.Element {
	return el.Div().Gap(16).Items(el.Stretch).Child(
		settingGroup("本地存储路径",
			settingRow("配置文件", s.cfgMgr.Path(), el.Text("JSON").TextSize(11).Mono().TextColor(theme.Muted)),
			settingRow("本地数据库目录", s.cfgMgr.Get().DataDir, el.Text("SQLite").TextSize(11).Mono().TextColor(theme.Muted)),
		),
		settingGroup("关于 CortexGo",
			settingRow("运行时与架构", "Pure Go (CGO_ENABLED=0) · Keel Native UI · OpenAI Responses API · modernc.org/sqlite",
				el.Text("Native").TextSize(11).Mono().TextColor(theme.PrimaryText)),
		),
	)
}
