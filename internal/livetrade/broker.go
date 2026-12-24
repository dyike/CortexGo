package livetrade

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	lbconfig "github.com/longbridge/openapi-go/config"
	lbtrade "github.com/longbridge/openapi-go/trade"
	"github.com/shopspring/decimal"

	"github.com/dyike/CortexGo/internal/config"
	"github.com/dyike/CortexGo/internal/market"
	"github.com/dyike/CortexGo/internal/storage"
)

// BrokerAccountInfo summarizes the connected broker account's real USD balance and available shares.
type BrokerAccountInfo struct {
	Connected     bool
	Channel       string                     // e.g. "lb_papertrading"
	Currency      string                     // "USD"
	AvailableCash decimal.Decimal            // Real USD available cash on broker
	NetAssets     decimal.Decimal            // Real USD net assets on broker
	Positions     map[string]decimal.Decimal // Canonical symbol -> broker available quantity
	UpdatedAt     time.Time
	LastError     string
}

// BrokerOrderRequest describes a validated, whole-share marketable limit order to send to a broker.
type BrokerOrderRequest struct {
	Symbol     string          // Canonical symbol e.g. "usPSQ"
	Side       string          // "BUY" | "SELL"
	Quantity   uint64          // Strict whole shares >= 1
	LimitPrice decimal.Decimal // Protective marketable limit price (rounded to $0.01)
	Remark     string
}

// BrokerOrderResult captures the broker's real fill result after submission & confirmation.
type BrokerOrderResult struct {
	OrderID       string
	Status        string // "filled" | "partial" | "cancelled" | "rejected"
	ExecutedQty   uint64
	ExecutedPrice decimal.Decimal
	FeeUSD        decimal.Decimal
	Message       string
}

// OrderBroker abstracts real/paper broker order execution (Longbridge TradeContext) for testability.
type OrderBroker interface {
	AccountInfo(ctx context.Context) (BrokerAccountInfo, error)
	SubmitMarketableLimit(ctx context.Context, req BrokerOrderRequest) (BrokerOrderResult, error)
	Close()
}

// MultiCurrencyBroker is an optional extension allowing currency-specific balance queries (USD / HKD).
type MultiCurrencyBroker interface {
	AccountInfoForCurrency(ctx context.Context, currency string) (BrokerAccountInfo, error)
}

// LongbridgeBroker routes validated whole-share orders to Longbridge OpenAPI TradeContext.
type LongbridgeBroker struct {
	cfgMgr *config.Manager

	mu   sync.Mutex
	tctx *lbtrade.TradeContext
}

// NewLongbridgeBroker constructs a lazy-connecting Longbridge TradeContext broker adapter.
func NewLongbridgeBroker(cfgMgr *config.Manager) *LongbridgeBroker {
	return &LongbridgeBroker{cfgMgr: cfgMgr}
}

func (b *LongbridgeBroker) ensureClient() (*lbtrade.TradeContext, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.tctx != nil {
		return b.tctx, nil
	}
	cfg := b.cfgMgr.Get()
	if !cfg.IsLongbridgeConfigured() {
		return nil, fmt.Errorf("未配置长桥 OpenAPI 凭证，无法连接交易接口")
	}
	lbCfg, err := lbconfig.New(lbconfig.WithConfigKey(
		cfg.LongbridgeAppKey,
		cfg.LongbridgeAppSecret,
		cfg.LongbridgeAccessToken,
	))
	if err != nil {
		return nil, fmt.Errorf("初始化长桥交易配置失败: %w", err)
	}
	lbCfg.ReadQueueSize = 512
	lbCfg.WriteQueueSize = 128
	lbCfg.SetLogger(quietLBLogger{})
	tctx, err := lbtrade.NewFromCfg(lbCfg)
	if err != nil {
		return nil, fmt.Errorf("连接长桥交易接口失败: %w", err)
	}
	b.tctx = tctx
	return tctx, nil
}

// Close closes the underlying TradeContext connection cleanly.
func (b *LongbridgeBroker) Close() {
	b.mu.Lock()
	old := b.tctx
	b.tctx = nil
	b.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
}

// AccountInfo queries the real USD cash balance, account channel, and available positions from Longbridge.
func (b *LongbridgeBroker) AccountInfo(ctx context.Context) (BrokerAccountInfo, error) {
	return b.AccountInfoForCurrency(ctx, "USD")
}

