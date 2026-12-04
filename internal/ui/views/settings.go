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

const (
	providerLabelDeepSeek = "DeepSeek 直连"
	providerLabelMagpie   = "Magpie 网关"
)

// SettingsPage implements a unified, cohesive in-window Preferences panel
// with consistent rounded geometry, recessed groups, and instant persistence.
type SettingsPage struct {
	cfgMgr         *config.Manager
	onThemeChange  func(mode string)
	onConfigChange func()

	activeSection string // "general" | "ai" | "bot" | "about"

	providerSelect *kit.SelectView
	apiKeyInput    *kit.InputView
	baseURLInput   *kit.InputView
	magpieURLIn    *kit.InputView
	magpieKeyIn    *kit.InputView
	magpiePickSel  *kit.SelectView
	magpieStatus   string
	magpieModels   []ai.MagpieModel

	fastModelIn *kit.InputView
	deepModelIn *kit.InputView
	maxTokensIn *kit.InputView
	refreshIn   *kit.InputView

	themeSelect   *kit.SelectView
	schemeSelect  *kit.SelectView
	notifySwitch  *kit.SwitchView
	privacySwitch *kit.SwitchView

	feishuURLIn *kit.InputView
	feishuSecIn *kit.InputView
	dingURLIn   *kit.InputView
	dingSecIn   *kit.InputView

	toast ToastFunc
}

// NewSettingsPage creates the unified Preferences view bound to cfgMgr.
func NewSettingsPage(cfgMgr *config.Manager, onThemeChange func(mode string), onConfigChange func(), toast ToastFunc) *SettingsPage {
	cfg := cfgMgr.Get()
	s := &SettingsPage{
		cfgMgr:         cfgMgr,
		onThemeChange:  onThemeChange,
		onConfigChange: onConfigChange,
		activeSection:  "general",
		providerSelect: kit.Select("", providerLabelMagpie, providerLabelDeepSeek),
		apiKeyInput:    kit.Input("").Placeholder("sk-...").Password(),
		baseURLInput:   kit.Input("").Placeholder(config.DefaultDeepSeekBaseURL),
		magpieURLIn:    kit.Input("").Placeholder(config.DefaultMagpieBaseURL),
		magpieKeyIn:    kit.Input("").Placeholder("本机留空，共享网关填 key").Password(),
		magpiePickSel:  kit.Select("选择模型").Searchable(),
		fastModelIn:    kit.Input("").Placeholder(config.DefaultFastModel),
		deepModelIn:    kit.Input("").Placeholder(config.DefaultDeepModel),
		maxTokensIn:    kit.Input("").Placeholder("8192"),
		refreshIn:      kit.Input("").Placeholder("5"),
		themeSelect:    kit.Select("", "暗色终端", "亮色洁净"),
		schemeSelect:   kit.Select("", "红涨绿跌 (A股)", "绿涨红跌 (港美)"),
		notifySwitch:   kit.Switch("", cfg.NotifyEnabled),
		privacySwitch:  kit.Switch("", cfg.PrivacyMode),
		feishuURLIn:    kit.Input("").Placeholder("https://open.feishu.cn/open-apis/bot/v2/hook/..."),
		feishuSecIn:    kit.Input("").Placeholder("留空则不签名").Password(),
		dingURLIn:      kit.Input("").Placeholder("https://oapi.dingtalk.com/robot/send?access_token=..."),
		dingSecIn:      kit.Input("").Placeholder("SEC...").Password(),
		toast:          toast,
	}

	s.syncFromConfig(cfg)
	s.bindInstantPersistence()

	if cfg.AIProvider == config.AIProviderMagpie {
		s.fetchMagpieModelsSilent()
	}

	return s
}

