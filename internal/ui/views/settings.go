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

// SettingsPage manages AI provider (Magpie / DeepSeek) configuration and terminal appearance.
type SettingsPage struct {
	cfgMgr         *config.Manager
	onThemeChange  func(mode string)
	onConfigChange func()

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

	themeSelect  *kit.SelectView
	schemeSelect *kit.SelectView
	notifySwitch *kit.SwitchView

	feishuURLIn *kit.InputView
	feishuSecIn *kit.InputView
	dingURLIn   *kit.InputView
	dingSecIn   *kit.InputView

	toast ToastFunc
}

// NewSettingsPage creates the SettingsPage bound to cfgMgr.
func NewSettingsPage(cfgMgr *config.Manager, onThemeChange func(mode string), onConfigChange func(), toast ToastFunc) *SettingsPage {
	cfg := cfgMgr.Get()
	s := &SettingsPage{
		cfgMgr:         cfgMgr,
		onThemeChange:  onThemeChange,
		onConfigChange: onConfigChange,
		providerSelect: kit.Select("AI 接入方式", providerLabelMagpie, providerLabelDeepSeek),
		apiKeyInput:    kit.Input("DeepSeek API Key").Placeholder("sk-...").Password(),
		baseURLInput:   kit.Input("DeepSeek Base URL").Placeholder(config.DefaultDeepSeekBaseURL),
		magpieURLIn:    kit.Input("Magpie 网关地址").Placeholder(config.DefaultMagpieBaseURL),
		magpieKeyIn:    kit.Input("Magpie Gateway Key (本地留空)").Placeholder("本机 127.0.0.1 留空即可，共享网关填写 key").Password(),
		magpiePickSel:  kit.Select("Magpie 模型快选 (点击拉取后可选)").Searchable(),
		fastModelIn:    kit.Input("快速问答模型").Placeholder(config.DefaultFastModel),
		deepModelIn:    kit.Input("深度研判模型").Placeholder(config.DefaultDeepModel),
		maxTokensIn:    kit.Input("最大输出 Tokens").Placeholder("8192"),
		refreshIn:      kit.Input("交易时段刷新间隔 (秒)").Placeholder("5"),
		themeSelect:    kit.Select("界面主题", "暗色终端", "亮色洁净"),
		schemeSelect:   kit.Select("涨跌配色", "红涨绿跌 (A股习惯)", "绿涨红跌 (港美习惯)"),
		notifySwitch:   kit.Switch("启用系统桌面预警通知", cfg.NotifyEnabled),
		feishuURLIn:    kit.Input("飞书机器人 Webhook").Placeholder("https://open.feishu.cn/open-apis/bot/v2/hook/..."),
		feishuSecIn:    kit.Input("飞书签名密钥 (可选)").Placeholder("留空则不签名").Password(),
		dingURLIn:      kit.Input("钉钉机器人 Webhook").Placeholder("https://oapi.dingtalk.com/robot/send?access_token=..."),
		dingSecIn:      kit.Input("钉钉加签密钥 (可选)").Placeholder("SEC...").Password(),
		toast:          toast,
	}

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

	if cfg.Theme == "light" {
		s.themeSelect.SetValue("亮色洁净")
	} else {
		s.themeSelect.SetValue("暗色终端")
	}
	if cfg.ColorScheme == "us" {
		s.schemeSelect.SetValue("绿涨红跌 (港美习惯)")
	} else {
		s.schemeSelect.SetValue("红涨绿跌 (A股习惯)")
	}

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

	return s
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
	ver := info.Version
	if ver != "" {
		ver = " v" + ver
	}
	s.magpieStatus = fmt.Sprintf("检测到本地 Magpie%s (%s)，正在拉取模型…", ver, info.Addr)
	s.fetchMagpieModels()
}

func (s *SettingsPage) fetchMagpieModels() {
	baseURL := ai.NormalizeMagpieBaseURL(s.magpieURLIn.Value())
	apiKey := strings.TrimSpace(s.magpieKeyIn.Value())
	s.magpieURLIn.SetValue(baseURL)
	s.magpieStatus = "正在连接 Magpie 拉取模型列表…"

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		models, err := ai.FetchMagpieModels(ctx, baseURL, apiKey)
		core.Update(func() {
			if err != nil {
				s.magpieStatus = "连接失败: " + err.Error()
				emitToast(s.toast, kit.ToneDanger, "Magpie 连接失败", err.Error())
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
			emitToast(s.toast, kit.ToneSuccess, "Magpie 已连接", fmt.Sprintf("成功拉取 %d 个模型", len(ids)))
		})
	}()
}

