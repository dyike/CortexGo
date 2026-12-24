package views

import (
	"context"
	"fmt"
	"image/color"
	"strconv"
	"strings"
	"time"

	"github.com/dyike/keel/ui/core"
	"github.com/dyike/keel/ui/el"
	"github.com/dyike/keel/ui/kit"
	"github.com/dyike/keel/ui/markdown"
	"github.com/dyike/keel/ui/theme"

	"github.com/dyike/CortexGo/internal/backtest"
	"github.com/dyike/CortexGo/internal/config"
	"github.com/dyike/CortexGo/internal/market"
	"github.com/dyike/CortexGo/internal/monitor"
	"github.com/dyike/CortexGo/internal/storage"
	"github.com/dyike/CortexGo/internal/ui"
	"github.com/dyike/CortexGo/internal/ui/chart"
)

// MonitorPage manages price/signal alerts, DeepSeek reviews, trade plans, backtesting, and cron tasks.
type MonitorPage struct {
	cfgMgr      *config.Manager
	db          *storage.DB
	marketSvc   *market.Service
	monitorEng  *monitor.Engine
	onOpenKLine func(symbol, name string)

	tabGroup  *kit.ToggleGroupView
	activeTab string // "alerts" | "review" | "plans" | "backtest" | "cron"

	// Alert creation controls
	symInput    *kit.InputView
	kindSelect  *kit.SelectView
	threshInput *kit.InputView

	rules    []storage.AlertRule
	logs     []storage.SignalLog
	logTable *kit.TableView
	scanning bool

	// Review controls
	reports         []storage.ReviewReport
	reviewFilter    string // "" | "daily" | "weekly" | "monthly" | "morning"
	activeRepID     int64
	reviewDoc       *markdown.Doc
	liveReview      string
	reviewScrollVer int
	generating      bool

	// Trade plans & journal
	planSymIn  *kit.InputView
	planDirSel *kit.SelectView
	planNoteIn *kit.InputView
	plans      []storage.TradePlan

	// Recommendations & strategy/portfolio/prompt backtest
	btSubGrp      *kit.ToggleGroupView
	btSubMode     string // "strategy" | "portfolio" | "prompt" | "recommend"
	stratSymIn    *kit.InputView
	stratKindSel  *kit.SelectView
	stratSLIn     *kit.InputView
	stratTPIn     *kit.InputView
	stratRes      *backtest.StrategyResult
	stratRunning  bool

	portSymsIn    *kit.InputView
	portMaxPosIn  *kit.InputView
	portTrailIn   *kit.InputView
	portTimingMA  int
	portRes       *backtest.PortfolioResult
	portRunning   bool

	replaySymIn   *kit.InputView
	replayTplSel  *kit.SelectView
	replayRes     *backtest.PromptReplayResult
	replayRunning bool

	recs        []storage.Recommendation
	btStats     backtest.Stats
	backtesting bool

	// Cron tasks
	cronTasks []storage.CronTask

	toast ToastFunc
}

// NewMonitorPage constructs the Monitor & Review page.
func NewMonitorPage(
	cfgMgr *config.Manager,
	db *storage.DB,
	marketSvc *market.Service,
	monitorEng *monitor.Engine,
	onOpenKLine func(symbol, name string),
	toast ToastFunc,
) *MonitorPage {
	p := &MonitorPage{
		cfgMgr:       cfgMgr,
		db:           db,
		marketSvc:    marketSvc,
		monitorEng:   monitorEng,
		onOpenKLine:  onOpenKLine,
		activeTab:    "alerts",
		symInput:     kit.Input("").Placeholder("代码 如 600519 / NVDA"),
		kindSelect:   kit.Select("", "价格突破", "价格跌破", "涨幅超%", "跌幅超%", "日K多指标共振", "移动止盈回撤%", "跌破MA均线", "放量突破%"),
		threshInput:  kit.Input("").Placeholder("阈值 如 1600 / 8"),
		reviewDoc:    markdown.New("").StreamFade(true),
		planSymIn:    kit.Input("").Placeholder("标的代码"),
		planDirSel:   kit.Select("", "买入", "卖出", "观望", "复盘笔记"),
		planNoteIn:   kit.Input("").Placeholder("操作逻辑、触发条件、止损位或交易复盘记录…"),
		btSubMode:    "strategy",
		stratSymIn:   kit.Input("").Placeholder("股票代码，如 600519"),
		stratKindSel: kit.Select("", "多指标共振买卖点", "MA5/MA20 双均线趋势", "MACD 金叉死叉", "神奇九转反转", "MASS 梅斯反转"),
		stratSLIn:    kit.Input("").Placeholder("止损% (默认8)"),
		stratTPIn:    kit.Input("").Placeholder("止盈% (默认20)"),
		portSymsIn:   kit.Input("").Placeholder("逗号分隔代码(留空用自选股/核心龙头)"),
		portMaxPosIn: kit.Input("").Placeholder("最大持仓数 (默认4)"),
		portTrailIn:  kit.Input("").Placeholder("移动止盈% (默认10)"),
		portTimingMA: 20,
		replaySymIn:  kit.Input("").Placeholder("回放标的，如 600519"),
		replayTplSel: kit.Select("", "多维技术诊股", "板块资金轮动扫描", "自选股持仓体检", "游资与筹码分析"),
		toast:        toast,
	}
	p.kindSelect.SetValue("日K多指标共振")
	p.planDirSel.SetValue("买入")
	p.stratSymIn.SetValue("sh600519")
	p.stratKindSel.SetValue("多指标共振买卖点")
	p.stratSLIn.SetValue("8")
	p.stratTPIn.SetValue("20")
	p.portMaxPosIn.SetValue("4")
	p.portTrailIn.SetValue("10")
	p.replaySymIn.SetValue("sh600519")
	p.replayTplSel.SetValue("多维技术诊股")

	p.symInput.OnSubmit(func(string) { p.addRule() })
	p.threshInput.OnSubmit(func(string) { p.addRule() })
	p.stratSymIn.OnSubmit(func(string) { p.runStrategyBacktest() })
	p.stratSLIn.OnSubmit(func(string) { p.runStrategyBacktest() })
	p.stratTPIn.OnSubmit(func(string) { p.runStrategyBacktest() })
	p.replaySymIn.OnSubmit(func(string) { p.runPromptReplay() })
	p.reloadPromptTemplates()

	p.btSubGrp = kit.ToggleGroup("策略回测", "组合实战回测", "提示词回放", "AI推荐统计").OnChange(func(vals []string) {
		if len(vals) == 0 {
			return
		}
		switch vals[0] {
		case "组合实战回测":
			p.btSubMode = "portfolio"
		case "提示词回放":
			p.btSubMode = "prompt"
			p.reloadPromptTemplates()
		case "AI推荐统计":
			p.btSubMode = "recommend"
			p.reloadBacktest()
		default:
			p.btSubMode = "strategy"
		}
	})
	p.btSubGrp.SetValue("策略回测")

	p.tabGroup = kit.ToggleGroup("信号监控", "盘前与复盘", "操作计划", "回测分析", "定时任务").OnChange(func(vals []string) {
		if len(vals) == 0 {
			return
		}
		switch vals[0] {
		case "盘前与复盘":
			p.activeTab = "review"
			p.reloadReviews()
		case "操作计划":
			p.activeTab = "plans"
			p.reloadPlans()
		case "回测分析":
			p.activeTab = "backtest"
			p.reloadBacktest()
		case "定时任务":
			p.activeTab = "cron"
			p.reloadCron()
		default:
			p.activeTab = "alerts"
			p.reloadAlerts()
		}
	})
	p.tabGroup.SetValue("信号监控")

	p.logTable = kit.Table(
		kit.Col("触发时间").Width(136).Cell(func(_ *el.Context, row int) el.Element {
			if row < 0 || row >= len(p.logs) {
				return el.Text("—")
			}
			return el.Text(p.logs[row].CreatedAt.Format("01-02 15:04:05")).TextSize(12).Mono().TextColor(theme.Muted)
		}),
		kit.Col("标的").Width(130).Cell(func(_ *el.Context, row int) el.Element {
			if row < 0 || row >= len(p.logs) {
				return el.Text("—")
			}
			l := p.logs[row]
			return el.Div().Gap(1).Child(
				el.Text(l.Name).TextSize(12).Bold(),
				el.Text(market.DisplayCode(l.Symbol)).TextSize(10).Mono().TextColor(theme.Muted),
			)
		}),
		kit.Col("方向").Width(72).Cell(func(_ *el.Context, row int) el.Element {
			if row < 0 || row >= len(p.logs) {
				return el.Text("—")
			}
			mc := ui.GetMarketColors(p.cfgMgr.Get().ColorScheme)
			dir := p.logs[row].Direction
			lbl, col := "预警", theme.PrimaryText
			if dir == "buy" {
				lbl, col = "买点 B", mc.Up
			} else if dir == "sell" {
				lbl, col = "卖点 S", mc.Down
			}
			return el.Text(lbl).TextSize(12).Bold().TextColor(col)
		}),
		kit.Col("触发价").Width(84).Numeric().Cell(func(_ *el.Context, row int) el.Element {
			if row < 0 || row >= len(p.logs) {
				return el.Text("—")
			}
			return el.Text(formatPriceOrDash(p.logs[row].Price)).TextSize(12).Mono()
		}),
		kit.Col("信号说明").Flex(2).Cell(func(_ *el.Context, row int) el.Element {
			if row < 0 || row >= len(p.logs) {
				return el.Text("—")
			}
			l := p.logs[row]
			return el.Text(l.Title + " — " + l.Detail).TextSize(12)
		}),
	).Fill().Stripe(true).RowHeight(42).Empty("暂无触发信号流水，添加监控规则后点击「立即扫描」")

	p.logTable.OnActivate(func(row int) {
		if row >= 0 && row < len(p.logs) && p.onOpenKLine != nil {
			l := p.logs[row]
			p.onOpenKLine(l.Symbol, l.Name)
		}
	})

	p.reloadAlerts()
	p.reloadReviews()
	p.reloadPlans()
	p.reloadBacktest()
	p.reloadCron()
	return p
}