// AccountInfoForCurrency queries Longbridge cash balance in the given currency ("USD" or "HKD") plus positions.
func (b *LongbridgeBroker) AccountInfoForCurrency(ctx context.Context, currency string) (BrokerAccountInfo, error) {
	currency = strings.ToUpper(strings.TrimSpace(currency))
	if currency == "" {
		currency = "USD"
	}
	tctx, err := b.ensureClient()
	if err != nil {
		return BrokerAccountInfo{Currency: currency, LastError: err.Error()}, err
	}

	bals, err := tctx.AccountBalance(ctx, &lbtrade.GetAccountBalance{Currency: lbtrade.Currency(currency)})
	if err != nil {
		b.Close()
		return BrokerAccountInfo{Currency: currency, LastError: err.Error()}, fmt.Errorf("查询长桥账户资金失败: %w", err)
	}

	info := BrokerAccountInfo{
		Connected: true,
		Currency:  currency,
		Positions: make(map[string]decimal.Decimal),
		UpdatedAt: time.Now(),
	}
	for _, bal := range bals {
		if bal == nil {
			continue
		}
		if bal.NetAssets != nil && bal.NetAssets.IsPositive() {
			info.NetAssets = *bal.NetAssets
		}
		for _, ci := range bal.CashInfos {
			if ci == nil {
				continue
			}
			if strings.EqualFold(ci.Currency, currency) && ci.AvailableCash != nil {
				info.AvailableCash = *ci.AvailableCash
			}
		}
		if !info.AvailableCash.IsPositive() && bal.TotalCash != nil {
			info.AvailableCash = *bal.TotalCash
		}
	}

	if posChs, pErr := tctx.StockPositions(ctx, nil); pErr == nil {
		for _, ch := range posChs {
			if ch == nil {
				continue
			}
			if info.Channel == "" && ch.AccountChannel != "" {
				info.Channel = ch.AccountChannel
			}
			for _, p := range ch.Positions {
				if p == nil || p.Symbol == "" {
					continue
				}
				canon := FromLongbridgeSymbol(p.Symbol)
				if avail, err := decimal.NewFromString(strings.TrimSpace(p.AvailableQuantity)); err == nil && avail.IsPositive() {
					info.Positions[canon] = info.Positions[canon].Add(avail)
				}
			}
		}
	}
	return info, nil
}

