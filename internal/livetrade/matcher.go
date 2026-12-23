package livetrade

import (
	"fmt"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/dyike/CortexGo/internal/market"
	"github.com/dyike/CortexGo/internal/storage"
)

// MatchConfig defines the simulated execution and risk parameters for the $100 live account.
type MatchConfig struct {
	MaxStaleAge         time.Duration
	SlippageBps         decimal.Decimal // e.g. 5 bps = 0.05%
	FeeRate             decimal.Decimal // e.g. 0.0005 = 0.05%
	MinNotionalUSD      decimal.Decimal // e.g. 1.00 USD
	MaxPositionPct      decimal.Decimal // e.g. 35.0 (%)
	MaxSpreadPct        decimal.Decimal // e.g. 1.5 (%) max bid-ask spread guard
	MaxPriceDriftPct    decimal.Decimal // e.g. 1.5 (%) max adverse drift between signal & fill
	MaxDailyDrawdownPct decimal.Decimal // e.g. 5.0 (%) intraday loss limit blocking new BUY
}

// DefaultMatchConfig returns sensible defaults for a $100 US fractional-share account.
func DefaultMatchConfig() MatchConfig {
	return MatchConfig{
		MaxStaleAge:         30 * time.Second,
		SlippageBps:         decimal.NewFromFloat(5.0),
		FeeRate:             decimal.NewFromFloat(0.0005),
		MinNotionalUSD:      decimal.NewFromInt(1),
		MaxPositionPct:      decimal.NewFromFloat(35.0),
		MaxSpreadPct:        decimal.NewFromFloat(1.5),
		MaxPriceDriftPct:    decimal.NewFromFloat(1.5),
		MaxDailyDrawdownPct: decimal.NewFromFloat(5.0),
	}
}

// FillRequest contains all inputs needed to validate and atomically execute a simulated order.
type FillRequest struct {
	AccountID        int64
	AccountName      string // Optional; defaults to DefaultLiveAccountName
	DecisionID       int64
	Side             string // "BUY" | "SELL"
	Symbol           string
	NotionalUSD      decimal.Decimal
	Quote            QuoteSnapshot
	SignalPrice      decimal.Decimal // Optional snapshot price when AI began deciding (adverse drift guard)
	TotalEquity      decimal.Decimal
	DailyDrawdownPct float64 // Positive percentage drop from today's equity peak/open (e.g. 5.2 means -5.2%)
	AllowedPool      map[string]bool
	Now              time.Time
}

// Matcher validates AI decisions against market freshness & risk rules and commits fills atomically.
type Matcher struct {
	db  *storage.DB
	cfg MatchConfig
}

// NewMatcher creates a decimal-exact simulated order matcher.
func NewMatcher(db *storage.DB, cfg MatchConfig) *Matcher {
	return &Matcher{db: db, cfg: cfg}
}