func (p *MonitorPage) reloadPlans() {
	if list, err := p.db.ListTradePlans(60); err == nil {
		p.plans = list
	}
}

func (p *MonitorPage) reloadBacktest() {
	if list, err := p.db.ListRecommendations(100); err == nil {
		p.recs = list
		p.btStats = backtest.ComputeStats(list)
	}
}

func (p *MonitorPage) reloadCron() {
	if list, err := p.db.ListCronTasks(); err == nil {
		p.cronTasks = list
	}
}

func (p *MonitorPage) showAlert(tone kit.Tone, title, desc string) {
	emitToast(p.toast, tone, title, desc)
}

func (p *MonitorPage) runBacktest() {
	if p.backtesting {
		return
	}
	p.backtesting = true
	p.showAlert(kit.ToneInfo, "执行回测", "正在拉取历史 K 线与沪深300基准…")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		stats, err := backtest.RunRecommendations(ctx, p.db, p.marketSvc)
		core.Update(func() {
			p.backtesting = false
			if err != nil {
				p.showAlert(kit.ToneDanger, "回测失败", err.Error())
				return
			}
			p.reloadBacktest()
			p.showAlert(kit.ToneSuccess, "回测完成", fmt.Sprintf("共 %d 条记录，5日胜率 %.1f%%", stats.TestedCount, stats.WinRate5D))
		})
	}()
}

// RefreshLogs reloads signal logs from SQLite (called when background scanner fires).
func (p *MonitorPage) RefreshLogs() {
	p.reloadAlerts()
}

func (p *MonitorPage) reloadAlerts() {
	if rules, err := p.db.ListAlertRules(); err == nil {
		p.rules = rules
	}
	if logs, err := p.db.ListSignalLogs(100); err == nil {
		p.logs = logs
		rows := make([][]string, len(logs))
		for i, l := range logs {
			rows[i] = []string{
				l.CreatedAt.Format("01-02 15:04:05"),
				l.Name + " " + market.DisplayCode(l.Symbol),
				l.Direction,
				formatPriceOrDash(l.Price),
				l.Title + " " + l.Detail,
			}
		}
		p.logTable.SetRows(rows)
	}
}

func (p *MonitorPage) reloadPromptTemplates() {
	tpls, err := p.db.ListPromptTemplates()
	if err != nil || len(tpls) == 0 {
		return
	}
	names := make([]string, 0, len(tpls))
	for _, t := range tpls {
		if t.Name != "" {
			names = append(names, t.Name)
		}
	}
	if len(names) == 0 {
		return
	}
	cur := p.replayTplSel.Value()
	p.replayTplSel.SetOptions(names...)
	found := false
	for _, n := range names {
		if n == cur {
			found = true
			break
		}
	}
	if found {
		p.replayTplSel.SetValue(cur)
	} else {
		p.replayTplSel.SetValue(names[0])
	}
}

func (p *MonitorPage) reloadReviews() {
	if reps, err := p.db.ListReviewReports(30); err == nil {
		p.reports = reps
		if p.activeRepID == 0 && len(reps) > 0 {
			p.selectReport(reps[0])
		}
	}
}

func (p *MonitorPage) selectReport(r storage.ReviewReport) {
	p.activeRepID = r.ID
	p.reviewDoc.SetStreaming(false)
	p.reviewDoc.SetSource(r.Content)
}

