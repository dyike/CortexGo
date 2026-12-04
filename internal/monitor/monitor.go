package monitor

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/openmodu/modu/pkg/agent"
	"github.com/openmodu/modu/pkg/types"

	"github.com/dyike/CortexGo/internal/ai"
	"github.com/dyike/CortexGo/internal/config"
	"github.com/dyike/CortexGo/internal/indicator"
	"github.com/dyike/CortexGo/internal/market"
	"github.com/dyike/CortexGo/internal/notify"
	"github.com/dyike/CortexGo/internal/storage"
)

const alertCooldown = 30 * time.Minute

// Engine runs background price/technical alert scans and DeepSeek review reports.
type Engine struct {
	cfgMgr    *config.Manager
	db        *storage.DB
	marketSvc *market.Service

	mu       sync.Mutex
	onSignal func(storage.SignalLog)
	stopCh   chan struct{}
	started  bool
}

// NewEngine creates a Monitor & Review Engine.
func NewEngine(cfgMgr *config.Manager, db *storage.DB, marketSvc *market.Service) *Engine {
	return &Engine{
		cfgMgr:    cfgMgr,
		db:        db,
		marketSvc: marketSvc,
		stopCh:    make(chan struct{}),
	}
}

// OnSignal registers a callback invoked whenever an alert or technical signal fires.
func (e *Engine) OnSignal(fn func(storage.SignalLog)) {
	e.mu.Lock()
	e.onSignal = fn
	e.mu.Unlock()
}

// Start launches the 60-second background scan loop (only active during market hours).
func (e *Engine) Start() {
	e.mu.Lock()
	if e.started {
		e.mu.Unlock()
		return
	}
	e.started = true
	e.mu.Unlock()

	go func() {
		ticker := time.NewTicker(60 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-e.stopCh:
				return
			case <-ticker.C:
				now := time.Now()
				cronCtx, cronCancel := context.WithTimeout(context.Background(), 3*time.Minute)
				e.RunCronTick(cronCtx, now)
				cronCancel()

				if !market.IsAnyMarketOpen(now) {
					continue
				}
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				_, _ = e.ScanNow(ctx)
				cancel()
			}
		}
	}()
}

// Stop halts the background scanner.
func (e *Engine) Stop() {
	select {
	case <-e.stopCh:
	default:
		close(e.stopCh)
	}
}

