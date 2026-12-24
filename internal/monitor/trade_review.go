package monitor

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/openmodu/modu/pkg/agent"
	"github.com/openmodu/modu/pkg/types"
	"github.com/shopspring/decimal"

	"github.com/dyike/CortexGo/internal/ai"
	"github.com/dyike/CortexGo/internal/livetrade"
	"github.com/dyike/CortexGo/internal/market"
	"github.com/dyike/CortexGo/internal/storage"
)

type accountRecapSummary struct {
	AccountName  string            `json:"account_name"`
	Currency     string            `json:"currency"`
	InitialCash  string            `json:"initial_cash"`
	Cash         string            `json:"cash"`
	BuyCount     int               `json:"buy_count"`
	SellCount    int               `json:"sell_count"`
	WinCount     int               `json:"win_count"`
	WinRatePct   float64           `json:"win_rate_pct"`
	RealizedPnL  string            `json:"realized_pnl"`
	TotalFees    string            `json:"total_fees"`
	TotalVolume  string            `json:"total_notional"`
	FeeRatioPct  float64           `json:"fee_ratio_pct"`
	DecisionCnt  int               `json:"decision_count"`
	RejectCnt    int               `json:"rejected_count"`
	Positions    []recapPosition   `json:"open_positions,omitempty"`
	Trades       []recapTrade      `json:"trades,omitempty"`
	KeyMonologue []recapMonologue  `json:"key_monologues,omitempty"`
}

type recapPosition struct {
	Symbol  string `json:"symbol"`
	Name    string `json:"name,omitempty"`
	Shares  string `json:"shares"`
	AvgCost string `json:"avg_cost"`
}