func (p *MonitorPage) addRule() {
	rawSym := strings.TrimSpace(p.symInput.Value())
	if rawSym == "" {
		p.showAlert(kit.ToneDanger, "参数缺失", "请输入要监控的股票代码")
		return
	}
	canon, _ := market.NormalizeSymbol(rawSym)
	kind := "signal_resonance"
	switch p.kindSelect.Value() {
	case "价格突破":
		kind = "price_above"
	case "价格跌破":
		kind = "price_below"
	case "涨幅超%":
		kind = "pct_above"
	case "跌幅超%":
		kind = "pct_below"
	case "移动止盈回撤%":
		kind = "trailing_stop"
	case "跌破MA均线":
		kind = "ma_below"
	case "放量突破%":
		kind = "vol_breakout"
	}
	var thresh float64
	if kind != "signal_resonance" {
		v, err := strconv.ParseFloat(strings.TrimSpace(p.threshInput.Value()), 64)
		if err != nil || v <= 0 {
			p.showAlert(kit.ToneDanger, "阈值无效", "请输入有效的正数阈值")
			return
		}
		thresh = v
	}

	_, err := p.db.AddAlertRule(storage.AlertRule{
		Symbol:    canon,
		Name:      market.DisplayCode(canon),
		Kind:      kind,
		Threshold: thresh,
		Enabled:   true,
	})
	if err != nil {
		p.showAlert(kit.ToneDanger, "添加规则失败", err.Error())
		return
	}
	p.symInput.SetValue("")
	p.threshInput.SetValue("")
	p.showAlert(kit.ToneSuccess, "已添加监控规则", market.DisplayCode(canon))
	p.reloadAlerts()
}

func (p *MonitorPage) scanNow() {
	if p.scanning {
		return
	}
	p.scanning = true
	p.showAlert(kit.ToneInfo, "扫描中", "正在扫描监控池…")

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		fired, err := p.monitorEng.ScanNow(ctx)
		core.Update(func() {
			p.scanning = false
			if err != nil {
				p.showAlert(kit.ToneDanger, "扫描失败", err.Error())
				return
			}
			p.reloadAlerts()
			if len(fired) == 0 {
				p.showAlert(kit.ToneInfo, "扫描完成", "当前无新增触发信号")
			} else {
				p.showAlert(kit.ToneSuccess, "扫描完成", fmt.Sprintf("触发 %d 条新信号", len(fired)))
			}
		})
	}()
}

func (p *MonitorPage) generateReview(kind string) {
	if p.generating {
		return
	}
	if !p.cfgMgr.Get().IsAIConfigured() {
		p.showAlert(kit.ToneDanger, "未配置 AI 模型", "请先前往「偏好设置 → AI 模型 (Responses)」配置 Base URL 与 API Key")
		return
	}
	p.generating = true
	p.liveReview = ""
	p.activeRepID = -1
	p.reviewScrollVer++
	p.reviewDoc.SetStreaming(true)
	p.reviewDoc.SetSource("正在调用 " + p.cfgMgr.Get().AIProviderDisplayName() + " 采集大盘、板块资金、快讯与自选股数据，请稍候…")
	p.showAlert(kit.ToneInfo, "正在生成报告", p.cfgMgr.Get().AIProviderDisplayName()+" 正在汇总行情与快讯数据…")

	firstChunk := true
	batcher := newStreamBatcher(func(_, chunk string) {
		core.Update(func() {
			if firstChunk {
				firstChunk = false
				p.reviewDoc.SetSource("")
			}
			p.liveReview += chunk
			p.reviewDoc.Append(chunk)
		})
	})

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		rep, err := p.monitorEng.GenerateReview(ctx, kind, func(delta string) {
			batcher.Push("text", delta)
		})
		batcher.Flush()
		core.Update(func() {
			p.generating = false
			p.reviewDoc.SetStreaming(false)
			if err != nil {
				p.showAlert(kit.ToneDanger, "生成失败", err.Error())
				return
			}
			p.showAlert(kit.ToneSuccess, "已生成并归档", rep.Title)
			p.reloadReviews()
			p.selectReport(rep)
		})
	}()
}

func (p *MonitorPage) Render(cx *el.Context) el.Element {
	topBar := el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Child(
		p.tabGroup.Render(cx),
	)

	var body el.Element
	switch p.activeTab {
	case "review":
		body = el.Div().Grow().MinH(el.Dp(0)).Row().Gap(20).Items(el.Stretch).Child(
			p.renderReviewList(cx),
			p.renderReviewContent(cx),
		)
	case "plans":
		body = p.renderPlans(cx)
	case "backtest":
		body = p.renderBacktest(cx)
	case "cron":
		body = p.renderCron(cx)
	default:
		body = p.renderAlerts(cx)
	}

	return el.Div().HFull().Items(el.Stretch).P(16).Gap(12).Child(
		topBar,
		el.Div().Grow().MinH(el.Dp(0)).Items(el.Stretch).Child(body),
	)
}

func (p *MonitorPage) renderAlerts(cx *el.Context) el.Element {
	addBar := el.Div().P(12).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Row().Items(el.Center).Gap(8).Child(
		el.Div().W(el.Dp(188)).Child(p.symInput.Render(cx)),
		el.Div().W(el.Dp(172)).Child(p.kindSelect.Render(cx)),
		el.Div().W(el.Dp(156)).Child(p.threshInput.Render(cx)),
		kit.Button("添加监控", p.addRule).Icon(kit.IconPlus).Size(32).Render(cx),
		el.Div().W(el.Dp(88)).Child(
			kit.Button("立即扫描", p.scanNow).Loading(p.scanning).Variant(kit.ButtonSecondary).Size(32).Render(cx),
		),
	)

	rulesBox := el.Div().P(14).Gap(6).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch).Child(
		el.Text(fmt.Sprintf("监控规则池 (%d 条 · 交易时段每 60 秒自动扫描)", len(p.rules))).TextSize(13).Bold(),
	)
	if len(p.rules) == 0 {
		rulesBox.Child(el.Text("暂无监控规则。支持价格突破/跌破、涨跌幅预警与日K多指标共振买卖点。").TextSize(12).TextColor(theme.Muted))
	} else {
		for _, r := range p.rules {
			rule := r
			desc := ruleKindLabel(rule.Kind, rule.Threshold)
			rulesBox.Child(el.Div().Px(10).Py(6).Rounded(theme.RadiusSm).Bg(theme.Bg).Row().Items(el.Center).Justify(el.SpaceBetween).Child(
				el.Div().Row().Items(el.Center).Gap(10).Child(
					el.Text(market.DisplayCode(rule.Symbol)).TextSize(12).Mono().Bold(),
					el.Text(desc).TextSize(12).TextColor(theme.Muted),
				),
				el.Div().Row().Items(el.Center).Gap(6).Child(
					kit.Button(enabledLabel(rule.Enabled), func() {
						_ = p.db.SetAlertRuleEnabled(rule.ID, !rule.Enabled)
						p.reloadAlerts()
					}).Variant(kit.ButtonGhost).Size(24).Render(cx),
					kit.Button("", func() {
						_ = p.db.DeleteAlertRule(rule.ID)
						p.reloadAlerts()
					}).Icon(kit.IconTrash).Variant(kit.ButtonGhost).Size(24).Render(cx),
				),
			))
		}
	}

	logBox := el.Div().Grow().MinH(el.Dp(200)).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch).Child(
		p.logTable.Render(cx),
	)

	return el.Div().Grow().MinH(el.Dp(0)).Gap(10).Items(el.Stretch).Child(addBar, rulesBox, logBox)
}