// SubmitMarketableLimit submits a protective Limit Order (RTH_ONLY, Day) to Longbridge and polls briefly
// until filled (cancelling unfilled remainders cleanly so the local budget ledger stays exact).
func (b *LongbridgeBroker) SubmitMarketableLimit(ctx context.Context, req BrokerOrderRequest) (BrokerOrderResult, error) {
	if req.Quantity == 0 {
		return BrokerOrderResult{}, fmt.Errorf("长桥委托股数必须 >= 1")
	}
	if !req.LimitPrice.IsPositive() {
		return BrokerOrderResult{}, fmt.Errorf("长桥委托限价无效")
	}
	tctx, err := b.ensureClient()
	if err != nil {
		return BrokerOrderResult{}, err
	}

	side := lbtrade.OrderSideBuy
	isBuy := true
	if strings.EqualFold(req.Side, "SELL") {
		side = lbtrade.OrderSideSell
		isBuy = false
	}
	remark := req.Remark
	if len([]rune(remark)) > 60 {
		remark = string([]rune(remark)[:60])
	}

	_, mkt := market.NormalizeSymbol(req.Symbol)
	orderType := lbtrade.OrderTypeLO
	outsideRTH := lbtrade.OutsideRTHOnly
	submitPrice := req.LimitPrice.Round(2)
	if mkt == market.MarketHK {
		// HKEX regular session uses Enhanced Limit Order (ELO) and strict HKEX tick spread table;
		// OutsideRTH applies to US equities only and must be omitted for HKEX.
		orderType = lbtrade.OrderTypeELO
		outsideRTH = ""
		submitPrice = roundHKTick(req.LimitPrice, isBuy)
	}

	orderID, err := tctx.SubmitOrder(ctx, &lbtrade.SubmitOrder{
		Symbol:            ToLongbridgeSymbol(req.Symbol),
		OrderType:         orderType,
		Side:              side,
		SubmittedQuantity: req.Quantity,
		SubmittedPrice:    submitPrice,
		TimeInForce:       lbtrade.TimeTypeDay,
		OutsideRTH:        outsideRTH,
		Remark:            remark,
	})
	if err != nil {
		return BrokerOrderResult{}, fmt.Errorf("长桥提交委托失败: %w", err)
	}

	// Poll up to 8 seconds for marketable limit fill confirmation
	deadline := time.Now().Add(8 * time.Second)
	var lastStatus lbtrade.OrderStatus
	var execQty int64
	var execPrice decimal.Decimal
	var feeUSD decimal.Decimal
	var msg string

	for {
		status, eq, ep, fee, m, qErr := b.queryOrderState(ctx, tctx, orderID)
		if qErr == nil {
			lastStatus = status
			execQty = eq
			execPrice = ep
			feeUSD = fee
			msg = m
			if status == lbtrade.OrderFilledStatus {
				if !execPrice.IsPositive() {
					execPrice = req.LimitPrice
				}
				return BrokerOrderResult{
					OrderID:       orderID,
					Status:        "filled",
					ExecutedQty:   uint64(max(execQty, 0)),
					ExecutedPrice: execPrice,
					FeeUSD:        feeUSD,
					Message:       msg,
				}, nil
			}
			if status == lbtrade.OrderRejectedStatus || status == lbtrade.OrderCanceledStatus || status == lbtrade.OrderExpiredStatus {
				if execQty > 0 {
					if !execPrice.IsPositive() {
						execPrice = req.LimitPrice
					}
					return BrokerOrderResult{
						OrderID:       orderID,
						Status:        "partial",
						ExecutedQty:   uint64(execQty),
						ExecutedPrice: execPrice,
						FeeUSD:        feeUSD,
						Message:       msg,
					}, nil
				}
				return BrokerOrderResult{OrderID: orderID, Status: "rejected", Message: msg},
					fmt.Errorf("长桥委托 %s 未成交 (%s: %s)", orderID, status, msg)
			}
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(400 * time.Millisecond):
		}
	}

	// Still open after timeout: cancel cleanly so the budget envelope never drifts from broker state
	cancelCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = tctx.CancelOrder(cancelCtx, orderID)
	time.Sleep(300 * time.Millisecond)
	status, eq, ep, fee, m, qErr := b.queryOrderState(cancelCtx, tctx, orderID)
	cancel()
	if qErr == nil {
		lastStatus = status
		execQty = eq
		execPrice = ep
		feeUSD = fee
		msg = m
	}
	if execQty > 0 {
		if !execPrice.IsPositive() {
			execPrice = req.LimitPrice
		}
		return BrokerOrderResult{
			OrderID:       orderID,
			Status:        "partial",
			ExecutedQty:   uint64(execQty),
			ExecutedPrice: execPrice,
			FeeUSD:        feeUSD,
			Message:       msg,
		}, nil
	}
	return BrokerOrderResult{OrderID: orderID, Status: "cancelled", Message: msg},
		fmt.Errorf("长桥限价单 %s 6秒内未成交已自动撤单（状态 %s）", orderID, lastStatus)
}

func (b *LongbridgeBroker) queryOrderState(
	ctx context.Context,
	tctx *lbtrade.TradeContext,
	orderID string,
) (lbtrade.OrderStatus, int64, decimal.Decimal, decimal.Decimal, string, error) {
	if od, err := tctx.OrderDetail(ctx, orderID); err == nil {
		ep := decimal.Zero
		if od.ExecutedPrice != nil {
			ep = *od.ExecutedPrice
		}
		fee := decimal.Zero
		if od.ChargeDetail != nil && od.ChargeDetail.TotalAmount.IsPositive() {
			fee = od.ChargeDetail.TotalAmount
		}
		return od.Status, od.ExecutedQuantity, ep, fee, od.Msg, nil
	}
	// Fallback for US region accounts where OrderDetail returns RegionRestrictedError
	orders, err := tctx.TodayOrders(ctx, &lbtrade.GetTodayOrders{})
	if err != nil {
		return "", 0, decimal.Zero, decimal.Zero, "", err
	}
	for _, o := range orders {
		if o != nil && o.OrderId == orderID {
			ep := decimal.Zero
			if o.ExecutedPrice != nil {
				ep = *o.ExecutedPrice
			}
			eq, _ := decimal.NewFromString(o.ExecutedQuantity)
			return o.Status, eq.IntPart(), ep, decimal.Zero, o.Msg, nil
		}
	}
	return "", 0, decimal.Zero, decimal.Zero, "", fmt.Errorf("未查询到订单 %s", orderID)
}

