package livetrade

import (
	"context"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/dyike/CortexGo/internal/market"
)

// QuoteSnapshot holds the latest real-time quote and top-of-book depth for a symbol.
type QuoteSnapshot struct {
	Symbol       string          `json:"symbol"`
	Last         decimal.Decimal `json:"last"`
	PrevClose    decimal.Decimal `json:"prev_close"`
	Open         decimal.Decimal `json:"open"`
	High         decimal.Decimal `json:"high"`
	Low          decimal.Decimal `json:"low"`
	Bid1         decimal.Decimal `json:"bid1"`
	Ask1         decimal.Decimal `json:"ask1"`
	Volume       int64           `json:"volume"`
	Turnover     decimal.Decimal `json:"turnover"`
	TradeSession string          `json:"trade_session"`
	QuoteTime    time.Time       `json:"quote_time"`
	ReceivedAt   time.Time       `json:"received_at"`
}

// ChangePct returns the percentage change from PrevClose.
func (q QuoteSnapshot) ChangePct() float64 {
	if !q.PrevClose.IsPositive() || !q.Last.IsPositive() {
		return 0
	}
	diff := q.Last.Sub(q.PrevClose)
	pct, _ := diff.Div(q.PrevClose).Mul(decimal.NewFromInt(100)).Float64()
	return pct
}

// IsStale reports whether this quote is missing, invalid, or older than maxAge.
func (q QuoteSnapshot) IsStale(now time.Time, maxAge time.Duration) bool {
	if !q.Last.IsPositive() || q.ReceivedAt.IsZero() {
		return true
	}
	if maxAge <= 0 {
		return false
	}
	return now.Sub(q.ReceivedAt) > maxAge
}

// FeedStatus describes the current state of the real-time market data connection.
type FeedStatus struct {
	Provider      string    `json:"provider"`
	Connected     bool      `json:"connected"`
	LastMessageAt time.Time `json:"last_message_at"`
	LastError     string    `json:"last_error"`
	Subscribed    int       `json:"subscribed"`
}

// MarketFeed abstracts real-time quotes, top-of-book depth, and historical K-line backfill.
type MarketFeed interface {
	Start(ctx context.Context, symbols []string) error
	UpdateSymbols(ctx context.Context, symbols []string) error
	Stop()
	Snapshot(symbol string) (QuoteSnapshot, bool)
	AllSnapshots() map[string]QuoteSnapshot
	Candlesticks(ctx context.Context, symbol string, period market.Period, count int) ([]market.KLineBar, error)
	Status() FeedStatus
	OnUpdate(fn func(QuoteSnapshot))
}

// ToLongbridgeSymbol maps a canonical CortexGo symbol ("usNVDA", "hk00700")
// to Longbridge OpenAPI format ("NVDA.US", "700.HK").
func ToLongbridgeSymbol(canonical string) string {
	canon, _ := market.NormalizeSymbol(canonical)
	lower := strings.ToLower(canon)
	switch {
	case strings.HasPrefix(lower, "us"):
		return strings.ToUpper(canon[2:]) + ".US"
	case strings.HasPrefix(lower, "hk"):
		code := strings.TrimLeft(strings.ToUpper(canon[2:]), "0")
		if code == "" {
			code = "0"
		}
		return code + ".HK"
	case strings.HasPrefix(lower, "sh"):
		return canon[2:] + ".SH"
	case strings.HasPrefix(lower, "sz"):
		return canon[2:] + ".SZ"
	default:
		return strings.ToUpper(canonical)
	}
}

// FromLongbridgeSymbol maps a Longbridge symbol ("NVDA.US", "700.HK") back to canonical form ("usNVDA", "hk00700").
func FromLongbridgeSymbol(lbSym string) string {
	canon, _ := market.NormalizeSymbol(lbSym)
	return canon
}