func (p *MonitorPage) renderReviewList(cx *el.Context) el.Element {
	actions := el.Div().Gap(6).Items(el.Stretch).Child(
		el.Div().Row().Gap(6).Child(
			el.Div().Grow().Child(kit.Button("每日复盘", func() { p.generateReview("daily") }).Loading(p.generating).Size(28).Render(cx)),
			el.Div().Grow().Child(kit.Button("盘前必读", func() { p.generateReview("morning") }).Variant(kit.ButtonSecondary).Size(28).Render(cx)),
		),
		el.Div().Row().Gap(6).Child(
			el.Div().Grow().Child(kit.Button("每周复盘", func() { p.generateReview("weekly") }).Variant(kit.ButtonSecondary).Size(28).Render(cx)),
			el.Div().Grow().Child(kit.Button("每月复盘", func() { p.generateReview("monthly") }).Variant(kit.ButtonSecondary).Size(28).Render(cx)),
		),
	)

	filterStrip := el.Div().Row().Wrap().Items(el.Center).Gap(4)
	for _, f := range []struct{ id, label string }{
		{"", "全部"},
		{"daily", "日"},
		{"weekly", "周"},
		{"monthly", "月"},
		{"morning", "盘前"},
	} {
		fid := f.id
		active := p.reviewFilter == fid
		bg := theme.Subtle
		fg := theme.Muted
		if active {
			bg = theme.Primary
			fg = theme.RGB(0xFFFFFF)
		}
		pill := el.Div().Px(7).Py(2).Rounded(theme.RadiusSm).Bg(bg).Focusable(false).NoShrink().
			OnClick(func() { p.reviewFilter = fid }).
			Child(el.Text(f.label).TextSize(10).Bold().MaxLines(1).NoShrink().TextColor(fg))
		if !active {
			pill.Hover(func(st *el.Style) { st.Bg(theme.Highlight) })
		}
		filterStrip.Child(pill)
	}

	list := el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).ScrollY().Pr(10).Gap(4).Items(el.Stretch)
	shown := 0
	for _, r := range p.reports {
		rep := r
		if p.reviewFilter != "" && rep.Kind != p.reviewFilter {
			continue
		}
		shown++
		bg := theme.Surface
		if rep.ID == p.activeRepID {
			bg = theme.Highlight
		}
		badge := "日复盘"
		switch rep.Kind {
		case "morning":
			badge = "盘前"
		case "weekly":
			badge = "周复盘"
		case "monthly":
			badge = "月复盘"
		}
		list.Child(el.Div().Px(10).Py(8).Gap(3).Rounded(theme.RadiusMd).Bg(bg).Focusable(false).OnClick(func() {
			p.selectReport(rep)
		}).Child(
			el.Div().MinW(el.Dp(0)).Row().Items(el.Center).Justify(el.SpaceBetween).Gap(6).Child(
				el.Text(rep.Title).TextSize(12).Bold().MaxLines(1).Grow().MinW(el.Dp(0)),
				kit.Button("", func() {
					_ = p.db.DeleteReviewReport(rep.ID)
					p.reloadReviews()
				}).Icon(kit.IconTrash).Variant(kit.ButtonGhost).Size(20).Render(cx),
			),
			el.Div().Row().Items(el.Center).Gap(6).Child(
				el.Text(badge).TextSize(10).TextColor(theme.PrimaryText),
				el.Text(rep.ReportDate).TextSize(10).Mono().TextColor(theme.Muted),
			),
		))
	}
	if shown == 0 {
		list.Child(el.Text("暂无复盘归档，点击上方按钮由 AI 一键生成每日 / 每周 / 每月交易复盘。").TextSize(12).TextColor(theme.Muted).P(8))
	}

	return el.Div().W(el.Dp(240)).P(12).Gap(10).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch).Child(
		el.Text("交易复盘归档").TextSize(13).Bold().TextColor(theme.Muted),
		actions,
		filterStrip,
		list,
	)
}

func (p *MonitorPage) renderReviewContent(cx *el.Context) el.Element {
	inner := el.Div().ID("monitor-review-scroll").Grow().MinH(el.Dp(0)).P(20).ScrollY().StickToBottom().ScrollToEndOn(p.reviewScrollVer).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch)
	if p.activeRepID == 0 && !p.generating {
		inner.Child(
			el.Text("盘前策略与每日复盘").TextSize(18).Bold(),
			el.Text("点击左侧「盘前必读」或「每日复盘」，AI 将自动汇总大盘指数、主力资金流向、财联社快讯与自选股表现，生成 Markdown 投研报告并归档。").TextSize(13).TextColor(theme.Muted),
		)
	} else {
		inner.Child(p.reviewDoc.Render(cx))
	}
	return inner
}

func (p *MonitorPage) renderPlans(cx *el.Context) el.Element {
	addBar := el.Div().P(12).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Row().Items(el.Center).Gap(8).Child(
		el.Div().W(el.Dp(140)).Child(p.planSymIn.Render(cx)),
		el.Div().W(el.Dp(100)).Child(p.planDirSel.Render(cx)),
		el.Div().Grow().Child(p.planNoteIn.Render(cx)),
		kit.Button("记录计划", func() {
			sym, note := strings.TrimSpace(p.planSymIn.Value()), strings.TrimSpace(p.planNoteIn.Value())
			if sym == "" && note == "" {
				return
			}
			canon, _ := market.NormalizeSymbol(sym)
			_, _ = p.db.AddTradePlan(storage.TradePlan{
				Symbol:    canon,
				Name:      market.DisplayCode(canon),
				Direction: p.planDirSel.Value(),
				Note:      note,
				Status:    "待执行",
			})
			p.planSymIn.SetValue("")
			p.planNoteIn.SetValue("")
			p.reloadPlans()
		}).Icon(kit.IconPlus).Size(32).Render(cx),
	)

	listCard := el.Div().Grow().MinH(el.Dp(0)).P(14).Gap(8).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch)
	list := el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).ScrollY().Pr(10).Gap(8).Items(el.Stretch)
	if len(p.plans) == 0 {
		list.Child(el.Text("暂无每日操作计划与交易日志。").TextSize(12).TextColor(theme.Muted).P(10))
	}
	for _, pl := range p.plans {
		item := pl
		nextStatus := "已执行"
		if item.Status == "已执行" {
			nextStatus = "待执行"
		}
		list.Child(el.Div().Px(12).Py(10).Rounded(theme.RadiusMd).Bg(theme.Bg).Row().Items(el.Center).Justify(el.SpaceBetween).Gap(8).Child(
			el.Div().Gap(3).Child(
				el.Div().Row().Items(el.Center).Gap(8).Child(
					el.Text(item.PlanDate).TextSize(11).Mono().TextColor(theme.Muted),
					el.Text("["+item.Direction+"]").TextSize(11).Bold().TextColor(theme.PrimaryText),
					el.Text(item.Name).TextSize(12).Mono().Bold(),
					el.Text("· "+item.Status).TextSize(11).TextColor(theme.Muted),
				),
				el.Text(item.Note).TextSize(12),
			),
			el.Div().Row().Gap(6).Child(
				kit.Button(nextStatus, func() {
					_ = p.db.UpdateTradePlanStatus(item.ID, nextStatus)
					p.reloadPlans()
				}).Variant(kit.ButtonGhost).Size(24).Render(cx),
				kit.Button("", func() {
					_ = p.db.DeleteTradePlan(item.ID)
					p.reloadPlans()
				}).Icon(kit.IconTrash).Variant(kit.ButtonGhost).Size(24).Render(cx),
			),
		))
	}
	listCard.Child(list)
	return el.Div().Grow().MinH(el.Dp(0)).Gap(12).Items(el.Stretch).Child(addBar, listCard)
}

