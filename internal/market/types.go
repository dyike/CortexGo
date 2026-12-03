package market

import "time"

// Market represents a stock/ETF market.
const (
	MarketCN  = "CN"
	MarketHK  = "HK"
	MarketUS  = "US"
	MarketETF = "ETF"
)

// Period represents a K-line bar period.
type Period string

const (
	PeriodIntraday Period = "intraday"
	Period5m       Period = "5m"
	Period15m      Period = "15m"
	Period60m      Period = "60m"
	PeriodDay      Period = "day"
	PeriodWeek     Period = "week"
	PeriodMonth    Period = "month"
)

// Adjust represents K-line price adjustment mode.
type Adjust string

const (
	AdjustQFQ  Adjust = "qfq"  // 前复权
	AdjustHFQ  Adjust = "hfq"  // 后复权
	AdjustNone Adjust = "none" // 不复权
)

// Quote holds a real-time quote snapshot.
type Quote struct {
	Symbol    string
	Name      string
	Market    string
	Price     float64
	PrevClose float64
	Open      float64
	High      float64
	Low       float64
	Change    float64
	ChangePct float64
	Volume    float64 // shares / lots depending on market
	Amount    float64 // turnover in currency
	Turnover  float64 // turnover rate %
	PE        float64
	MarketCap float64 // total market cap (亿元)
	UpdatedAt time.Time
}

// KLineBar represents a single OHLCV bar.
type KLineBar struct {
	Time      string // "2026-11-28" or "2026-11-28 14:30"
	Open      float64
	High      float64
	Low       float64
	Close     float64
	Volume    float64
	Amount    float64
	ChangePct float64
}

// IntradayPoint represents one minute point in intraday chart.
type IntradayPoint struct {
	Time   string // "09:30"
	Price  float64
	Avg    float64
	Volume float64
}

// SearchResult is a stock/ETF search match.
type SearchResult struct {
	Symbol   string // canonical symbol e.g. sh600519, hk00700, usNVDA
	Code     string // raw code e.g. 600519, 00700, NVDA
	Name     string
	Market   string // CN, HK, US, ETF
	Exchange string // SH, SZ, BJ, HK, US
}

// IndexDef defines a major market index shown in the status bar.
type IndexDef struct {
	Symbol string
	Name   string
}

// DefaultIndices lists the indices shown in the global status bar.
var DefaultIndices = []IndexDef{
	{Symbol: "sh000001", Name: "上证"},
	{Symbol: "sz399001", Name: "深证"},
	{Symbol: "sz399006", Name: "创业板"},
	{Symbol: "hkHSI", Name: "恒生"},
	{Symbol: "usIXIC", Name: "纳指"},
}