// Execute validates the order and atomically updates cash, position, trade, and decision status in SQLite.
func (m *Matcher) Execute(req FillRequest) (storage.LiveTrade, error) {
	now := req.Now
	if now.IsZero() {
		now = time.Now()
	}
	side := strings.ToUpper(strings.TrimSpace(req.Side))
	if side != "BUY" && side != "SELL" {
		return storage.LiveTrade{}, fmt.Errorf("不支持的交易方向: %s", req.Side)
	}
	canon, mkt := market.NormalizeSymbol(req.Symbol)
	if canon == "" || (mkt != market.MarketUS && mkt != market.MarketHK) {
		return storage.LiveTrade{}, fmt.Errorf("仅支持美股或港股标的，收到: %s", req.Symbol)
	}
	if side == "BUY" && len(req.AllowedPool) > 0 && !req.AllowedPool[canon] {
		return storage.LiveTrade{}, fmt.Errorf("标的 %s 不在当前观察池内，拒绝买入", market.DisplayCode(canon))
	}
	if req.Quote.IsStale(now, m.cfg.MaxStaleAge) {
		return storage.LiveTrade{}, fmt.Errorf("标的 %s 行情已过期或无有效报价（阈值 %v），跳过撮合", market.DisplayCode(canon), m.cfg.MaxStaleAge)
	}
	// Order-book microstructure sanity check (crossed book / abnormal spread / halt protection)
	if req.Quote.Bid1.IsPositive() && req.Quote.Ask1.IsPositive() {
		if req.Quote.Bid1.GreaterThan(req.Quote.Ask1) {
			return storage.LiveTrade{}, fmt.Errorf("标的 %s 盘口倒挂（Bid1 $%s > Ask1 $%s），疑似异常报价，跳过撮合",
				market.DisplayCode(canon), req.Quote.Bid1.StringFixed(2), req.Quote.Ask1.StringFixed(2))
		}
		if m.cfg.MaxSpreadPct.IsPositive() {
			mid := req.Quote.Bid1.Add(req.Quote.Ask1).Div(decimal.NewFromInt(2))
			if mid.IsPositive() {
				spreadPct := req.Quote.Ask1.Sub(req.Quote.Bid1).Div(mid).Mul(decimal.NewFromInt(100))
				if spreadPct.GreaterThan(m.cfg.MaxSpreadPct) {
					return storage.LiveTrade{}, fmt.Errorf("标的 %s 买卖价差过大（%.2f%% > 上限 %s%%），流动性不足，跳过撮合",
						market.DisplayCode(canon), spreadPct.InexactFloat64(), m.cfg.MaxSpreadPct.StringFixed(2))
				}
			}
		}
	}

	accName := strings.TrimSpace(req.AccountName)
	if accName == "" {
		accName = storage.DefaultLiveAccountName
	}
	acc, err := m.db.GetLiveAccountByName(accName)
	if err != nil {
		return storage.LiveTrade{}, fmt.Errorf("读取模拟账本失败: %w", err)
	}
	cash, err := decimal.NewFromString(acc.Cash)
	if err != nil {
		return storage.LiveTrade{}, fmt.Errorf("解析账户现金失败: %w", err)
	}

	bpsFactor := m.cfg.SlippageBps.Div(decimal.NewFromInt(10000))
	one := decimal.NewFromInt(1)
	hundred := decimal.NewFromInt(100)

	switch side {
	case "BUY":
		if m.cfg.MaxDailyDrawdownPct.IsPositive() && decimal.NewFromFloat(req.DailyDrawdownPct).GreaterThanOrEqual(m.cfg.MaxDailyDrawdownPct) {
			return storage.LiveTrade{}, fmt.Errorf("触发日内回撤熔断（当前回撤 %.2f%% >= 上限 %s%%），暂停新开仓，仅允许卖出减仓",
				req.DailyDrawdownPct, m.cfg.MaxDailyDrawdownPct.StringFixed(1))
		}
		if req.NotionalUSD.LessThan(m.cfg.MinNotionalUSD) {
			return storage.LiveTrade{}, fmt.Errorf("下单金额 $%s 低于最小成交额 $%s", req.NotionalUSD.StringFixed(2), m.cfg.MinNotionalUSD.StringFixed(2))
		}
		refPrice := req.Quote.Last
		if req.Quote.Ask1.IsPositive() {
			refPrice = req.Quote.Ask1
		}
		if !refPrice.IsPositive() {
			return storage.LiveTrade{}, fmt.Errorf("无效的买入参考价")
		}
		if req.SignalPrice.IsPositive() && m.cfg.MaxPriceDriftPct.IsPositive() {
			adversePct := refPrice.Sub(req.SignalPrice).Div(req.SignalPrice).Mul(hundred)
			if adversePct.GreaterThan(m.cfg.MaxPriceDriftPct) {
				return storage.LiveTrade{}, fmt.Errorf("触发滑点/追高保护：%s 决策期间涨幅 %.2f%% 超过上限 %s%%（快照 $%s -> 现价 $%s）",
					market.DisplayCode(canon), adversePct.InexactFloat64(), m.cfg.MaxPriceDriftPct.StringFixed(2),
					req.SignalPrice.StringFixed(2), refPrice.StringFixed(2))
			}
		}
		fillPrice := refPrice.Mul(one.Add(bpsFactor)).Round(6)
		if !fillPrice.IsPositive() {
			return storage.LiveTrade{}, fmt.Errorf("无效的买入参考价")
		}

		if req.NotionalUSD.GreaterThan(cash) {
			return storage.LiveTrade{}, fmt.Errorf("可用现金不足：请求 $%s，当前可用 $%s",
				req.NotionalUSD.StringFixed(2), cash.StringFixed(2))
		}

		// Compute fractional shares truncated to 6 decimal places.
		// If AI requested an amount within cash that only exceeds cash due to fee, trim shares to fit net-of-fee cash.
		effectiveNotional := req.NotionalUSD
		maxNetNotional := cash.Div(one.Add(m.cfg.FeeRate))
		if effectiveNotional.GreaterThan(maxNetNotional) {
			effectiveNotional = maxNetNotional
		}
		shares := effectiveNotional.Div(fillPrice).Truncate(6)
		if !shares.IsPositive() {
			return storage.LiveTrade{}, fmt.Errorf("计算所得碎股数量为 0")
		}
		actualNotional := shares.Mul(fillPrice).Round(6)
		fee := actualNotional.Mul(m.cfg.FeeRate).Round(6)
		totalCost := actualNotional.Add(fee)

		if totalCost.GreaterThan(cash) {
			return storage.LiveTrade{}, fmt.Errorf("可用现金不足：需 $%s（含手续费 $%s），当前可用 $%s",
				totalCost.StringFixed(2), fee.StringFixed(4), cash.StringFixed(2))
		}

		// Single-position concentration check
		pos, exists, err := m.db.GetLivePosition(acc.ID, canon)
		if err != nil {
			return storage.LiveTrade{}, err
		}
		var oldShares, oldAvgCost decimal.Decimal
		if exists {
			oldShares, _ = decimal.NewFromString(pos.Shares)
			oldAvgCost, _ = decimal.NewFromString(pos.AvgCost)
		}
		newShares := oldShares.Add(shares).Round(6)
		if req.TotalEquity.IsPositive() && m.cfg.MaxPositionPct.IsPositive() {
			projectedVal := newShares.Mul(fillPrice)
			limitVal := req.TotalEquity.Mul(m.cfg.MaxPositionPct).Div(hundred)
			if projectedVal.GreaterThan(limitVal.Add(decimal.NewFromFloat(0.05))) {
				return storage.LiveTrade{}, fmt.Errorf("触发单票仓位风控：%s 买入后市值 $%s 将超过上限 %s%% ($%s)",
					market.DisplayCode(canon), projectedVal.StringFixed(2), m.cfg.MaxPositionPct.StringFixed(0), limitVal.StringFixed(2))
			}
		}

		totalPosCost := oldShares.Mul(oldAvgCost).Add(actualNotional).Add(fee)
		newAvgCost := totalPosCost.Div(newShares).Round(6)
		newCash := cash.Sub(totalCost).Round(6)
		slipFloat, _ := m.cfg.SlippageBps.Float64()

		return m.db.ExecuteLiveFillTx(storage.LiveFillTxInput{
			AccountID:      acc.ID,
			DecisionID:     req.DecisionID,
			NewCash:        newCash.StringFixed(6),
			PositionSymbol: canon,
			NewShares:      newShares.StringFixed(6),
			NewAvgCost:     newAvgCost.StringFixed(6),
			DeletePosition: false,
			Trade: storage.LiveTrade{
				AccountID:   acc.ID,
				DecisionID:  req.DecisionID,
				Symbol:      canon,
				Side:        "BUY",
				FillPrice:   fillPrice.StringFixed(6),
				QuotePrice:  req.Quote.Last.StringFixed(6),
				BidPrice:    req.Quote.Bid1.StringFixed(6),
				AskPrice:    req.Quote.Ask1.StringFixed(6),
				Shares:      shares.StringFixed(6),
				NotionalUSD: actualNotional.StringFixed(6),
				FeeUSD:      fee.StringFixed(6),
				SlippageBps: slipFloat,
				RealizedPnL: "0.000000",
				CashAfter:   newCash.StringFixed(6),
				QuoteTime:   req.Quote.QuoteTime,
				ExecutedAt:  now,
			},
		})

	case "SELL":
		pos, exists, err := m.db.GetLivePosition(acc.ID, canon)
		if err != nil {
			return storage.LiveTrade{}, err
		}
		if !exists {
			return storage.LiveTrade{}, fmt.Errorf("当前未持有 %s，无法卖出", market.DisplayCode(canon))
		}
		oldShares, _ := decimal.NewFromString(pos.Shares)
		oldAvgCost, _ := decimal.NewFromString(pos.AvgCost)
		if !oldShares.IsPositive() {
			return storage.LiveTrade{}, fmt.Errorf("持仓 %s 数量为 0，无法卖出", market.DisplayCode(canon))
		}

		refPrice := req.Quote.Last
		if req.Quote.Bid1.IsPositive() {
			refPrice = req.Quote.Bid1
		}
		if !refPrice.IsPositive() {
			return storage.LiveTrade{}, fmt.Errorf("无效的卖出参考价")
		}
		if req.SignalPrice.IsPositive() && m.cfg.MaxPriceDriftPct.IsPositive() {
			adversePct := req.SignalPrice.Sub(refPrice).Div(req.SignalPrice).Mul(hundred)
			if adversePct.GreaterThan(m.cfg.MaxPriceDriftPct) {
				return storage.LiveTrade{}, fmt.Errorf("触发滑点/闪崩保护：%s 决策期间跌幅 %.2f%% 超过上限 %s%%（快照 $%s -> 现价 $%s）",
					market.DisplayCode(canon), adversePct.InexactFloat64(), m.cfg.MaxPriceDriftPct.StringFixed(2),
					req.SignalPrice.StringFixed(2), refPrice.StringFixed(2))
			}
		}
		fillPrice := refPrice.Mul(one.Sub(bpsFactor)).Round(6)
		if !fillPrice.IsPositive() {
			return storage.LiveTrade{}, fmt.Errorf("无效的卖出参考价")
		}

		// Allow full liquidation even if the entire remaining position value has dropped below MinNotionalUSD.
		posValue := oldShares.Mul(fillPrice)
		if !req.NotionalUSD.IsPositive() {
			return storage.LiveTrade{}, fmt.Errorf("卖出金额必须大于 0")
		}
		if req.NotionalUSD.LessThan(m.cfg.MinNotionalUSD) && posValue.GreaterThanOrEqual(m.cfg.MinNotionalUSD) {
			return storage.LiveTrade{}, fmt.Errorf("下单金额 $%s 低于最小成交额 $%s", req.NotionalUSD.StringFixed(2), m.cfg.MinNotionalUSD.StringFixed(2))
		}

		sellShares := req.NotionalUSD.Div(fillPrice).Truncate(6)
		if sellShares.GreaterThan(oldShares) || posValue.LessThan(m.cfg.MinNotionalUSD) {
			sellShares = oldShares
		}
		remShares := oldShares.Sub(sellShares).Round(6)
		// Avoid tiny dust positions (< $0.50 remaining)
		if remShares.IsPositive() && remShares.Mul(fillPrice).LessThan(decimal.NewFromFloat(0.50)) {
			sellShares = oldShares
			remShares = decimal.Zero
		}
		if !sellShares.IsPositive() {
			return storage.LiveTrade{}, fmt.Errorf("计算所得卖出股数为 0")
		}

		actualNotional := sellShares.Mul(fillPrice).Round(6)
		fee := actualNotional.Mul(m.cfg.FeeRate).Round(6)
		proceeds := actualNotional.Sub(fee).Round(6)
		realizedPnL := proceeds.Sub(oldAvgCost.Mul(sellShares)).Round(6)
		newCash := cash.Add(proceeds).Round(6)
		slipFloat, _ := m.cfg.SlippageBps.Float64()

		return m.db.ExecuteLiveFillTx(storage.LiveFillTxInput{
			AccountID:      acc.ID,
			DecisionID:     req.DecisionID,
			NewCash:        newCash.StringFixed(6),
			PositionSymbol: canon,
			NewShares:      remShares.StringFixed(6),
			NewAvgCost:     oldAvgCost.StringFixed(6),
			DeletePosition: !remShares.IsPositive(),
			Trade: storage.LiveTrade{
				AccountID:   acc.ID,
				DecisionID:  req.DecisionID,
				Symbol:      canon,
				Side:        "SELL",
				FillPrice:   fillPrice.StringFixed(6),
				QuotePrice:  req.Quote.Last.StringFixed(6),
				BidPrice:    req.Quote.Bid1.StringFixed(6),
				AskPrice:    req.Quote.Ask1.StringFixed(6),
				Shares:      sellShares.StringFixed(6),
				NotionalUSD: actualNotional.StringFixed(6),
				FeeUSD:      fee.StringFixed(6),
				SlippageBps: slipFloat,
				RealizedPnL: realizedPnL.StringFixed(6),
				CashAfter:   newCash.StringFixed(6),
				QuoteTime:   req.Quote.QuoteTime,
				ExecutedAt:  now,
			},
		})
	}

	return storage.LiveTrade{}, fmt.Errorf("未知交易方向: %s", side)
}
