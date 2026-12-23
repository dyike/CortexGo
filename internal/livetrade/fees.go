package livetrade

import (
	"strings"

	"github.com/shopspring/decimal"

	"github.com/dyike/CortexGo/internal/config"
	"github.com/dyike/CortexGo/internal/market"
)

var (
	hkPlatformFeeHKD  = decimal.NewFromInt(15)         // Longbridge HK fixed platform fee HK$15/order
	hkStampDutyRate   = decimal.NewFromFloat(0.001)    // HKEX stamp duty 0.10% per side (stocks only, rounded up to HK$1)
	hkExchangeFeeRate = decimal.NewFromFloat(0.0001085) // HKEX trading fee + SFC/AFRC levy + CCASS settlement
	hkMinSettlement   = decimal.NewFromInt(2)          // CCASS min HK$2/order

	usPlatformFeeUSD  = decimal.NewFromFloat(0.99)     // Longbridge US fixed platform fee $0.99/order
	usRegulatoryRate  = decimal.NewFromFloat(0.0001)   // Regulatory & clearing estimate
	usMinRegulatory   = decimal.NewFromFloat(0.01)

	hkMinOrderLongbridge = decimal.NewFromInt(8000) // Avoid HK$15 platform fee eating >0.4% on tiny HK orders
)

// isHKStampDutyExemptETF returns true for HKEX-listed ETFs / leveraged & inverse products
// (all HKEX ETFs are exempt from 0.10% HK stamp duty).
func isHKStampDutyExemptETF(canon string) bool {
	c := strings.ToLower(strings.TrimSpace(canon))
	if !strings.HasPrefix(c, "hk") {
		return false
	}
	code := strings.TrimLeft(strings.TrimPrefix(c, "hk"), "0")
	switch code {
	case "2800", "2828", "2833", "2840", "2822", "2823",
		"3032", "3033", "3067", "3088", "3110", "3188",
		"7200", "7226", "7300", "7500", "7552", "7568":
		return true
	}
	// HKEX ETFs & L&I products are predominantly in 2800-3199 and 7200-7599 ranges.
	if len(code) == 4 && (strings.HasPrefix(code, "28") || strings.HasPrefix(code, "30") || strings.HasPrefix(code, "31") ||
		strings.HasPrefix(code, "72") || strings.HasPrefix(code, "73") || strings.HasPrefix(code, "75")) {
		return true
	}
	return false
}

// EstimateOrderFee computes a realistic single-side transaction fee (in the symbol's native currency:
// HKD for HKEX, USD for US) when a broker paper account does not return live ChargeDetail fees.
func EstimateOrderFee(symbol string, notional decimal.Decimal, isLongbridge bool, fallbackRate decimal.Decimal) decimal.Decimal {
	if !notional.IsPositive() {
		return decimal.Zero
	}
	canon, mkt := market.NormalizeSymbol(symbol)
	if !isLongbridge {
		if fallbackRate.IsPositive() {
			return notional.Mul(fallbackRate).Round(6)
		}
		return decimal.Zero
	}

	if mkt == market.MarketHK {
		fee := hkPlatformFeeHKD
		if !isHKStampDutyExemptETF(canon) {
			stamp := notional.Mul(hkStampDutyRate).Ceil()
			if stamp.LessThan(decimal.NewFromInt(1)) {
				stamp = decimal.NewFromInt(1)
			}
			fee = fee.Add(stamp)
		}
		exch := notional.Mul(hkExchangeFeeRate).Round(2)
		if exch.LessThan(hkMinSettlement) {
			exch = hkMinSettlement
		}
		return fee.Add(exch).Round(6)
	}

	// US Longbridge fee schedule: $0.99 platform fee + regulatory estimate
	reg := notional.Mul(usRegulatoryRate).Round(4)
	if reg.LessThan(usMinRegulatory) {
		reg = usMinRegulatory
	}
	return usPlatformFeeUSD.Add(reg).Round(6)
}

// EstimateRoundTripCostPct returns the estimated all-in round-trip friction percentage
// (2x order fee + 2x slippage bps) for a trade of the given notional.
func EstimateRoundTripCostPct(symbol string, notional decimal.Decimal, isLongbridge bool, slippageBps, fallbackRate decimal.Decimal) float64 {
	if !notional.IsPositive() {
		return 0
	}
	oneWayFee := EstimateOrderFee(symbol, notional, isLongbridge, fallbackRate)
	feePct, _ := oneWayFee.Mul(decimal.NewFromInt(2)).Div(notional).Mul(decimal.NewFromInt(100)).Float64()
	slipPct, _ := slippageBps.Mul(decimal.NewFromInt(2)).Div(decimal.NewFromInt(100)).Float64()
	return finiteOrZero(feePct + slipPct)
}

// MinOrderNotional returns the minimum sensible order notional to prevent fixed platform fees
// from consuming excessive percentage of small orders.
func MinOrderNotional(mkt string, isLongbridge bool) decimal.Decimal {
	if isLongbridge && config.IsHKMarket(mkt) {
		return hkMinOrderLongbridge
	}
	return decimal.NewFromInt(1)
}