func (s *SettingsPage) save() {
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

	err = s.cfgMgr.Update(func(c *config.Config) {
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
	if err != nil {
		emitToast(s.toast, kit.ToneDanger, "保存失败", err.Error())
		return
	}
	if s.onConfigChange != nil {
		s.onConfigChange()
	}
	emitToast(s.toast, kit.ToneSuccess, "配置已保存", fmt.Sprintf("已切换至 %s 并更新配置", s.cfgMgr.Get().AIProviderDisplayName()))
}

func (s *SettingsPage) testWebhook() {
	s.save()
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

func (s *SettingsPage) Render(cx *el.Context) el.Element {
	cfg := s.cfgMgr.Get()

	aiCard := el.Div().P(20).Gap(12).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch).Child(
		el.Text("AI 模型与网关配置").TextSize(16).Bold(),
		el.Text("支持通过本地/共享 Magpie 网关统一调度多厂商模型与路由组，或直连 DeepSeek 官方 API。").TextSize(12).TextColor(theme.Muted),
		s.providerSelect.Render(cx),
	)

	if s.isMagpieSelected() {
		aiCard.Child(
			el.Div().Row().Gap(12).Child(
				el.Div().Grow().Child(s.magpieURLIn.Render(cx)),
				el.Div().Grow().Child(s.magpieKeyIn.Render(cx)),
			),
			el.Div().Row().Items(el.Center).Gap(10).Child(
				kit.Button("自动检测本地 Magpie", s.detectMagpie).Variant(kit.ButtonSecondary).Size(28).Render(cx),
				kit.Button("拉取模型列表", s.fetchMagpieModels).Variant(kit.ButtonGhost).Size(28).Render(cx),
			),
		)
		if s.magpieStatus != "" {
			aiCard.Child(el.Text(s.magpieStatus).TextSize(12).TextColor(theme.Muted))
		}
		if len(s.magpieModels) > 0 {
			aiCard.Child(
				el.Div().Row().Items(el.End).Gap(8).Child(
					el.Div().Grow().Child(s.magpiePickSel.Render(cx)),
					kit.Button("设为快速模型", func() {
						if v := strings.TrimSpace(s.magpiePickSel.Value()); v != "" {
							s.fastModelIn.SetValue(v)
						}
					}).Variant(kit.ButtonSecondary).Size(30).Render(cx),
					kit.Button("设为深度模型", func() {
						if v := strings.TrimSpace(s.magpiePickSel.Value()); v != "" {
							s.deepModelIn.SetValue(v)
						}
					}).Variant(kit.ButtonSecondary).Size(30).Render(cx),
				),
			)
		}
	} else {
		aiCard.Child(
			s.apiKeyInput.Render(cx),
			s.baseURLInput.Render(cx),
		)
	}

	aiCard.Child(
		el.Div().Row().Gap(12).Child(
			el.Div().Grow().Child(s.fastModelIn.Render(cx)),
			el.Div().Grow().Child(s.deepModelIn.Render(cx)),
		),
		el.Div().Row().Gap(12).Child(
			el.Div().Grow().Child(s.maxTokensIn.Render(cx)),
			el.Div().Grow().Child(s.refreshIn.Render(cx)),
		),
		el.Div().Row().Items(el.Center).Gap(12).Child(
			kit.Button("保存配置", s.save).Render(cx),
		),
	)

	uiCard := el.Div().P(20).Gap(12).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch).Child(
		el.Text("外观与交易习惯").TextSize(16).Bold(),
		el.Div().Row().Gap(12).Child(
			el.Div().Grow().Child(s.themeSelect.Render(cx)),
			el.Div().Grow().Child(s.schemeSelect.Render(cx)),
		),
		s.notifySwitch.Render(cx),
	)

	botCard := el.Div().P(20).Gap(12).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch).Child(
		el.Text("飞书 / 钉钉推送机器人").TextSize(16).Bold(),
		el.Text("后台信号监控触发或定时复盘完成时，自动将消息推送到飞书/钉钉群。").TextSize(12).TextColor(theme.Muted),
		el.Div().Row().Gap(12).Child(
			el.Div().Grow().Child(s.feishuURLIn.Render(cx)),
			el.Div().Grow().Child(s.feishuSecIn.Render(cx)),
		),
		el.Div().Row().Gap(12).Child(
			el.Div().Grow().Child(s.dingURLIn.Render(cx)),
			el.Div().Grow().Child(s.dingSecIn.Render(cx)),
		),
		el.Div().Row().Items(el.Center).Gap(10).Child(
			kit.Button("保存并测试推送", s.testWebhook).Variant(kit.ButtonSecondary).Size(30).Render(cx),
		),
	)

	infoCard := el.Div().P(20).Gap(6).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch).Child(
		el.Text("本地存储与架构").TextSize(16).Bold(),
		el.Text(fmt.Sprintf("配置文件: %s", s.cfgMgr.Path())).TextSize(12).Mono().TextColor(theme.Muted),
		el.Text(fmt.Sprintf("数据目录: %s", cfg.DataDir)).TextSize(12).Mono().TextColor(theme.Muted),
		el.Text("引擎栈: Pure Go (CGO_ENABLED=0) · Keel Native UI · openmodu/modu · modernc.org/sqlite").TextSize(12).TextColor(theme.Muted),
	)

	return el.Div().MaxW(el.Dp(760)).Gap(16).Items(el.Stretch).Child(aiCard, uiCard, botCard, infoCard)
}