// ScanNow evaluates all enabled alert rules immediately and returns newly triggered logs.
func (e *Engine) ScanNow(ctx context.Context) ([]storage.SignalLog, error) {
	rules, err := e.db.ListAlertRules()
	if err != nil {
		return nil, err
	}
	var active []storage.AlertRule
	symSet := make(map[string]bool)
	for _, r := range rules {
		if !r.Enabled {
			continue
		}
		if r.LastFired != nil && time.Since(*r.LastFired) < alertCooldown {
			continue
		}
		active = append(active, r)
		symSet[r.Symbol] = true
	}
	if len(active) == 0 {
		return nil, nil
	}

	syms := make([]string, 0, len(symSet))
	for s := range symSet {
		syms = append(syms, s)
	}
	quotes, err := e.marketSvc.Quotes(ctx, syms)
	if err != nil {
		return nil, err
	}

	now := time.Now()
	var fired []storage.SignalLog

	for _, r := range active {
		q, hasQ := quotes[r.Symbol]
		var hit bool
		var dir, title, detail string
		var price float64
		if hasQ {
			price = q.Price
		}

		switch r.Kind {
		case "price_above":
			if hasQ && q.Price > 0 && q.Price >= r.Threshold {
				hit = true
				dir = "alert"
				title = fmt.Sprintf("%s 突破 %.2f", r.Name, r.Threshold)
				detail = fmt.Sprintf("现价 %.2f (%+.2f%%) 已达到上方预警价 %.2f", q.Price, q.ChangePct, r.Threshold)
			}
		case "price_below":
			if hasQ && q.Price > 0 && q.Price <= r.Threshold {
				hit = true
				dir = "alert"
				title = fmt.Sprintf("%s 跌破 %.2f", r.Name, r.Threshold)
				detail = fmt.Sprintf("现价 %.2f (%+.2f%%) 已跌破下方预警价 %.2f", q.Price, q.ChangePct, r.Threshold)
			}
		case "pct_above":
			if hasQ && q.ChangePct >= r.Threshold {
				hit = true
				dir = "buy"
				title = fmt.Sprintf("%s 涨幅超 +%.1f%%", r.Name, r.Threshold)
				detail = fmt.Sprintf("现价 %.2f，当日涨幅 %+.2f%%", q.Price, q.ChangePct)
			}
		case "pct_below":
			if hasQ && q.ChangePct <= -r.Threshold {
				hit = true
				dir = "sell"
				title = fmt.Sprintf("%s 跌幅超 -%.1f%%", r.Name, r.Threshold)
				detail = fmt.Sprintf("现价 %.2f，当日跌幅 %+.2f%%", q.Price, q.ChangePct)
			}
		case "signal_resonance":
			bars, err := e.marketSvc.KLine(ctx, r.Symbol, market.PeriodDay, market.AdjustQFQ, 80)
			if err == nil && len(bars) >= 25 {
				ind := indicator.Compute(bars)
				lastIdx := len(bars) - 1
				for i := len(ind.Signals) - 1; i >= 0; i-- {
					sig := ind.Signals[i]
					if sig.Index >= lastIdx-1 {
						hit = true
						dir = sig.Direction
						price = bars[lastIdx].Close
						title = fmt.Sprintf("%s 日K共振%s点", r.Name, sig.Label)
						detail = fmt.Sprintf("%s · %s (强度 %d, 收盘 %.2f)", bars[sig.Index].Time, sig.Reason, sig.Score, price)
						break
					}
				}
			}
		case "trailing_stop":
			// Threshold = drawdown % from 20-day peak (or paper position high water mark)
			ddThresh := r.Threshold
			if ddThresh <= 0 {
				ddThresh = 8.0
			}
			bars, err := e.marketSvc.KLine(ctx, r.Symbol, market.PeriodDay, market.AdjustQFQ, 30)
			if err == nil && len(bars) >= 5 {
				peak := 0.0
				for i := max(0, len(bars)-20); i < len(bars); i++ {
					if bars[i].High > peak {
						peak = bars[i].High
					}
				}
				cur := bars[len(bars)-1].Close
				if hasQ && q.Price > 0 {
					cur = q.Price
					if cur > peak {
						peak = cur
					}
				}
				if peak > 0 && cur > 0 {
					ddPct := (peak - cur) / peak * 100
					if ddPct >= ddThresh {
						hit = true
						dir = "sell"
						price = cur
						title = fmt.Sprintf("%s 触发移动止盈回撤 -%.1f%%", r.Name, ddPct)
						detail = fmt.Sprintf("现价 %.2f 较近期高点 %.2f 回撤 %.2f%%（阈值 %.1f%%）", cur, peak, ddPct, ddThresh)
					}
				}
			}
		case "ma_below":
			// Threshold = MA period (e.g. 10 or 20)
			period := int(r.Threshold)
			if period <= 1 {
				period = 20
			}
			bars, err := e.marketSvc.KLine(ctx, r.Symbol, market.PeriodDay, market.AdjustQFQ, max(period+10, 40))
			if err == nil && len(bars) >= period {
				closes := make([]float64, len(bars))
				for i, b := range bars {
					closes[i] = b.Close
				}
				ma := indicator.SMA(closes, period)
				lastMA := ma[len(ma)-1]
				cur := bars[len(bars)-1].Close
				if hasQ && q.Price > 0 {
					cur = q.Price
				}
				if lastMA > 0 && cur > 0 && cur < lastMA {
					hit = true
					dir = "sell"
					price = cur
					title = fmt.Sprintf("%s 跌破 MA%d 止损线", r.Name, period)
					detail = fmt.Sprintf("现价 %.2f 已跌破 MA%d (%.2f)，注意纪律止损", cur, period, lastMA)
				}
			}
		case "vol_breakout":
			// Threshold = min gain % (default 3%) with volume >= 1.8x 5-day avg volume
			minGain := r.Threshold
			if minGain <= 0 {
				minGain = 3.0
			}
			bars, err := e.marketSvc.KLine(ctx, r.Symbol, market.PeriodDay, market.AdjustQFQ, 30)
			if err == nil && len(bars) >= 10 {
				ind := indicator.Compute(bars)
				last := len(bars) - 1
				volMA := ind.VolMA5[last]
				curPct := bars[last].ChangePct
				if hasQ && q.Price > 0 {
					curPct = q.ChangePct
				}
				if volMA > 0 && bars[last].Volume >= volMA*1.8 && curPct >= minGain {
					hit = true
					dir = "buy"
					price = bars[last].Close
					if hasQ && q.Price > 0 {
						price = q.Price
					}
					title = fmt.Sprintf("%s 放量突破 (%+.1f%%)", r.Name, curPct)
					detail = fmt.Sprintf("量比 %.1fx (相对5日均量)，现价 %.2f (%+.2f%%)", bars[last].Volume/volMA, price, curPct)
				}
			}
		}

		if !hit {
			continue
		}
		logEntry := storage.SignalLog{
			Symbol:    r.Symbol,
			Name:      r.Name,
			Direction: dir,
			Title:     title,
			Detail:    detail,
			Price:     price,
			CreatedAt: now,
		}
		id, err := e.db.AppendSignalLog(logEntry)
		if err == nil {
			logEntry.ID = id
		}
		_ = e.db.MarkAlertRuleFired(r.ID, now)
		fired = append(fired, logEntry)

		e.mu.Lock()
		cb := e.onSignal
		e.mu.Unlock()
		if cb != nil {
			cb(logEntry)
		}
		// Dispatch to Feishu / DingTalk webhooks asynchronously if configured
		go notify.SendAll(context.Background(), e.cfgMgr.Get(), logEntry.Title, logEntry.Detail)
	}
	return fired, nil
}