func (p *MonitorPage) runStrategyBacktest() {
	if p.stratRunning {
		return
	}
	sym := strings.TrimSpace(p.stratSymIn.Value())
	if sym == "" {
		p.showAlert(kit.ToneDanger, "参数缺失", "请输入策略回测标的")
		return
	}
	kind := backtest.StrategyResonance
	switch p.stratKindSel.Value() {
	case "MA5/MA20 双均线趋势":
		kind = backtest.StrategyMACross
	case "MACD 金叉死叉":
		kind = backtest.StrategyMACD
	case "神奇九转反转":
		kind = backtest.StrategyNineTurn
	case "MASS 梅斯反转":
		kind = backtest.StrategyMass
	}
	sl, _ := strconv.ParseFloat(strings.TrimSpace(p.stratSLIn.Value()), 64)
	tp, _ := strconv.ParseFloat(strings.TrimSpace(p.stratTPIn.Value()), 64)

	p.stratRunning = true
	p.showAlert(kit.ToneInfo, "策略回测中", "正在拉取历史 K 线并计算净值曲线…")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		res, err := backtest.RunStrategy(ctx, p.marketSvc, backtest.StrategyParams{
			Symbol:        sym,
			Strategy:      kind,
			BarsCount:     240,
			StopLossPct:   sl,
			TakeProfitPct: tp,
		})
		core.Update(func() {
			p.stratRunning = false
			if err != nil {
				p.showAlert(kit.ToneDanger, "策略回测失败", err.Error())
				return
			}
			r := res
			p.stratRes = &r
			p.showAlert(kit.ToneSuccess, "回测完成", fmt.Sprintf("%s 总收益 %+.2f%% (超额 %+.2f%%)", r.StrategyName, r.TotalReturnPct, r.ExcessReturnPct))
		})
	}()
}

func (p *MonitorPage) runPromptReplay() {
	if p.replayRunning {
		return
	}
	if !p.cfgMgr.Get().IsAIConfigured() {
		p.showAlert(kit.ToneDanger, "未配置 AI 模型", "提示词回放需要先在「偏好设置 → AI 模型 (Responses)」配置 Base URL 与 API Key")
		return
	}
	sym := strings.TrimSpace(p.replaySymIn.Value())
	tplName := p.replayTplSel.Value()
	tplContent := "请根据当前K线与技术指标判断短期趋势方向与风险。"
	if tpls, err := p.db.ListPromptTemplates(); err == nil {
		for _, t := range tpls {
			if t.Name == tplName {
				tplContent = t.Content
				break
			}
		}
	}

	p.replayRunning = true
	p.replayRes = &backtest.PromptReplayResult{Symbol: sym, TemplateName: tplName}
	p.showAlert(kit.ToneInfo, "提示词回放中", "正在执行防未来数据历史回放（4 个历史截断日）…")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		res, err := backtest.RunPromptReplay(ctx, p.cfgMgr.Get(), p.marketSvc, sym, tplName, tplContent, 4, func(pt backtest.ReplayPoint) {
			core.Update(func() {
				if p.replayRes != nil {
					p.replayRes.Points = append(p.replayRes.Points, pt)
				}
			})
		})
		core.Update(func() {
			p.replayRunning = false
			if err != nil {
				p.showAlert(kit.ToneDanger, "提示词回放失败", err.Error())
				return
			}
			r := res
			p.replayRes = &r
			p.showAlert(kit.ToneSuccess, "回放完成", fmt.Sprintf("方向命中率 %.1f%%", r.HitRatePct))
		})
	}()
}

func (p *MonitorPage) renderBacktest(cx *el.Context) el.Element {
	subBar := el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Child(
		p.btSubGrp.Render(cx),
		el.Text("纯 Go 量化回测 · 防未来数据提示词回放 · 沪深300基准对比").TextSize(11).TextColor(theme.Muted),
	)

	var pane el.Element
	switch p.btSubMode {
	case "portfolio":
		pane = p.renderPortfolioBacktestPane(cx)
	case "prompt":
		pane = p.renderPromptReplayPane(cx)
	case "recommend":
		pane = p.renderRecommendBacktestPane(cx)
	default:
		pane = p.renderStrategyBacktestPane(cx)
	}
	return el.Div().Grow().MinH(el.Dp(0)).Gap(12).Items(el.Stretch).Child(subBar, pane)
}

