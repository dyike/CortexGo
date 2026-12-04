package portfolio

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/dyike/CortexGo/internal/market"
	"github.com/dyike/CortexGo/internal/storage"
)

// FeeConfig configures simulated brokerage commission & stamp duty.
type FeeConfig struct {
	CommissionRate float64 // e.g. 0.00025 (万2.5)
	MinCommission  float64 // e.g. 5.0 RMB for A-share
	StampDutyRate  float64 // e.g. 0.0005 (千0.5 sell-only for A-share)
	EnforceTPlus1  bool
}

// DefaultFeeConfig returns realistic China A-share retail fee rules.
func DefaultFeeConfig() FeeConfig {
	return FeeConfig{
		CommissionRate: 0.00025,
		MinCommission:  5.0,
		StampDutyRate:  0.0005,
		EnforceTPlus1:  true,
	}
}

// OrderRequest specifies a simulated buy or sell order.
type OrderRequest struct {
	Symbol   string
	Name     string
	Market   string
	Side     string // "buy" | "sell"
	Price    float64
	Shares   float64
	Strategy string
	Reason   string
	PlanID   int64
	At       time.Time
}

// PositionView enriches a PaperPosition with live quote and unrealized PnL.
type PositionView struct {
	storage.PaperPosition
	LastPrice       float64
	MarketValue     float64
	UnrealizedPnL   float64
	UnrealizedPct   float64
	DrawdownFromPeak float64
	WeightPct       float64
}

// AccountSummary summarizes total equity, cash, positions, and drawdown.
type AccountSummary struct {
	Account       storage.PaperAccount
	Positions     []PositionView
	MarketValue   float64
	TotalEquity   float64
	TotalPnL      float64
	TotalReturnPct float64
	CashPct       float64
	MaxDrawdownPct float64
	RiskWarnings  []string
}

// Engine manages paper trading orders, mark-to-market summaries, and attribution.
type Engine struct {
	db   *storage.DB
	fees FeeConfig
}

// NewEngine creates a portfolio Engine backed by SQLite.
func NewEngine(db *storage.DB) *Engine {
	return &Engine{db: db, fees: DefaultFeeConfig()}
}

// WithFees sets custom fee rules (useful in tests or US/HK accounts).
func (e *Engine) WithFees(f FeeConfig) *Engine {
	e.fees = f
	return e
}