// GenerateReview invokes DeepSeek + openmodu/modu Agent with market tools to produce
// a Morning Strategy ("morning") or Daily Review ("daily") report and archives it in SQLite.
func (e *Engine) GenerateReview(ctx context.Context, kind string, onDelta func(string)) (storage.ReviewReport, error) {
	cfg := e.cfgMgr.Get()
	modelID := cfg.FastModel
	if cfg.DeepModel != "" {
		modelID = cfg.DeepModel
	}
	model, err := ai.RegisterDeepSeek(cfg, modelID)
	if err != nil {
		return storage.ReviewReport{}, err
	}

	today := time.Now().Format("2006-01-02")
	var title, prompt string
	if kind == "morning" {
		title = fmt.Sprintf("%s 盘前必读与交易策略", today)
		prompt = "请先调用工具获取大盘指数、最新财联社财经快讯、板块资金流向与用户自选股列表，然后输出今日《盘前必读与交易策略》Markdown 报告，包含：1) 隔夜外盘与重要快讯催化；2) 昨日领涨主线与资金动向；3) 自选股今日重点观察点位与应对预案；4) 仓位与风控提示。"
	} else {
		kind = "daily"
		title = fmt.Sprintf("%s 每日复盘报告", today)
		prompt = "请先调用工具获取今日大盘指数、行业与概念板块资金流向、财联社快讯以及用户自选股表现，然后输出今日《每日复盘报告》Markdown，包含：1) 指数与市场情绪总览；2) 主力资金净流入/流出主线解析；3) 自选股强弱复盘；4) 明日应对策略与风险提示。"
	}

	ag := agent.NewAgent(types.Config{
		InitialState: &types.State{
			SystemPrompt: "你是资深 A 股/港美股投研复盘总监，由 DeepSeek 驱动。必须基于工具采集的真实实时数据撰写结构清晰、信息密度高、可执行性强的中文 Markdown 复盘报告，严禁编造数据。",
			Model:        model,
			Tools:        ai.BuildStockTools(e.marketSvc, e.db),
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
	defer unsub()

	if err := ag.Prompt(ctx, prompt); err != nil {
		return storage.ReviewReport{}, err
	}

	report := storage.ReviewReport{
		ReportDate: today,
		Kind:       kind,
		Title:      title,
		Content:    strings.TrimSpace(buf.String()),
		Model:      model.ID,
		CreatedAt:  time.Now(),
	}
	id, err := e.db.SaveReviewReport(report)
	if err != nil {
		return report, err
	}
	report.ID = id
	return report, nil
}