func (p *MonitorPage) renderStrategyBacktestPane(cx *el.Context) el.Element {
	mc := ui.GetMarketColors(p.cfgMgr.Get().ColorScheme)

	stratBtnLbl := "运行策略回测"
	if p.stratRunning {
		stratBtnLbl = "回测中…"
	}
	ctrl := el.Div().P(12).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Row().Items(el.Center).Gap(8).Child(
		el.Div().W(el.Dp(130)).Child(p.stratSymIn.Render(cx)),
		el.Div().W(el.Dp(168)).Child(p.stratKindSel.Render(cx)),
		el.Div().W(el.Dp(100)).Child(p.stratSLIn.Render(cx)),
		el.Div().W(el.Dp(100)).Child(p.stratTPIn.Render(cx)),
		kit.Button(stratBtnLbl, p.runStrategyBacktest).Size(32).Render(cx),
	)

	if p.stratRes == nil {
		empty := el.Div().Grow().P(24).Gap(8).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Start).Child(
			el.Text("纯 Go 量化策略回测引擎").TextSize(16).Bold(),
			el.Text("选择标的、策略与止盈止损参数后点击「运行策略回测」，系统将拉取近 240 个交易日前复权日K线与沪深300基准，计算净值曲线、年化收益、最大回撤、夏普比率、胜率、盈亏比及逐笔成交记录。").TextSize(13).TextColor(theme.Muted),
		)
		return el.Div().Grow().MinH(el.Dp(0)).Gap(12).Items(el.Stretch).Child(ctrl, empty)
	}

	r := p.stratRes
	kpi := func(label, val string, col color.NRGBA) el.Element {
		return el.Div().Grow().Gap(2).Child(
			el.Text(label).TextSize(11).TextColor(theme.Muted),
			el.Text(val).TextSize(15).Mono().Bold().TextColor(col),
		)
	}
	kpiCard := el.Div().P(14).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Row().Gap(12).Child(
		kpi("策略总收益", fmt.Sprintf("%+.2f%%", r.TotalReturnPct), mc.DeltaColor(r.TotalReturnPct)),
		kpi("年化收益", fmt.Sprintf("%+.2f%%", r.AnnualReturnPct), mc.DeltaColor(r.AnnualReturnPct)),
		kpi("超额(vs沪深300)", fmt.Sprintf("%+.2f%%", r.ExcessReturnPct), mc.DeltaColor(r.ExcessReturnPct)),
		kpi("最大回撤", fmt.Sprintf("-%.2f%%", r.MaxDrawdownPct), mc.Down),
		kpi("夏普比率", fmt.Sprintf("%.2f", r.SharpeRatio), theme.Text),
		kpi("胜率 / 盈亏比", fmt.Sprintf("%.1f%% / %.2f", r.WinRatePct, r.ProfitFactor), theme.PrimaryText),
	)

	chartCard := el.Div().P(14).Gap(6).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch).Child(
		el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Child(
			el.Text(fmt.Sprintf("净值曲线 (%s ~ %s)", r.StartDate, r.EndDate)).TextSize(13).Bold(),
			el.Div().Row().Gap(12).Child(
				el.Text("● 策略净值").TextSize(11).TextColor(theme.PrimaryText),
				el.Text("● 沪深300基准").TextSize(11).TextColor(theme.RGB(0xF59E0B)),
			),
		),
		chart.EquityCurve(r.Curve),
	)

	tradesCard := el.Div().Grow().MinH(el.Dp(120)).P(14).Gap(6).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch).Child(
		el.Text(fmt.Sprintf("逐笔成交明细 (%d 笔)", r.TradeCount)).TextSize(13).Bold(),
	)
	tList := el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).ScrollY().Pr(10).Gap(4).Items(el.Stretch)
	for i := len(r.Trades) - 1; i >= 0; i-- {
		tr := r.Trades[i]
		tList.Child(el.Div().Px(10).Py(6).Rounded(theme.RadiusSm).Bg(theme.Bg).Row().Items(el.Center).Justify(el.SpaceBetween).Child(
			el.Text(fmt.Sprintf("%s → %s (%d日)  买 %.2f / 卖 %.2f · %s", tr.EntryDate, tr.ExitDate, tr.HoldDays, tr.EntryPrice, tr.ExitPrice, tr.ExitReason)).TextSize(11).Mono(),
			el.Text(fmt.Sprintf("%+.2f%%", tr.ReturnPct)).TextSize(12).Mono().Bold().TextColor(mc.DeltaColor(tr.ReturnPct)),
		))
	}
	tradesCard.Child(tList)

	return el.Div().Grow().MinH(el.Dp(0)).Gap(10).Items(el.Stretch).Child(ctrl, kpiCard, chartCard, tradesCard)
}

func (p *MonitorPage) renderPromptReplayPane(cx *el.Context) el.Element {
	mc := ui.GetMarketColors(p.cfgMgr.Get().ColorScheme)

	replayBtnLbl := "开始防未来数据回放"
	if p.replayRunning {
		replayBtnLbl = "回放中…"
	}
	ctrl := el.Div().P(12).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Row().Items(el.Center).Gap(8).Child(
		el.Div().W(el.Dp(140)).Child(p.replaySymIn.Render(cx)),
		el.Div().W(el.Dp(180)).Child(p.replayTplSel.Render(cx)),
		kit.Button(replayBtnLbl, p.runPromptReplay).Size(32).Render(cx),
	)

	card := el.Div().Grow().MinH(el.Dp(0)).P(16).Gap(10).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch)
	if p.replayRes == nil {
		card.Child(
			el.Text("AI 提示词历史回放（防未来数据）").TextSize(16).Bold(),
			el.Text("系统将在过去 4 个历史交易日严格截断 K 线与指标数据，让 AI 仅依据当时可见数据给出 [看多]/[观望]/[看空] 判断，随后对比未来 5日/10日 真实涨跌幅统计命中率。").TextSize(13).TextColor(theme.Muted),
		)
	} else {
		r := p.replayRes
		card.Child(el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Child(
			el.Text(fmt.Sprintf("回放标的: %s · 模板: %s", market.DisplayCode(r.Symbol), r.TemplateName)).TextSize(14).Bold(),
			el.Text(fmt.Sprintf("方向命中率 %.1f%% · 看多5日均收益 %+.2f%%", r.HitRatePct, r.BullAvg5D)).TextSize(12).Mono().Bold().TextColor(theme.PrimaryText),
		))
		list := el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).ScrollY().Pr(10).Gap(8).Items(el.Stretch)
		for _, pt := range r.Points {
			hitLbl, hitCol := "未命中", mc.Down
			if pt.Hit {
				hitLbl, hitCol = "命中", mc.Up
			}
			list.Child(el.Div().P(10).Gap(4).Rounded(theme.RadiusMd).Bg(theme.Bg).Items(el.Stretch).Child(
				el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Child(
					el.Text(fmt.Sprintf("截断日 %s · 收盘 %.2f · AI判定 [%s]", pt.AsOfDate, pt.ClosePrice, pt.Verdict)).TextSize(12).Bold(),
					el.Text(fmt.Sprintf("后5日 %+.2f%% · 后10日 %+.2f%% · %s", pt.Return5D, pt.Return10D, hitLbl)).TextSize(12).Mono().Bold().TextColor(hitCol),
				),
				el.Text(pt.Summary).TextSize(11).TextColor(theme.Muted),
			))
		}
		card.Child(list)
	}
	return el.Div().Grow().MinH(el.Dp(0)).Gap(12).Items(el.Stretch).Child(ctrl, card)
}