// ExecuteOrder validates and executes a buy/sell order on the default paper account.
func (e *Engine) ExecuteOrder(req OrderRequest) (storage.PaperTrade, error) {
	acc, err := e.db.GetDefaultPaperAccount()
	if err != nil {
		return storage.PaperTrade{}, fmt.Errorf("读取模拟账户失败: %w", err)
	}
	canon, mkt := market.NormalizeSymbol(req.Symbol)
	if canon == "" {
		return storage.PaperTrade{}, fmt.Errorf("无效的股票代码: %s", req.Symbol)
	}
	if req.Market != "" {
		mkt = strings.ToUpper(req.Market)
	}
	if req.Price <= 0 || req.Shares <= 0 {
		return storage.PaperTrade{}, fmt.Errorf("价格与股数必须大于 0")
	}
	now := req.At
	if now.IsZero() {
		now = time.Now()
	}
	side := strings.ToLower(strings.TrimSpace(req.Side))
	amount := req.Price * req.Shares
	comm := e.calcCommission(amount, mkt)
	stamp := 0.0
	if side == "sell" && mkt == "CN" {
		stamp = amount * e.fees.StampDutyRate
	}

	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = market.DisplayCode(canon)
	}
	strategy := strings.TrimSpace(req.Strategy)
	if strategy == "" {
		strategy = "manual"
	}

	switch side {
	case "buy":
		totalCost := amount + comm
		if totalCost > acc.Cash+1e-6 {
			return storage.PaperTrade{}, fmt.Errorf("可用资金不足：需要 %.2f，当前可用 %.2f", totalCost, acc.Cash)
		}
		pos, exists, err := e.db.GetPaperPosition(acc.ID, canon)
		if err != nil {
			return storage.PaperTrade{}, err
		}
		newShares := req.Shares
		newCost := (amount + comm) / req.Shares
		hwm := req.Price
		if exists && pos.Shares > 0 {
			newShares = pos.Shares + req.Shares
			newCost = (pos.AvgCost*pos.Shares + amount + comm) / newShares
			hwm = math.Max(pos.HighWaterMark, req.Price)
			if pos.Name != "" && name == market.DisplayCode(canon) {
				name = pos.Name
			}
		}
		if err := e.db.UpdatePaperCash(acc.ID, acc.Cash-totalCost); err != nil {
			return storage.PaperTrade{}, err
		}
		if err := e.db.UpsertPaperPosition(storage.PaperPosition{
			AccountID:     acc.ID,
			Symbol:        canon,
			Name:          name,
			Market:        mkt,
			Shares:        newShares,
			AvgCost:       newCost,
			HighWaterMark: hwm,
			LastBuyDate:   now.Format("2006-01-02"),
			UpdatedAt:     now,
		}); err != nil {
			return storage.PaperTrade{}, err
		}
		tr := storage.PaperTrade{
			AccountID:  acc.ID,
			Symbol:     canon,
			Name:       name,
			Market:     mkt,
			Side:       "buy",
			Price:      req.Price,
			Shares:     req.Shares,
			Amount:     amount,
			Commission: comm,
			Strategy:   strategy,
			Reason:     req.Reason,
			PlanID:     req.PlanID,
			TradedAt:   now,
		}
		id, err := e.db.InsertPaperTrade(tr)
		tr.ID = id
		return tr, err

	case "sell":
		pos, exists, err := e.db.GetPaperPosition(acc.ID, canon)
		if err != nil {
			return storage.PaperTrade{}, err
		}
		if !exists || pos.Shares < req.Shares-1e-6 {
			avail := 0.0
			if exists {
				avail = pos.Shares
			}
			return storage.PaperTrade{}, fmt.Errorf("持仓不足：尝试卖出 %.0f 股，当前仅持仓 %.0f 股", req.Shares, avail)
		}
		if e.fees.EnforceTPlus1 && mkt == "CN" && pos.LastBuyDate == now.Format("2006-01-02") {
			return storage.PaperTrade{}, fmt.Errorf("触发 A 股 T+1 限制：%s 当日买入份额不可当日卖出", name)
		}
		proceeds := amount - comm - stamp
		realized := proceeds - pos.AvgCost*req.Shares
		holdDays := 0
		if pos.LastBuyDate != "" {
			if buyT, err := time.Parse("2006-01-02", pos.LastBuyDate); err == nil {
				d := int(now.Sub(buyT).Hours() / 24)
				if d > 0 {
					holdDays = d
				}
			}
		}
		if err := e.db.UpdatePaperCash(acc.ID, acc.Cash+proceeds); err != nil {
			return storage.PaperTrade{}, err
		}
		pos.Shares -= req.Shares
		pos.UpdatedAt = now
		if err := e.db.UpsertPaperPosition(pos); err != nil {
			return storage.PaperTrade{}, err
		}
		tr := storage.PaperTrade{
			AccountID:   acc.ID,
			Symbol:      canon,
			Name:        pos.Name,
			Market:      pos.Market,
			Side:        "sell",
			Price:       req.Price,
			Shares:      req.Shares,
			Amount:      amount,
			Commission:  comm,
			StampDuty:   stamp,
			RealizedPnL: realized,
			HoldDays:    holdDays,
			Strategy:    strategy,
			Reason:      req.Reason,
			PlanID:      req.PlanID,
			TradedAt:    now,
		}
		id, err := e.db.InsertPaperTrade(tr)
		tr.ID = id
		return tr, err

	default:
		return storage.PaperTrade{}, fmt.Errorf("不支持的交易方向: %s", req.Side)
	}
}

func (e *Engine) calcCommission(amount float64, mkt string) float64 {
	c := amount * e.fees.CommissionRate
	if (mkt == "CN" || mkt == "ETF") && c < e.fees.MinCommission {
		c = e.fees.MinCommission
	}
	return c
}