type recapTrade struct {
	Time        string `json:"time"`
	Side        string `json:"side"`
	Symbol      string `json:"symbol"`
	Name        string `json:"name,omitempty"`
	Shares      string `json:"shares"`
	FillPrice   string `json:"fill_price"`
	Notional    string `json:"notional"`
	Fee         string `json:"fee"`
	RealizedPnL string `json:"realized_pnl,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

type recapMonologue struct {
	Time      string `json:"time"`
	Action    string `json:"action"`
	Symbol    string `json:"symbol,omitempty"`
	Status    string `json:"status"`
	Monologue string `json:"monologue"`
}

type tradeRecapBundle struct {
	PeriodKind  string                `json:"period_kind"` // "daily" | "weekly" | "monthly"
	PeriodLabel string                `json:"period_label"`
	StartDate   string                `json:"start_date"`
	EndDate     string                `json:"end_date"`
	Accounts    []accountRecapSummary `json:"accounts"`
}

// reviewDateRange returns the inclusive [start, end) local time range, reportDate key, and title for kind.
func reviewDateRange(kind string, now time.Time) (start, end time.Time, reportDate, periodLabel, title string) {
	loc := now.Location()
	y, m, d := now.Date()
	dayStart := time.Date(y, m, d, 0, 0, 0, 0, loc)

	switch kind {
	case "weekly":
		wd := int(now.Weekday())
		if wd == 0 {
			wd = 7 // Sunday -> 7
		}
		mon := dayStart.AddDate(0, 0, -(wd - 1))
		sun := mon.AddDate(0, 0, 6)
		isoYear, isoWeek := now.ISOWeek()
		reportDate = fmt.Sprintf("%04d-W%02d", isoYear, isoWeek)
		periodLabel = fmt.Sprintf("%s ~ %s (第 %02d 周)", mon.Format("2006-01-02"), sun.Format("2006-01-02"), isoWeek)
		title = fmt.Sprintf("%s 每周交易复盘", reportDate)
		return mon, mon.AddDate(0, 0, 7), reportDate, periodLabel, title
	case "monthly":
		first := time.Date(y, m, 1, 0, 0, 0, 0, loc)
		nextMonth := first.AddDate(0, 1, 0)
		lastDay := nextMonth.AddDate(0, 0, -1)
		reportDate = first.Format("2006-01")
		periodLabel = fmt.Sprintf("%s ~ %s", first.Format("2006-01-02"), lastDay.Format("2006-01-02"))
		title = fmt.Sprintf("%s 每月交易复盘", reportDate)
		return first, nextMonth, reportDate, periodLabel, title
	default:
		reportDate = dayStart.Format("2006-01-02")
		periodLabel = reportDate
		title = fmt.Sprintf("%s 每日交易复盘", reportDate)
		return dayStart, dayStart.AddDate(0, 0, 1), reportDate, periodLabel, title
	}
}

// BuildTradeRecapBundle aggregates real SQLite live-trading records across HK & US accounts
// for the requested period ("daily" | "weekly" | "monthly").
func (e *Engine) BuildTradeRecapBundle(kind string, now time.Time) (tradeRecapBundle, string, string) {
	start, end, reportDate, periodLabel, title := reviewDateRange(kind, now)
	bundle := tradeRecapBundle{
		PeriodKind:  kind,
		PeriodLabel: periodLabel,
		StartDate:   start.Format("2006-01-02"),
		EndDate:     end.Add(-time.Second).Format("2006-01-02"),
	}

	accountNames := []string{
		storage.BrokerHKLiveAccountName,
		storage.BrokerLiveAccountName,
		storage.DefaultHKLiveAccountName,
		storage.DefaultLiveAccountName,
	}

	for _, name := range accountNames {
		acc, err := e.db.GetLiveAccountByName(name)
		if err != nil {
			continue
		}
		allTrades, _ := e.db.ListLiveTrades(acc.ID, 500)
		allDecs, _ := e.db.ListLiveDecisions(acc.ID, 500)
		positions, _ := e.db.ListLivePositions(acc.ID)

		decReasonByID := make(map[int64]string, len(allDecs))
		var periodDecs []storage.LiveDecision
		rejectCnt := 0
		for _, dec := range allDecs {
			decReasonByID[dec.ID] = dec.Reason
			t := dec.CreatedAt.In(now.Location())
			if !t.Before(start) && t.Before(end) {
				periodDecs = append(periodDecs, dec)
				if dec.Status == "rejected" {
					rejectCnt++
				}
			}
		}

		var (
			periodTrades []recapTrade
			buyCnt       int
			sellCnt      int
			winCnt       int
			realizedSum  = decimal.Zero
			feeSum       = decimal.Zero
			notionalSum  = decimal.Zero
		)
		for i := len(allTrades) - 1; i >= 0; i-- {
			tr := allTrades[i]
			t := tr.ExecutedAt.In(now.Location())
			if t.Before(start) || !t.Before(end) {
				continue
			}
			fee, _ := decimal.NewFromString(strings.TrimSpace(tr.FeeUSD))
			notional, _ := decimal.NewFromString(strings.TrimSpace(tr.NotionalUSD))
			rpnl, _ := decimal.NewFromString(strings.TrimSpace(tr.RealizedPnL))
			feeSum = feeSum.Add(fee)
			notionalSum = notionalSum.Add(notional)
			if tr.Side == "BUY" {
				buyCnt++
			} else if tr.Side == "SELL" {
				sellCnt++
				realizedSum = realizedSum.Add(rpnl)
				if rpnl.IsPositive() {
					winCnt++
				}
			}
			rt := recapTrade{
				Time:      t.Format("01-02 15:04"),
				Side:      tr.Side,
				Symbol:    market.DisplayCode(tr.Symbol),
				Name:      livetrade.LookupSymbolName(tr.Symbol),
				Shares:    trimDecimalStr(tr.Shares, 2),
				FillPrice: trimDecimalStr(tr.FillPrice, 2),
				Notional:  trimDecimalStr(tr.NotionalUSD, 2),
				Fee:       trimDecimalStr(tr.FeeUSD, 2),
				Reason:    decReasonByID[tr.DecisionID],
			}
			if tr.Side == "SELL" {
				rt.RealizedPnL = rpnl.StringFixed(2)
			}
			periodTrades = append(periodTrades, rt)
		}

		if len(periodTrades) == 0 && len(periodDecs) == 0 && len(positions) == 0 {
			continue
		}

		var posOut []recapPosition
		for _, pos := range positions {
			posOut = append(posOut, recapPosition{
				Symbol:  market.DisplayCode(pos.Symbol),
				Name:    livetrade.LookupSymbolName(pos.Symbol),
				Shares:  trimDecimalStr(pos.Shares, 2),
				AvgCost: trimDecimalStr(pos.AvgCost, 2),
			})
		}

		// Pick up to 8 representative monologues (all BUY/SELL first, then latest HOLDs)
		var keyMonos []recapMonologue
		for _, dec := range periodDecs {
			if strings.TrimSpace(dec.Monologue) == "" {
				continue
			}
			if dec.Action != "HOLD" || len(keyMonos) < 6 {
				keyMonos = append(keyMonos, recapMonologue{
					Time:      dec.BarTime,
					Action:    dec.Action,
					Symbol:    market.DisplayCode(dec.Symbol),
					Status:    dec.Status,
					Monologue: dec.Monologue,
				})
				if len(keyMonos) >= 10 {
					break
				}
			}
		}

		winRate := 0.0
		if sellCnt > 0 {
			winRate = math.Round(float64(winCnt)/float64(sellCnt)*1000) / 10
		}
		feeRatio := 0.0
		if notionalSum.IsPositive() {
			f, _ := feeSum.Div(notionalSum).Mul(decimal.NewFromInt(100)).Float64()
			feeRatio = math.Round(f*100) / 100
		}

		bundle.Accounts = append(bundle.Accounts, accountRecapSummary{
			AccountName:  acc.Name,
			Currency:     acc.Currency,
			InitialCash:  trimDecimalStr(acc.InitialCash, 2),
			Cash:         trimDecimalStr(acc.Cash, 2),
			BuyCount:     buyCnt,
			SellCount:    sellCnt,
			WinCount:     winCnt,
			WinRatePct:   winRate,
			RealizedPnL:  realizedSum.StringFixed(2),
			TotalFees:    feeSum.StringFixed(2),
			TotalVolume:  notionalSum.StringFixed(2),
			FeeRatioPct:  feeRatio,
			DecisionCnt:  len(periodDecs),
			RejectCnt:    rejectCnt,
			Positions:    posOut,
			Trades:       periodTrades,
			KeyMonologue: keyMonos,
		})
	}
	return bundle, reportDate, title
}

// GenerateTradeReview produces and archives an AI-synthesized Daily ("daily"), Weekly ("weekly"),
// or Monthly ("monthly") trading recap grounded in real SQLite trades, fees, positions, and monologues.
func (e *Engine) GenerateTradeReview(ctx context.Context, kind string, now time.Time, onDelta func(string)) (storage.ReviewReport, error) {
	if kind != "weekly" && kind != "monthly" {
		kind = "daily"
	}
	if now.IsZero() {
		now = time.Now()
	}
	bundle, reportDate, title := e.BuildTradeRecapBundle(kind, now)
	rawJSON, _ := json.MarshalIndent(bundle, "", "  ")

	cfg := e.cfgMgr.Get()
	modelID := cfg.FastModel
	if cfg.DeepModel != "" {
		modelID = cfg.DeepModel
	}

	var content string
	usedModel := "quantitative-fallback"

	if cfg.IsAIConfigured() {
		if model, err := ai.RegisterDeepSeek(cfg, modelID); err == nil {
			usedModel = model.ID
			var scopeInstruction string
			switch kind {
			case "weekly":
				scopeInstruction = `输出《每周交易复盘报告》Markdown，严格基于提供的真实 SQLite 交易账本数据，必须包含：
1. **本周绩效总览**：港股/美股各账户成交笔数、胜率、实现盈亏、总手续费与费率占比（费用有没有侵蚀利润？）；
2. **核心成交与独白复盘**：逐笔点评本周关键买卖，指出哪些是高质量右侧交易、哪些是追高/误止损/来回打脸；
3. **当前持仓体检**：逐只评估现有持仓成本、仓位健康度与关键止损/止盈位；
4. **策略与纪律进化（下周执行清单）**：给出 3 条具体可落地的仓位、成本控制与选股改进项。`
			case "monthly":
				scopeInstruction = `输出《每月交易复盘报告》Markdown，严格基于提供的真实 SQLite 交易账本数据，必须包含：
1. **本月绩效与成本审计**：港美双市场月度交易频率、胜率、盈亏比、累计手续费占比，客观评估策略是否为正期望；
2. **盈亏归因拆解**：哪类标的/行情（趋势波段 vs 震荡追高 vs ETF 对冲）贡献了正收益，哪类造成了主要回撤；
3. **交易纪律与风控评估**：复盘所有风控拦截、止损执行与冷却期表现；
4. **下月策略升级路线**：给出清晰的资金分配、标的池优化与风控参数迭代方案。`
			default:
				scopeInstruction = `输出《每日交易归纳复盘》Markdown，严格基于提供的真实 SQLite 交易账本数据，必须包含：
1. **今日账本与费用快照**：港股/美股各账户当日买入/卖出笔数、实现盈亏、手续费与当前仓位；
2. **逐笔操作与 AI 独白点评**：复盘每一笔成交及关键 HOLD 观望决策（为什么买？为什么不追？执行是否符合纪律？）；
3. **持仓风险与关键价位**：列出当前每只持仓的成本、防守止损位与止盈计划；
4. **今日教训与明日预案**：提炼 2-3 条最值得沉淀的经验与下一交易日应对计划。`
			}

			prompt := fmt.Sprintf("以下是周期「%s」（%s）的真实 SQLite 交易账本、成交明细、持仓与 AI 交易员独白数据（JSON）：\n```json\n%s\n```\n\n%s\n\n要求：严禁编造任何未出现在 JSON 中的价格、成交或盈亏数字；语气像资深基金经理内部复盘，直言不讳、抓重点。",
				title, bundle.PeriodLabel, string(rawJSON), scopeInstruction)

			ag := agent.NewAgent(types.Config{
				InitialState: &types.State{
					SystemPrompt: "你是资深港美股量化与波段基金经理复盘总监。你必须严格依据用户提供的真实 JSON 成交记录、手续费、持仓和独白撰写高信息密度、客观犀利的中文 Markdown 交易复盘，绝不编造数字，不写空话套话。",
					Model:        model,
				},
			})
			var buf strings.Builder
			unsub := ag.Subscribe(func(ev types.Event) {
				if ev.Type == types.EventTypeMessageUpdate && ev.StreamEvent != nil && ev.StreamEvent.Type == types.EventTextDelta {
					if ev.StreamEvent.Delta != "" {
						buf.WriteString(ev.StreamEvent.Delta)
						if onDelta != nil {
							onDelta(ev.StreamEvent.Delta)
						}
					}
				}
			})
			errPrompt := ag.Prompt(ctx, prompt)
			unsub()
			if errPrompt == nil && strings.TrimSpace(buf.String()) != "" {
				content = strings.TrimSpace(buf.String())
			}
		}
	}

	if content == "" {
		content = renderDeterministicTradeRecap(title, bundle)
		if onDelta != nil {
			onDelta(content)
		}
	}

	report := storage.ReviewReport{
		ReportDate: reportDate,
		Kind:       kind,
		Title:      title,
		Content:    content,
		Model:      usedModel,
		CreatedAt:  time.Now(),
	}
	id, err := e.db.SaveReviewReport(report)
	if err != nil {
		return report, err
	}
	report.ID = id
	return report, nil
}

func renderDeterministicTradeRecap(title string, b tradeRecapBundle) string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("# %s\n\n", title))
	sb.WriteString(fmt.Sprintf("> 复盘周期：`%s`（数据源：本地 SQLite 真实账本）\n\n", b.PeriodLabel))
	if len(b.Accounts) == 0 {
		sb.WriteString("本周期内暂无实盘成交或决策记录。\n")
		return sb.String()
	}
	for _, acc := range b.Accounts {
		cs := "$"
		if acc.Currency == "HKD" {
			cs = "HK$"
		}
		sb.WriteString(fmt.Sprintf("## 账户：%s（%s）\n\n", acc.AccountName, acc.Currency))
		sb.WriteString(fmt.Sprintf("- **资金**：池子上限 `%s%s` · 剩余现金 `%s%s`\n", cs, acc.InitialCash, cs, acc.Cash))
		sb.WriteString(fmt.Sprintf("- **交易统计**：买入 `%d` 笔 · 卖出 `%d` 笔（胜率 `%.1f%%`）· 决策 `%d` 轮（拦截 `%d` 次）\n",
			acc.BuyCount, acc.SellCount, acc.WinRatePct, acc.DecisionCnt, acc.RejectCnt))
		sb.WriteString(fmt.Sprintf("- **盈亏与成本**：实现盈亏 `%s%s` · 累计手续费 `%s%s`（占成交额 `%.2f%%`）\n\n",
			cs, acc.RealizedPnL, cs, acc.TotalFees, acc.FeeRatioPct))
		if len(acc.Trades) > 0 {
			sb.WriteString("### 成交明细\n\n| 时间 | 方向 | 标的 | 股数 | 成交价 | 成交额 | 费用 | 实现盈亏 |\n|---|---|---|---|---|---|---|---|\n")
			for _, t := range acc.Trades {
				name := t.Symbol
				if t.Name != "" {
					name += " " + t.Name
				}
				rpnl := "—"
				if t.RealizedPnL != "" {
					rpnl = cs + t.RealizedPnL
				}
				sb.WriteString(fmt.Sprintf("| %s | %s | %s | %s | %s%s | %s%s | %s%s | %s |\n",
					t.Time, t.Side, name, t.Shares, cs, t.FillPrice, cs, t.Notional, cs, t.Fee, rpnl))
			}
			sb.WriteString("\n")
		}
		if len(acc.Positions) > 0 {
			sb.WriteString("### 当前持仓\n\n")
			for _, p := range acc.Positions {
				label := p.Symbol
				if p.Name != "" {
					label += " " + p.Name
				}
				sb.WriteString(fmt.Sprintf("- `%s`：%s 股 @ `%s%s`\n", label, p.Shares, cs, p.AvgCost))
			}
			sb.WriteString("\n")
		}
		if len(acc.KeyMonologue) > 0 {
			sb.WriteString("### 关键交易员独白摘录\n\n")
			for _, m := range acc.KeyMonologue {
				sb.WriteString(fmt.Sprintf("- **[%s · %s %s]** %s\n", m.Time, m.Action, m.Symbol, m.Monologue))
			}
			sb.WriteString("\n")
		}
	}
	return sb.String()
}

func trimDecimalStr(raw string, places int32) string {
	d, err := decimal.NewFromString(strings.TrimSpace(raw))
	if err != nil {
		return raw
	}
	return d.StringFixed(places)
}