func (p *MonitorPage) renderRecommendBacktestPane(cx *el.Context) el.Element {
	mc := ui.GetMarketColors(p.cfgMgr.Get().ColorScheme)
	st := p.btStats

	summary := el.Div().P(16).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Row().Items(el.Center).Justify(el.SpaceBetween).Child(
		el.Div().Row().Items(el.Center).Gap(20).Child(
			el.Div().Gap(2).Child(el.Text("总推荐/已回测").TextSize(11).TextColor(theme.Muted), el.Text(fmt.Sprintf("%d / %d", st.TotalCount, st.TestedCount)).TextSize(16).Mono().Bold()),
			el.Div().Gap(2).Child(el.Text("5日胜率").TextSize(11).TextColor(theme.Muted), el.Text(fmt.Sprintf("%.1f%%", st.WinRate5D)).TextSize(16).Mono().Bold().TextColor(theme.PrimaryText)),
			el.Div().Gap(2).Child(el.Text("5日平均收益").TextSize(11).TextColor(theme.Muted), el.Text(fmt.Sprintf("%+.2f%%", st.AvgReturn5D)).TextSize(16).Mono().Bold().TextColor(mc.DeltaColor(st.AvgReturn5D))),
			el.Div().Gap(2).Child(el.Text("5日超额(vs沪深300)").TextSize(11).TextColor(theme.Muted), el.Text(fmt.Sprintf("%+.2f%%", st.AvgExcess5D)).TextSize(16).Mono().Bold().TextColor(mc.DeltaColor(st.AvgExcess5D))),
		),
		kit.Button("执行回测", p.runBacktest).Size(30).Render(cx),
	)

	listCard := el.Div().Grow().MinH(el.Dp(0)).P(14).Gap(8).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch)
	list := el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).ScrollY().Pr(10).Gap(6).Items(el.Stretch)
	if len(p.recs) == 0 {
		list.Child(el.Text("暂无 AI 推荐记录。在 AI 投研中给出明确关注建议时会自动调用 save_recommendation 记入本表，支持与沪深300对比计算超额收益。").TextSize(12).TextColor(theme.Muted).P(10))
	}
	for _, r := range p.recs {
		rec := r
		retText := "待回测"
		retCol := theme.Muted
		if rec.Backtested {
			retText = fmt.Sprintf("5日 %+.2f%% · 10日 %+.2f%% · 20日 %+.2f%%", rec.Return5D, rec.Return10D, rec.Return20D)
			retCol = mc.DeltaColor(rec.Return5D)
		}
		list.Child(el.Div().Px(12).Py(8).Rounded(theme.RadiusSm).Bg(theme.Bg).Row().Items(el.Center).Justify(el.SpaceBetween).OnClick(func() {
			if p.onOpenKLine != nil {
				p.onOpenKLine(rec.Symbol, rec.Name)
			}
		}).Child(
			el.Div().Gap(2).Child(
				el.Text(fmt.Sprintf("%s  %s (%s) · %s", rec.RecommendDate, rec.Name, market.DisplayCode(rec.Symbol), rec.Rating)).TextSize(12).Bold(),
				el.Text(rec.Reason).TextSize(11).TextColor(theme.Muted),
			),
			el.Text(retText).TextSize(12).Mono().Bold().TextColor(retCol),
		))
	}
	listCard.Child(list)
	return el.Div().Grow().MinH(el.Dp(0)).Gap(12).Items(el.Stretch).Child(summary, listCard)
}

func (p *MonitorPage) renderCron(cx *el.Context) el.Element {
	card := el.Div().Grow().MinH(el.Dp(0)).P(16).Gap(10).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch).Child(
		el.Text("定时自动化任务（工作日按设定时刻自动执行，支持同步推送至飞书/钉钉）").TextSize(13).Bold(),
	)
	list := el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).ScrollY().Pr(10).Gap(8).Items(el.Stretch)
	for _, t := range p.cronTasks {
		task := t
		last := "尚未执行"
		if task.LastRunAt != nil {
			last = task.LastRunAt.Format("01-02 15:04") + " · " + task.LastMsg
		}
		list.Child(el.Div().Px(12).Py(10).Rounded(theme.RadiusMd).Bg(theme.Bg).Row().Items(el.Center).Justify(el.SpaceBetween).Child(
			el.Div().Gap(3).Child(
				el.Text(fmt.Sprintf("%s  (%s)", task.Name, task.Schedule)).TextSize(13).Bold(),
				el.Text(last).TextSize(11).TextColor(theme.Muted),
			),
			el.Div().Row().Gap(8).Child(
				kit.Button("立即运行", func() {
					p.showAlert(kit.ToneInfo, "执行定时任务", "正在运行: "+task.Name)
					go func(ct storage.CronTask) {
						ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
						defer cancel()
						msg := p.monitorEng.ExecuteCronTask(ctx, ct)
						core.Update(func() {
							p.reloadCron()
							p.reloadReviews()
							p.reloadBacktest()
							p.showAlert(kit.ToneSuccess, ct.Name, msg)
						})
					}(task)
				}).Variant(kit.ButtonSecondary).Size(26).Render(cx),
				kit.Button(enabledLabel(task.Enabled), func() {
					_ = p.db.SetCronTaskEnabled(task.ID, !task.Enabled)
					p.reloadCron()
				}).Variant(kit.ButtonGhost).Size(26).Render(cx),
			),
		))
	}
	return card.Child(list)
}

func ruleKindLabel(kind string, thresh float64) string {
	switch kind {
	case "price_above":
		return fmt.Sprintf("价格突破 ≥ %.2f", thresh)
	case "price_below":
		return fmt.Sprintf("价格跌破 ≤ %.2f", thresh)
	case "pct_above":
		return fmt.Sprintf("涨幅 ≥ +%.1f%%", thresh)
	case "pct_below":
		return fmt.Sprintf("跌幅 ≤ -%.1f%%", thresh)
	case "trailing_stop":
		return fmt.Sprintf("移动止盈回撤 ≥ %.1f%%", thresh)
	case "ma_below":
		return fmt.Sprintf("跌破 MA%.0f 止损", thresh)
	case "vol_breakout":
		return fmt.Sprintf("放量突破 ≥ +%.1f%%", thresh)
	default:
		return "日K多指标共振买卖点"
	}
}

func (p *MonitorPage) runPortfolioBacktest() {
	if p.portRunning {
		return
	}
	raw := strings.TrimSpace(p.portSymsIn.Value())
	var syms []string
	if raw != "" {
		for _, part := range strings.Split(raw, ",") {
			if s := strings.TrimSpace(part); s != "" {
				syms = append(syms, s)
			}
		}
	} else if p.db != nil {
		if items, err := p.db.ListWatchlist(); err == nil {
			for _, it := range items {
				syms = append(syms, it.Symbol)
			}
		}
	}
	if len(syms) == 0 {
		syms = []string{"sh600519", "sz300750", "sh600036", "sh601318", "sz002594", "sh600900"}
	}

	kind := backtest.StrategyResonance
	switch p.stratKindSel.Value() {
	case "MA5/MA20 双均线趋势":
		kind = backtest.StrategyMACross
	case "MACD 金叉死叉":
		kind = backtest.StrategyMACD
	case "神奇九转反转":
		kind = backtest.StrategyNineTurn
	case "MASS 梅斯反转":
		kind = backtest.StrategyMass
	}
	maxPos, _ := strconv.Atoi(strings.TrimSpace(p.portMaxPosIn.Value()))
	if maxPos <= 0 {
		maxPos = 4
	}
	sl, _ := strconv.ParseFloat(strings.TrimSpace(p.stratSLIn.Value()), 64)
	trail, _ := strconv.ParseFloat(strings.TrimSpace(p.portTrailIn.Value()), 64)
	tp, _ := strconv.ParseFloat(strings.TrimSpace(p.stratTPIn.Value()), 64)
	timingMA := p.portTimingMA

	p.portRunning = true
	p.showAlert(kit.ToneInfo, "组合实战回测中", fmt.Sprintf("正在回测 %d 只标的（次日开盘成交 + T+1 + 涨跌停 + 沪深300择时）…", len(syms)))
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		res, err := backtest.RunPortfolio(ctx, p.marketSvc, backtest.PortfolioParams{
			Symbols:            syms,
			Strategy:           kind,
			BarsCount:          360,
			MaxPositions:       maxPos,
			StopLossPct:        sl,
			TrailingStopPct:    trail,
			TakeProfitPct:      tp,
			CommissionPct:      0.03,
			StampDutyPct:       0.05,
			SlippagePct:        0.1,
			NextOpenFill:       true,
			EnforceTPlus1:      true,
			EnforceLimitUpDown: true,
			MarketTimingMA:     timingMA,
		})
		core.Update(func() {
			p.portRunning = false
			if err != nil {
				p.showAlert(kit.ToneDanger, "组合回测失败", err.Error())
				return
			}
			r := res
			p.portRes = &r
			p.showAlert(kit.ToneSuccess, "组合回测完成", fmt.Sprintf("总收益 %+.2f%% · 样本外 %+.2f%%", r.TotalReturnPct, r.OutSampleReturnPct))
		})
	}()
}

