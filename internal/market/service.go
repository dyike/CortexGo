package market

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"
)

type cacheEntry struct {
	value   any
	expires time.Time
}

// Service provides cached, fault-tolerant free market data across CN/HK/US/ETF.
type Service struct {
	client *http.Client
	mu     sync.RWMutex
	cache  map[string]cacheEntry
}

// NewService constructs a market data Service.
func NewService() *Service {
	return &Service{
		client: &http.Client{
			Timeout: 10 * time.Second,
		},
		cache: make(map[string]cacheEntry),
	}
}

func (s *Service) getCache(key string) (any, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	entry, ok := s.cache[key]
	if !ok || time.Now().After(entry.expires) {
		return nil, false
	}
	return entry.value, true
}

func (s *Service) setCache(key string, val any, ttl time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cache[key] = cacheEntry{value: val, expires: time.Now().Add(ttl)}
}

// Quotes fetches batch real-time quotes via Tencent.
func (s *Service) Quotes(ctx context.Context, symbols []string) (map[string]Quote, error) {
	return FetchTencentQuotes(ctx, s.client, symbols)
}

// Indices fetches major market indices for the global status bar.
func (s *Service) Indices(ctx context.Context) ([]Quote, error) {
	syms := make([]string, len(DefaultIndices))
	for i, d := range DefaultIndices {
		syms[i] = d.Symbol
	}
	m, err := FetchTencentQuotes(ctx, s.client, syms)
	if err != nil {
		return nil, err
	}
	out := make([]Quote, 0, len(DefaultIndices))
	for _, d := range DefaultIndices {
		if q, ok := m[d.Symbol]; ok {
			q.Name = d.Name
			out = append(out, q)
		}
	}
	return out, nil
}

// Intraday returns minute-by-minute intraday points for the given symbol.
func (s *Service) Intraday(ctx context.Context, symbol string) ([]IntradayPoint, float64, error) {
	canon, _ := NormalizeSymbol(symbol)
	key := "intraday:" + canon
	if v, ok := s.getCache(key); ok {
		pair := v.(struct {
			pts  []IntradayPoint
			prev float64
		})
		return pair.pts, pair.prev, nil
	}
	pts, prev, err := FetchTencentIntraday(ctx, s.client, canon)
	if err != nil {
		return nil, 0, err
	}
	s.setCache(key, struct {
		pts  []IntradayPoint
		prev float64
	}{pts: pts, prev: prev}, 15*time.Second)
	return pts, prev, nil
}

// KLine returns historical OHLCV bars with automatic provider fallback.
func (s *Service) KLine(ctx context.Context, symbol string, period Period, adjust Adjust, count int) ([]KLineBar, error) {
	canon, _ := NormalizeSymbol(symbol)
	if count <= 0 {
		count = 240
	}
	key := fmt.Sprintf("kline:%s:%s:%s:%d", canon, period, adjust, count)
	if v, ok := s.getCache(key); ok {
		return v.([]KLineBar), nil
	}

	var (
		bars []KLineBar
		err  error
	)
	switch period {
	case PeriodDay, PeriodWeek, PeriodMonth:
		// Tencent is fast & unthrottled; fallback to EastMoney on failure
		bars, err = FetchTencentKLine(ctx, s.client, canon, period, adjust, count)
		if err != nil || len(bars) == 0 {
			bars, err = FetchEastMoneyKLine(ctx, s.client, canon, period, adjust, count)
		}
	default:
		// Minute periods: try Tencent mkline first for A-shares (fast & unthrottled), fallback to EastMoney
		bars, err = FetchTencentMinuteKLine(ctx, s.client, canon, period, count)
		if err != nil || len(bars) == 0 {
			bars, err = FetchEastMoneyKLine(ctx, s.client, canon, period, adjust, count)
		}
	}
	if err != nil {
		return nil, err
	}
	ttl := 60 * time.Second
	if period == Period5m || period == Period15m {
		ttl = 15 * time.Second
	}
	s.setCache(key, bars, ttl)
	return bars, nil
}

// Search queries stocks and ETFs by code, Chinese name, or pinyin initials.
func (s *Service) Search(ctx context.Context, query string) ([]SearchResult, error) {
	key := "search:" + query
	if v, ok := s.getCache(key); ok {
		return v.([]SearchResult), nil
	}
	res, err := SearchEastMoney(ctx, s.client, query, 15)
	if err != nil {
		return nil, err
	}
	s.setCache(key, res, 5*time.Minute)
	return res, nil
}