// Summary computes mark-to-market equity, position weights, and portfolio risk warnings.
// quotes may be nil or partial; missing symbols fall back to AvgCost.
func (e *Engine) Summary(quotes map[string]market.Quote) (AccountSummary, error) {
	acc, err := e.db.GetDefaultPaperAccount()
	if err != nil {
		return AccountSummary{}, err
	}
	positions, err := e.db.ListPaperPositions(acc.ID)
	if err != nil {
		return AccountSummary{}, err
	}

	var mv float64
	views := make([]PositionView, 0, len(positions))
	for _, p := range positions {
		last := p.AvgCost
		if q, ok := quotes[p.Symbol]; ok && q.Price > 0 {
			last = q.Price
			if last > p.HighWaterMark {
				p.HighWaterMark = last
				_ = e.db.UpdatePositionHighWaterMark(acc.ID, p.Symbol, last)
			}
		}
		val := last * p.Shares
		mv += val
		pnl := (last - p.AvgCost) * p.Shares
		pnlPct := 0.0
		if p.AvgCost > 0 {
			pnlPct = (last - p.AvgCost) / p.AvgCost * 100
		}
		ddPeak := 0.0
		if p.HighWaterMark > 0 && last < p.HighWaterMark {
			ddPeak = (p.HighWaterMark - last) / p.HighWaterMark * 100
		}
		views = append(views, PositionView{
			PaperPosition:    p,
			LastPrice:        last,
			MarketValue:      val,
			UnrealizedPnL:    pnl,
			UnrealizedPct:    pnlPct,
			DrawdownFromPeak: ddPeak,
		})
	}

	equity := acc.Cash + mv
	var warnings []string
	for i := range views {
		if equity > 0 {
			views[i].WeightPct = views[i].MarketValue / equity * 100
		}
		if views[i].WeightPct > 30 {
			warnings = append(warnings, fmt.Sprintf("%s 单票仓位 %.1f%% 偏重（建议 <= 25%%）", views[i].Name, views[i].WeightPct))
		}
		if views[i].UnrealizedPct <= -8 {
			warnings = append(warnings, fmt.Sprintf("%s 浮亏 %.1f%% 已触及常规止损警戒线", views[i].Name, views[i].UnrealizedPct))
		}
		if views[i].DrawdownFromPeak >= 8 {
			warnings = append(warnings, fmt.Sprintf("%s 较持仓高点回撤 %.1f%%，注意移动止盈", views[i].Name, views[i].DrawdownFromPeak))
		}
	}

	// Compute max drawdown from NAV history
	snaps, _ := e.db.ListPaperNAVSnapshots(acc.ID, 365)
	peak := acc.InitialCash
	maxDD := 0.0
	for _, s := range snaps {
		if s.Equity > peak {
			peak = s.Equity
		}
		if peak > 0 {
			dd := (peak - s.Equity) / peak * 100
			if dd > maxDD {
				maxDD = dd
			}
		}
	}
	if equity > peak {
		peak = equity
	}
	curDD := 0.0
	if peak > 0 && equity < peak {
		curDD = (peak - equity) / peak * 100
		if curDD > maxDD {
			maxDD = curDD
		}
	}
	if curDD >= 10 {
		warnings = append(warnings, fmt.Sprintf("账户当前回撤 %.1f%%，建议降低单笔风险敞口", curDD))
	}

	totalPnL := equity - acc.InitialCash
	totalRet := 0.0
	if acc.InitialCash > 0 {
		totalRet = totalPnL / acc.InitialCash * 100
	}
	cashPct := 100.0
	if equity > 0 {
		cashPct = acc.Cash / equity * 100
	}

	// Snapshot today's NAV
	if equity > 0 {
		_ = e.db.UpsertPaperNAVSnapshot(storage.PaperNAVSnapshot{
			AccountID:   acc.ID,
			NavDate:     time.Now().Format("2006-01-02"),
			Equity:      equity,
			Cash:        acc.Cash,
			MarketValue: mv,
			DailyPnL:    totalPnL,
			DrawdownPct: curDD,
		})
	}

	return AccountSummary{
		Account:        acc,
		Positions:      views,
		MarketValue:    mv,
		TotalEquity:    equity,
		TotalPnL:       totalPnL,
		TotalReturnPct: totalRet,
		CashPct:        cashPct,
		MaxDrawdownPct: maxDD,
		RiskWarnings:   warnings,
	}, nil
}