func (s *SettingsPage) syncFromConfig(cfg config.Config) {
	if cfg.AIProvider == config.AIProviderMagpie {
		s.providerSelect.SetValue(providerLabelMagpie)
	} else {
		s.providerSelect.SetValue(providerLabelDeepSeek)
	}
	s.apiKeyInput.SetValue(cfg.DeepSeekAPIKey)
	s.baseURLInput.SetValue(cfg.DeepSeekBaseURL)
	s.magpieURLIn.SetValue(cfg.MagpieBaseURL)
	s.magpieKeyIn.SetValue(cfg.MagpieAPIKey)
	s.fastModelIn.SetValue(cfg.FastModel)
	s.deepModelIn.SetValue(cfg.DeepModel)
	s.maxTokensIn.SetValue(strconv.Itoa(cfg.MaxTokens))
	s.refreshIn.SetValue(strconv.Itoa(cfg.RefreshSeconds))
	s.feishuURLIn.SetValue(cfg.FeishuWebhook)
	s.feishuSecIn.SetValue(cfg.FeishuSecret)
	s.dingURLIn.SetValue(cfg.DingTalkWebhook)
	s.dingSecIn.SetValue(cfg.DingTalkSecret)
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
}

func (s *SettingsPage) bindInstantPersistence() {
	s.providerSelect.OnChange(func(v string) {
		if v == providerLabelMagpie {
			if strings.TrimSpace(s.magpieURLIn.Value()) == "" {
				if info, ok := ai.DiscoverMagpieGateway(); ok {
					s.magpieURLIn.SetValue(info.BaseURL)
				} else {
					s.magpieURLIn.SetValue(config.DefaultMagpieBaseURL)
				}
			}
			if strings.TrimSpace(s.fastModelIn.Value()) == config.DefaultFastModel {
				s.fastModelIn.SetValue(config.DefaultMagpieFastModel)
			}
			if strings.TrimSpace(s.deepModelIn.Value()) == config.DefaultDeepModel {
				s.deepModelIn.SetValue(config.DefaultMagpieDeepModel)
			}
		} else {
			if strings.TrimSpace(s.fastModelIn.Value()) == config.DefaultMagpieFastModel {
				s.fastModelIn.SetValue(config.DefaultFastModel)
			}
			if strings.TrimSpace(s.deepModelIn.Value()) == config.DefaultMagpieDeepModel {
				s.deepModelIn.SetValue(config.DefaultDeepModel)
			}
		}
		s.persistSilent(true)
	})

	s.themeSelect.OnChange(func(v string) {
		mode := "dark"
		if v == "亮色洁净" {
			mode = "light"
		}
		ui.ApplyTheme(mode)
		_ = s.cfgMgr.Update(func(c *config.Config) { c.Theme = mode })
		if s.onThemeChange != nil {
			s.onThemeChange(mode)
		}
	})

	s.schemeSelect.OnChange(func(v string) {
		scheme := "cn"
		if strings.HasPrefix(v, "绿涨") {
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

	bindInput := func(in *kit.InputView, notifyAI bool) {
		in.OnChange(func(string) { s.persistSilent(notifyAI) })
		in.OnSubmit(func(string) { s.persistSilent(notifyAI) })
	}
	bindInput(s.apiKeyInput, true)
	bindInput(s.baseURLInput, true)
	bindInput(s.magpieURLIn, true)
	bindInput(s.magpieKeyIn, true)
	bindInput(s.fastModelIn, true)
	bindInput(s.deepModelIn, true)
	bindInput(s.maxTokensIn, false)
	bindInput(s.refreshIn, false)
	bindInput(s.feishuURLIn, false)
	bindInput(s.feishuSecIn, false)
	bindInput(s.dingURLIn, false)
	bindInput(s.dingSecIn, false)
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

func (s *SettingsPage) isMagpieSelected() bool {
	return s.providerSelect.Value() == providerLabelMagpie
}

func (s *SettingsPage) detectMagpie() {
	info, ok := ai.DiscoverMagpieGateway()
	if !ok {
		s.magpieStatus = "未检测到本地 Magpie (gateway.json)，将使用当前网关地址测试"
		s.fetchMagpieModels()
		return
	}
	s.magpieURLIn.SetValue(info.BaseURL)
	s.persistSilent(true)
	ver := info.Version
	if ver != "" {
		ver = " v" + ver
	}
	s.magpieStatus = fmt.Sprintf("检测到本地 Magpie%s (%s)，正在拉取模型…", ver, info.Addr)
	s.fetchMagpieModels()
}

func (s *SettingsPage) fetchMagpieModels() {
	s.fetchMagpieModelsWithToast(true)
}

func (s *SettingsPage) fetchMagpieModelsSilent() {
	s.fetchMagpieModelsWithToast(false)
}

func (s *SettingsPage) fetchMagpieModelsWithToast(notifyUser bool) {
	baseURL := ai.NormalizeMagpieBaseURL(s.magpieURLIn.Value())
	apiKey := strings.TrimSpace(s.magpieKeyIn.Value())
	s.magpieURLIn.SetValue(baseURL)
	if notifyUser {
		s.magpieStatus = "正在连接 Magpie 拉取模型列表…"
	}

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		models, err := ai.FetchMagpieModels(ctx, baseURL, apiKey)
		core.Update(func() {
			if err != nil {
				s.magpieStatus = "连接失败: " + err.Error()
				if notifyUser {
					emitToast(s.toast, kit.ToneDanger, "Magpie 连接失败", err.Error())
				}
				return
			}
			s.magpieModels = models
			ids := make([]string, 0, len(models))
			for _, m := range models {
				if m.ID != "" {
					ids = append(ids, m.ID)
				}
			}
			s.magpiePickSel.SetOptions(ids...)
			if len(ids) > 0 && s.magpiePickSel.Value() == "" {
				s.magpiePickSel.SetValue(ids[0])
			}
			s.magpieStatus = fmt.Sprintf("已连接 Magpie (%s) · 共 %d 个可用模型", baseURL, len(ids))
			if notifyUser {
				emitToast(s.toast, kit.ToneSuccess, "Magpie 已连接", fmt.Sprintf("成功拉取 %d 个模型", len(ids)))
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

	provider := config.AIProviderDeepSeek
	if s.isMagpieSelected() {
		provider = config.AIProviderMagpie
	}

	_ = s.cfgMgr.Update(func(c *config.Config) {
		c.AIProvider = provider
		c.DeepSeekAPIKey = strings.TrimSpace(s.apiKeyInput.Value())
		c.DeepSeekBaseURL = strings.TrimSpace(s.baseURLInput.Value())
		c.MagpieBaseURL = ai.NormalizeMagpieBaseURL(s.magpieURLIn.Value())
		c.MagpieAPIKey = strings.TrimSpace(s.magpieKeyIn.Value())
		c.FastModel = strings.TrimSpace(s.fastModelIn.Value())
		c.DeepModel = strings.TrimSpace(s.deepModelIn.Value())
		c.MaxTokens = maxTok
		c.RefreshSeconds = refreshSec
		c.FeishuWebhook = strings.TrimSpace(s.feishuURLIn.Value())
		c.FeishuSecret = strings.TrimSpace(s.feishuSecIn.Value())
		c.DingTalkWebhook = strings.TrimSpace(s.dingURLIn.Value())
		c.DingTalkSecret = strings.TrimSpace(s.dingSecIn.Value())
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
		{"ai", "AI 模型与网关", kit.IconFile},
		{"bot", "推送机器人", kit.IconBell},
		{"about", "数据与关于", kit.IconInbox},
	}

	nav := el.Div().W(el.Dp(164)).P(8).Gap(4).Rounded(theme.RadiusMd).Bg(theme.Bg).Items(el.Stretch)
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
		nav.Child(el.Div().Px(10).Py(8).Rounded(theme.RadiusMd).Bg(bg).Row().Items(el.Center).Gap(8).OnClick(func() {
			s.activeSection = it.id
		}).Child(
			kit.Icon(it.icon).Size(15).Color(iconCol).Render(cx),
			el.Text(it.label).TextSize(13).Bold().TextColor(fg),
		))
	}

	var pane el.Element
	switch s.activeSection {
	case "ai":
		pane = s.renderAISection(cx)
	case "bot":
		pane = s.renderBotSection(cx)
	case "about":
		pane = s.renderAboutSection(cx)
	default:
		pane = s.renderGeneralSection(cx)
	}

	content := el.Div().Grow().MinH(el.Dp(0)).ScrollY().Pr(6).Gap(14).Items(el.Stretch).Child(pane)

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
	var connRows []el.Element
	connRows = append(connRows, settingRow("AI 服务提供方", "本地/共享 Magpie 网关或直连 DeepSeek 官方 API",
		el.Div().W(el.Dp(176)).Child(s.providerSelect.Render(cx))))

	if s.isMagpieSelected() {
		connRows = append(connRows,
			settingRow("Magpie 网关地址", "本机默认 127.0.0.1:3425/v1",
				el.Div().W(el.Dp(240)).Child(s.magpieURLIn.Render(cx))),
			settingRow("Gateway Key", "本机免密可留空，共享网关填写密钥",
				el.Div().W(el.Dp(240)).Child(s.magpieKeyIn.Render(cx))),
			settingRow("网关检测与模型拉取", s.magpieStatus,
				el.Div().Row().Items(el.Center).Gap(6).Child(
					kit.Button("自动检测", s.detectMagpie).Variant(kit.ButtonSecondary).Size(28).Render(cx),
					kit.Button("拉取模型", s.fetchMagpieModels).Variant(kit.ButtonGhost).Size(28).Render(cx),
				)),
		)
		if len(s.magpieModels) > 0 {
			connRows = append(connRows, settingRow("快捷应用模型", "从已拉取列表一键设为快速/深度模型",
				el.Div().Row().Items(el.Center).Gap(6).Child(
					el.Div().W(el.Dp(160)).Child(s.magpiePickSel.Render(cx)),
					kit.Button("快问", func() {
						if v := strings.TrimSpace(s.magpiePickSel.Value()); v != "" {
							s.fastModelIn.SetValue(v)
							s.persistSilent(true)
						}
					}).Variant(kit.ButtonSecondary).Size(26).Render(cx),
					kit.Button("深度", func() {
						if v := strings.TrimSpace(s.magpiePickSel.Value()); v != "" {
							s.deepModelIn.SetValue(v)
							s.persistSilent(true)
						}
					}).Variant(kit.ButtonSecondary).Size(26).Render(cx),
				)))
		}
	} else {
		connRows = append(connRows,
			settingRow("DeepSeek API Key", "从 DeepSeek 开放平台获取",
				el.Div().W(el.Dp(240)).Child(s.apiKeyInput.Render(cx))),
			settingRow("DeepSeek Base URL", "默认 https://api.deepseek.com/v1",
				el.Div().W(el.Dp(240)).Child(s.baseURLInput.Render(cx))),
		)
	}

	return el.Div().Gap(16).Items(el.Stretch).Child(
		settingGroup("接入方式与凭证", connRows...),
		settingGroup("模型与输出参数",
			settingRow("快速问答模型", "用于日常快问、工具调用与提示词回放",
				el.Div().W(el.Dp(240)).Child(s.fastModelIn.Render(cx))),
			settingRow("深度研判模型", "用于 5 阶段多空辩论与盘前/盘后复盘",
				el.Div().W(el.Dp(240)).Child(s.deepModelIn.Render(cx))),
			settingRow("最大输出 Tokens", "单次回复允许生成的最大 Token 上限",
				el.Div().W(el.Dp(100)).Child(s.maxTokensIn.Render(cx))),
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
			settingRow("运行时与架构", "Pure Go (CGO_ENABLED=0) · Keel Native UI · openmodu/modu · modernc.org/sqlite",
				el.Text("Native").TextSize(11).Mono().TextColor(theme.PrimaryText)),
		),
	)
}