// executeBrokerOrder enforces all microstructure risk guards + the strict LiveMaxBudgetUSD
// capital cap, routes a whole-share marketable limit order to Longbridge, and commits the
// exact broker fill into the isolated us_ai_longbridge SQLite ledger.
func (e *Engine) executeBrokerOrder(ctx context.Context, req FillRequest, mcfg MatchConfig, budgetCapUSD decimal.Decimal) (storage.LiveTrade, error) {
	if e.broker == nil {
		return storage.LiveTrade{}, fmt.Errorf("长桥交易执行器未初始化")
	}
	now := req.Now
	if now.IsZero() {
		now = e.now()
	}
	side := strings.ToUpper(strings.TrimSpace(req.Side))
	if side != "BUY" && side != "SELL" {
		return storage.LiveTrade{}, fmt.Errorf("不支持的交易方向: %s", req.Side)
	}
	canon, mkt := market.NormalizeSymbol(req.Symbol)
	if canon == "" || (mkt != market.MarketUS && mkt != market.MarketHK) {
		return storage.LiveTrade{}, fmt.Errorf("长桥执行仅支持美股或港股标的: %s", req.Symbol)
	}
	isHK := mkt == market.MarketHK
	currSym := "$"
	currency := "USD"
	accName := storage.BrokerLiveAccountName
	if isHK {
		currSym = "HK$"
		currency = "HKD"
		accName = storage.BrokerHKLiveAccountName
	}
	lotSize := int64(1)
	if isHK {
		lotSize = e.lotSizeFor(ctx, canon)
		if lotSize < 1 {
			lotSize = 100
		}
	}
	if side == "BUY" && len(req.AllowedPool) > 0 && !req.AllowedPool[canon] {
		return storage.LiveTrade{}, fmt.Errorf("标的 %s 不在观察池内，拒绝买入", market.DisplayCode(canon))
	}
	if req.Quote.IsStale(now, mcfg.MaxStaleAge) {
		return storage.LiveTrade{}, fmt.Errorf("标的 %s 行情已过期或无有效报价（阈值 %v），跳过下单", market.DisplayCode(canon), mcfg.MaxStaleAge)
	}
	// Microstructure checks: crossed book & wide spread
	if req.Quote.Bid1.IsPositive() && req.Quote.Ask1.IsPositive() {
		if req.Quote.Bid1.GreaterThan(req.Quote.Ask1) {
			return storage.LiveTrade{}, fmt.Errorf("标的 %s 盘口倒挂（Bid1 %s%s > Ask1 %s%s），跳过下单",
				market.DisplayCode(canon), currSym, req.Quote.Bid1.StringFixed(3), currSym, req.Quote.Ask1.StringFixed(3))
		}
		if mcfg.MaxSpreadPct.IsPositive() {
			mid := req.Quote.Bid1.Add(req.Quote.Ask1).Div(decimal.NewFromInt(2))
			if mid.IsPositive() {
				spreadPct := req.Quote.Ask1.Sub(req.Quote.Bid1).Div(mid).Mul(decimal.NewFromInt(100))
				if spreadPct.GreaterThan(mcfg.MaxSpreadPct) {
					return storage.LiveTrade{}, fmt.Errorf("标的 %s 买卖价差过大（%.2f%% > 上限 %s%%），跳过下单",
						market.DisplayCode(canon), spreadPct.InexactFloat64(), mcfg.MaxSpreadPct.StringFixed(2))
				}
			}
		}
	}

	acc, err := e.db.GetLiveAccountByName(accName)
	if err != nil {
		return storage.LiveTrade{}, fmt.Errorf("读取长桥限额账本失败: %w", err)
	}
	accCash, _ := decimal.NewFromString(acc.Cash)

	// Fetch real broker balance (USD or HKD) & available positions before touching SubmitOrder
	infoCtx, infoCancel := context.WithTimeout(ctx, 8*time.Second)
	var brokerInfo BrokerAccountInfo
	if mcb, ok := e.broker.(MultiCurrencyBroker); ok {
		brokerInfo, err = mcb.AccountInfoForCurrency(infoCtx, currency)
	} else {
		brokerInfo, err = e.broker.AccountInfo(infoCtx)
	}
	infoCancel()
	if err != nil {
		return storage.LiveTrade{}, err
	}
	mktKey := config.LiveMarketUS
	if isHK {
		mktKey = config.LiveMarketHK
	}
	e.mu.Lock()
	if e.brokerInfoByMkt == nil {
		e.brokerInfoByMkt = make(map[string]BrokerAccountInfo)
	}
	e.brokerInfoByMkt[mktKey] = brokerInfo
	e.mu.Unlock()

	// Use at least 20 bps marketable limit buffer for Longbridge so delayed paper quotes
	// do not repeatedly miss the live orderbook by 1 tick and auto-cancel.
	effSlipBps := mcfg.SlippageBps
	minBrokerBps := decimal.NewFromInt(20)
	if effSlipBps.LessThan(minBrokerBps) {
		effSlipBps = minBrokerBps
	}
	bpsFactor := effSlipBps.Div(decimal.NewFromInt(10000))
	one := decimal.NewFromInt(1)
	hundred := decimal.NewFromInt(100)

	switch side {
	case "BUY":
		if mcfg.MaxDailyDrawdownPct.IsPositive() && decimal.NewFromFloat(req.DailyDrawdownPct).GreaterThanOrEqual(mcfg.MaxDailyDrawdownPct) {
			return storage.LiveTrade{}, fmt.Errorf("触发日内回撤熔断（当前 %.2f%% >= %s%%），暂停长桥新开仓",
				req.DailyDrawdownPct, mcfg.MaxDailyDrawdownPct.StringFixed(1))
		}

		refPrice := req.Quote.Last
		if req.Quote.Ask1.IsPositive() {
			refPrice = req.Quote.Ask1
		}
		if !refPrice.IsPositive() {
			return storage.LiveTrade{}, fmt.Errorf("无效的买入参考价")
		}
		if req.SignalPrice.IsPositive() && mcfg.MaxPriceDriftPct.IsPositive() {
			adversePct := refPrice.Sub(req.SignalPrice).Div(req.SignalPrice).Mul(hundred)
			if adversePct.GreaterThan(mcfg.MaxPriceDriftPct) {
				return storage.LiveTrade{}, fmt.Errorf("触发追高保护：%s 决策期间涨幅 %.2f%% 超过上限 %s%%",
					market.DisplayCode(canon), adversePct.InexactFloat64(), mcfg.MaxPriceDriftPct.StringFixed(2))
			}
		}
		rawLimit := refPrice.Mul(one.Add(bpsFactor))
		limitPrice := rawLimit.Round(2)
		if isHK {
			limitPrice = roundHKTick(rawLimit, true)
		}
		if !limitPrice.IsPositive() {
			limitPrice = refPrice.Round(2)
		}

		// IRONCLAD BUDGET CAP CHECK:
		// Even if Longbridge holds $2,000 or HK$1,000,000, CortexGo strictly caps total deployed
		// capital at <= budgetCapUSD, AND never exceeds accCash or broker available cash.
		allPos, _ := e.db.ListLivePositions(acc.ID)
		deployedCost := decimal.Zero
		for _, p := range allPos {
			sh, _ := decimal.NewFromString(p.Shares)
			avg, _ := decimal.NewFromString(p.AvgCost)
			deployedCost = deployedCost.Add(sh.Mul(avg))
		}
		budgetRemaining := budgetCapUSD.Sub(deployedCost)
		if budgetRemaining.IsNegative() {
			budgetRemaining = decimal.Zero
		}
		allowedCash := accCash
		if budgetRemaining.LessThan(allowedCash) {
			allowedCash = budgetRemaining
		}
		if brokerInfo.AvailableCash.LessThan(allowedCash) {
			allowedCash = brokerInfo.AvailableCash
		}

		if req.NotionalUSD.GreaterThan(allowedCash.Add(decimal.NewFromFloat(0.01))) {
			return storage.LiveTrade{}, fmt.Errorf("触发长桥交易上限风控：总上限 %s%s（已用 %s%s，剩余可用 %s%s），请求 %s%s 超限",
				currSym, budgetCapUSD.StringFixed(2), currSym, deployedCost.StringFixed(2),
				currSym, allowedCash.StringFixed(2), currSym, req.NotionalUSD.StringFixed(2))
		}
		if mcfg.MinNotionalUSD.IsPositive() && req.NotionalUSD.LessThan(mcfg.MinNotionalUSD) {
			return storage.LiveTrade{}, fmt.Errorf("触发最小下单额风控：请求金额 %s%s 低于最小门槛 %s%s（防止固定平台费侵蚀收益）",
				currSym, req.NotionalUSD.StringFixed(2), currSym, mcfg.MinNotionalUSD.StringFixed(0))
		}

		// Compute strict board-lot shares (US: lotSize=1; HK: exact multiple of HKEX LotSize).
		// Size integer shares against actual refPrice (ask1/last), NOT the +20bps protective
		// limit buffer, so an AI request for 3 shares ($132) isn't silently truncated to 2 shares
		// ($87) which would spike fixed platform-fee drag by 50%.
		estFeeInit := EstimateOrderFee(canon, req.NotionalUSD, true, mcfg.FeeRate)
		maxNetNotional := allowedCash.Sub(estFeeInit)
		if maxNetNotional.IsNegative() {
			maxNetNotional = decimal.Zero
		}
		targetNotional := req.NotionalUSD
		if targetNotional.GreaterThan(maxNetNotional) {
			targetNotional = maxNetNotional
		}
		lotDec := decimal.NewFromInt(lotSize)
		oneLotRefCost := refPrice.Mul(lotDec)
		lots := targetNotional.Div(oneLotRefCost).Floor().IntPart()
		if lots <= 0 {
			if isHK {
				return storage.LiveTrade{}, fmt.Errorf("港股整手下单需至少 1 手：%s 每手 %d 股约 %s%s > 本次可用限额 %s%s",
					market.DisplayCode(canon), lotSize, currSym, oneLotRefCost.StringFixed(2), currSym, targetNotional.StringFixed(2))
			}
			return storage.LiveTrade{}, fmt.Errorf("长桥整股下单需至少 1 股：%s 参考价 %s%s > 本次可用限额 %s%s（请选低单价标的或调高交易上限）",
				market.DisplayCode(canon), currSym, refPrice.StringFixed(2), currSym, targetNotional.StringFixed(2))
		}
		qty := uint64(lots * lotSize)

		// Re-check exact integer order cost + realistic fee against budget cap & single-position concentration
		estNotional := decimal.NewFromInt(int64(qty)).Mul(limitPrice)
		estTotalCost := estNotional.Add(EstimateOrderFee(canon, estNotional, true, mcfg.FeeRate))
		for lots > 1 && estTotalCost.GreaterThan(allowedCash) {
			lots--
			qty = uint64(lots * lotSize)
			estNotional = decimal.NewFromInt(int64(qty)).Mul(limitPrice)
			estTotalCost = estNotional.Add(EstimateOrderFee(canon, estNotional, true, mcfg.FeeRate))
		}
		if estTotalCost.GreaterThan(allowedCash) {
			return storage.LiveTrade{}, fmt.Errorf("触发长桥交易上限风控：买入 %d 股 %s 需 %s%s（含预估费用）超过剩余限额 %s%s",
				qty, market.DisplayCode(canon), currSym, estTotalCost.StringFixed(2), currSym, allowedCash.StringFixed(2))
		}
		if mcfg.MinNotionalUSD.IsPositive() && estNotional.LessThan(mcfg.MinNotionalUSD) {
			return storage.LiveTrade{}, fmt.Errorf("触发最小下单额风控：整手实际成交额 %s%s 低于最小门槛 %s%s（避免小单被固定平台费侵蚀）",
				currSym, estNotional.StringFixed(2), currSym, mcfg.MinNotionalUSD.StringFixed(0))
		}
		// Hard code-level transaction cost wall: block inefficient small integer orders where
		// round-trip fees + slippage exceed 2.0% (enforced whenever budget pool >= 200).
		if budgetCapUSD.GreaterThanOrEqual(decimal.NewFromInt(200)) {
			actualRefNotional := decimal.NewFromInt(int64(qty)).Mul(refPrice)
			rtCostPct := EstimateRoundTripCostPct(canon, actualRefNotional, true, mcfg.SlippageBps, mcfg.FeeRate)
			if rtCostPct > defaultMaxRoundTripCostPct {
				return storage.LiveTrade{}, fmt.Errorf("触发交易成本风控：买入 %d 股 %s 成交额 %s%s 的往返成本高达 %.2f%%（硬上限 %.2f%%），拒绝为平台费打工",
					qty, market.DisplayCode(canon), currSym, actualRefNotional.StringFixed(2), rtCostPct, defaultMaxRoundTripCostPct)
			}
		}

		pos, exists, err := e.db.GetLivePosition(acc.ID, canon)
		if err != nil {
			return storage.LiveTrade{}, err
		}
		var oldShares, oldAvgCost decimal.Decimal
		if exists {
			oldShares, _ = decimal.NewFromString(pos.Shares)
			oldAvgCost, _ = decimal.NewFromString(pos.AvgCost)
		}
		projectedShares := oldShares.Add(decimal.NewFromInt(int64(qty)))
		if req.TotalEquity.IsPositive() && mcfg.MaxPositionPct.IsPositive() {
			projectedVal := projectedShares.Mul(limitPrice)
			limitVal := req.TotalEquity.Mul(mcfg.MaxPositionPct).Div(hundred)
			if projectedVal.GreaterThan(limitVal.Add(decimal.NewFromFloat(0.05))) {
				return storage.LiveTrade{}, fmt.Errorf("触发单票仓位风控：%s 买入 %d 股后市值 %s%s 将超过上限 %s%% (%s%s)",
					market.DisplayCode(canon), qty, currSym, projectedVal.StringFixed(2), mcfg.MaxPositionPct.StringFixed(0), currSym, limitVal.StringFixed(2))
			}
		}

		// Route real whole-lot marketable limit order to Longbridge!
		ordCtx, ordCancel := context.WithTimeout(ctx, 15*time.Second)
		res, err := e.broker.SubmitMarketableLimit(ordCtx, BrokerOrderRequest{
			Symbol:     canon,
			Side:       "BUY",
			Quantity:   qty,
			LimitPrice: limitPrice,
			Remark:     fmt.Sprintf("CortexGo dec#%d cap%s%.0f", req.DecisionID, currency, budgetCapUSD.InexactFloat64()),
		})
		ordCancel()
		if err != nil || res.ExecutedQty == 0 {
			if err == nil {
				err = fmt.Errorf("长桥委托 %s 未成交 (%s)", res.OrderID, res.Message)
			}
			return storage.LiveTrade{}, err
		}

		filledShares := decimal.NewFromInt(int64(res.ExecutedQty))
		fillPrice := res.ExecutedPrice.Round(6)
		actualNotional := filledShares.Mul(fillPrice).Round(6)
		fee := res.FeeUSD
		if !fee.IsPositive() {
			fee = EstimateOrderFee(canon, actualNotional, true, mcfg.FeeRate)
		}
		totalCost := actualNotional.Add(fee)
		newShares := oldShares.Add(filledShares).Round(6)
		newAvgCost := oldShares.Mul(oldAvgCost).Add(totalCost).Div(newShares).Round(6)
		newCash := accCash.Sub(totalCost).Round(6)
		if newCash.IsNegative() {
			newCash = decimal.Zero
		}
		slipFloat, _ := mcfg.SlippageBps.Float64()

		return e.db.ExecuteLiveFillTx(storage.LiveFillTxInput{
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
				Shares:      filledShares.StringFixed(6),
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
		pos, exists, err := e.db.GetLivePosition(acc.ID, canon)
		if err != nil {
			return storage.LiveTrade{}, err
		}
		if !exists {
			return storage.LiveTrade{}, fmt.Errorf("长桥托管账本当前未持有 %s，无法卖出", market.DisplayCode(canon))
		}
		oldShares, _ := decimal.NewFromString(pos.Shares)
		oldAvgCost, _ := decimal.NewFromString(pos.AvgCost)
		managedInt := uint64(max(oldShares.Floor().IntPart(), 0))
		if managedInt == 0 {
			return storage.LiveTrade{}, fmt.Errorf("持仓 %s 整股数量为 0，无法通过长桥卖出", market.DisplayCode(canon))
		}

		// Never sell more shares than Longbridge actually holds available (never short or touch user's other shares)
		brokerAvail := uint64(max(brokerInfo.Positions[canon].Floor().IntPart(), 0))
		maxSellQty := managedInt
		if brokerAvail < maxSellQty {
			maxSellQty = brokerAvail
		}
		if maxSellQty == 0 {
			return storage.LiveTrade{}, fmt.Errorf("长桥账户 %s 当前可用股数为 0，无法卖出", market.DisplayCode(canon))
		}

		refPrice := req.Quote.Last
		if req.Quote.Bid1.IsPositive() {
			refPrice = req.Quote.Bid1
		}
		if !refPrice.IsPositive() {
			return storage.LiveTrade{}, fmt.Errorf("无效的卖出参考价")
		}
		if req.SignalPrice.IsPositive() && mcfg.MaxPriceDriftPct.IsPositive() {
			adversePct := req.SignalPrice.Sub(refPrice).Div(req.SignalPrice).Mul(hundred)
			if adversePct.GreaterThan(mcfg.MaxPriceDriftPct) {
				return storage.LiveTrade{}, fmt.Errorf("触发闪崩保护：%s 决策期间跌幅 %.2f%% 超过上限 %s%%",
					market.DisplayCode(canon), adversePct.InexactFloat64(), mcfg.MaxPriceDriftPct.StringFixed(2))
			}
		}
		rawLimit := refPrice.Mul(one.Sub(bpsFactor))
		limitPrice := rawLimit.Round(2)
		if isHK {
			limitPrice = roundHKTick(rawLimit, false)
		}
		if !limitPrice.IsPositive() {
			limitPrice = refPrice.Round(2)
		}

		var wantQty uint64
		if isHK && lotSize > 1 {
			oneLotVal := limitPrice.Mul(decimal.NewFromInt(lotSize))
			wantLots := max(req.NotionalUSD.Div(oneLotVal).Round(0).IntPart(), 1)
			wantQty = uint64(wantLots * lotSize)
			maxLots := maxSellQty / uint64(lotSize)
			if maxLots > 0 && wantQty > maxLots*uint64(lotSize) {
				wantQty = maxLots * uint64(lotSize)
			} else if wantQty > maxSellQty {
				wantQty = maxSellQty
			}
		} else {
			wantQty = uint64(max(req.NotionalUSD.Div(limitPrice).Round(0).IntPart(), 1))
			if wantQty > maxSellQty {
				wantQty = maxSellQty
			}
		}

		ordCtx, ordCancel := context.WithTimeout(ctx, 15*time.Second)
		res, err := e.broker.SubmitMarketableLimit(ordCtx, BrokerOrderRequest{
			Symbol:     canon,
			Side:       "SELL",
			Quantity:   wantQty,
			LimitPrice: limitPrice,
			Remark:     fmt.Sprintf("CortexGo sell dec#%d", req.DecisionID),
		})
		ordCancel()
		if err != nil || res.ExecutedQty == 0 {
			if err == nil {
				err = fmt.Errorf("长桥卖单 %s 未成交 (%s)", res.OrderID, res.Message)
			}
			return storage.LiveTrade{}, err
		}

		filledShares := decimal.NewFromInt(int64(res.ExecutedQty))
		fillPrice := res.ExecutedPrice.Round(6)
		actualNotional := filledShares.Mul(fillPrice).Round(6)
		fee := res.FeeUSD
		if !fee.IsPositive() {
			fee = EstimateOrderFee(canon, actualNotional, true, mcfg.FeeRate)
		}
		proceeds := actualNotional.Sub(fee).Round(6)
		realizedPnL := proceeds.Sub(oldAvgCost.Mul(filledShares)).Round(6)
		remShares := oldShares.Sub(filledShares).Round(6)
		if remShares.IsNegative() {
			remShares = decimal.Zero
		}
		newCash := accCash.Add(proceeds).Round(6)
		slipFloat, _ := mcfg.SlippageBps.Float64()

		return e.db.ExecuteLiveFillTx(storage.LiveFillTxInput{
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
				Shares:      filledShares.StringFixed(6),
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

// roundHKTick rounds a price to the current HKEX Part A spread table tick size
// (including the Aug 2025 Phase 1 spread reduction: HK$10-20 = 0.01, HK$20-50 = 0.02),
// rounding up for marketable BUY limit orders and down for marketable SELL limit orders.
func roundHKTick(price decimal.Decimal, roundUp bool) decimal.Decimal {
	if !price.IsPositive() {
		return price
	}
	f, _ := price.Float64()
	var tick float64
	switch {
	case f < 0.25:
		tick = 0.001
	case f < 0.50:
		tick = 0.005
	case f < 20.0:
		tick = 0.01
	case f < 50.0:
		tick = 0.02
	case f < 100.0:
		tick = 0.05
	case f < 200.0:
		tick = 0.10
	case f < 500.0:
		tick = 0.20
	case f < 1000.0:
		tick = 0.50
	case f < 2000.0:
		tick = 1.0
	case f < 5000.0:
		tick = 2.0
	default:
		tick = 5.0
	}
	t := decimal.NewFromFloat(tick)
	q := price.Div(t)
	if roundUp {
		q = q.Ceil()
	} else {
		q = q.Floor()
	}
	res := q.Mul(t).Round(3)
	if !res.IsPositive() {
		return t
	}
	return res
}