func (p *MonitorPage) renderPortfolioBacktestPane(cx *el.Context) el.Element {
	mc := ui.GetMarketColors(p.cfgMgr.Get().ColorScheme)

	btnLbl := "运行组合实战回测"
	if p.portRunning {
		btnLbl = "回测中…"
	}
	timingLbl := fmt.Sprintf("大盘择时: MA%d", p.portTimingMA)
	if p.portTimingMA == 0 {
		timingLbl = "大盘择时: 关"
	}
	ctrl := el.Div().P(12).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Row().Items(el.Center).Gap(8).Child(
		el.Div().Grow().Child(p.portSymsIn.Render(cx)),
		el.Div().W(el.Dp(156)).Child(p.stratKindSel.Render(cx)),
		el.Div().W(el.Dp(90)).Child(p.portMaxPosIn.Render(cx)),
		el.Div().W(el.Dp(95)).Child(p.portTrailIn.Render(cx)),
		kit.Button(timingLbl, func() {
			switch p.portTimingMA {
			case 20:
				p.portTimingMA = 60
			case 60:
				p.portTimingMA = 0
			default:
				p.portTimingMA = 20
			}
		}).Variant(kit.ButtonGhost).Size(32).Render(cx),
		kit.Button(btnLbl, p.runPortfolioBacktest).Size(32).Render(cx),
	)

	if p.portRes == nil {
		empty := el.Div().Grow().P(24).Gap(8).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Start).Child(
			el.Text("多标的组合实战回测引擎（防过拟合版）").TextSize(16).Bold(),
			el.Text("严格模拟 A 股实战约束：次日开盘价成交（消除收盘偷价）、T+1 限制、涨跌停拦截、印花税 + 滑点、大盘沪深300均线择时过滤，并自动输出 70% 样本内 vs 30% 样本外收益对比。").TextSize(13).TextColor(theme.Muted),
		)
		return el.Div().Grow().MinH(el.Dp(0)).Gap(12).Items(el.Stretch).Child(ctrl, empty)
	}

	r := p.portRes
	kpi := func(label, val string, col color.NRGBA) el.Element {
		return el.Div().Grow().Gap(2).Child(
			el.Text(label).TextSize(11).TextColor(theme.Muted),
			el.Text(val).TextSize(14).Mono().Bold().TextColor(col),
		)
	}
	kpiCard := el.Div().P(14).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Row().Gap(10).Child(
		kpi("组合总收益", fmt.Sprintf("%+.2f%%", r.TotalReturnPct), mc.DeltaColor(r.TotalReturnPct)),
		kpi("超额(vs300)", fmt.Sprintf("%+.2f%%", r.ExcessReturnPct), mc.DeltaColor(r.ExcessReturnPct)),
		kpi("最大回撤", fmt.Sprintf("-%.2f%%", r.MaxDrawdownPct), mc.Down),
		kpi("夏普 / 卡玛", fmt.Sprintf("%.2f / %.2f", r.SharpeRatio, r.CalmarRatio), theme.Text),
		kpi("样本内(70%)", fmt.Sprintf("%+.2f%% (S %.2f)", r.InSampleReturnPct, r.InSampleSharpe), mc.DeltaColor(r.InSampleReturnPct)),
		kpi("样本外(30%)", fmt.Sprintf("%+.2f%% (S %.2f)", r.OutSampleReturnPct, r.OutSampleSharpe), mc.DeltaColor(r.OutSampleReturnPct)),
	)

	chartCard := el.Div().P(14).Gap(6).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch).Child(
		el.Div().Row().Items(el.Center).Justify(el.SpaceBetween).Child(
			el.Text(fmt.Sprintf("组合净值 (%d 只标的 · %s ~ %s · 涨跌停拦截 %d 次)", r.SymbolCount, r.StartDate, r.EndDate, r.SkippedLimitOrders)).TextSize(13).Bold(),
			el.Text(fmt.Sprintf("胜率 %.1f%% · 获利因子 %.2f · %d 笔", r.WinRatePct, r.ProfitFactor, r.TradeCount)).TextSize(11).Mono().TextColor(theme.PrimaryText),
		),
		chart.EquityCurve(r.Curve),
	)

	tradesCard := el.Div().Grow().MinH(el.Dp(110)).P(14).Gap(6).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Items(el.Stretch).Child(
		el.Text(fmt.Sprintf("组合成交明细 (%d 笔)", r.TradeCount)).TextSize(13).Bold(),
	)
	tList := el.Div().Grow().MinW(el.Dp(0)).MinH(el.Dp(0)).ScrollY().Pr(10).Gap(4).Items(el.Stretch)
	for i := len(r.Trades) - 1; i >= 0; i-- {
		tr := r.Trades[i]
		tList.Child(el.Div().Px(10).Py(6).Rounded(theme.RadiusSm).Bg(theme.Bg).Row().Items(el.Center).Justify(el.SpaceBetween).Child(
			el.Text(fmt.Sprintf("[%s] %s → %s (%d日) 买 %.2f / 卖 %.2f · %s", market.DisplayCode(tr.Symbol), tr.EntryDate, tr.ExitDate, tr.HoldDays, tr.EntryPrice, tr.ExitPrice, tr.ExitReason)).TextSize(11).Mono(),
			el.Text(fmt.Sprintf("%+.2f%%", tr.ReturnPct)).TextSize(12).Mono().Bold().TextColor(mc.DeltaColor(tr.ReturnPct)),
		))
	}
	tradesCard.Child(tList)

	return el.Div().Grow().MinH(el.Dp(0)).Gap(10).Items(el.Stretch).Child(ctrl, kpiCard, chartCard, tradesCard)
}

func enabledLabel(on bool) string {
	if on {
		return "运行中"
	}
	return "已暂停"
}
