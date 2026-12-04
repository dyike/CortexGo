package market

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestLiveKLines(t *testing.T) {
	if os.Getenv("CORTEX_LIVE_TEST") != "1" {
		t.Skip("set CORTEX_LIVE_TEST=1 to run live K-line verification")
	}
	svc := NewService()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	cases := []struct {
		sym    string
		period Period
	}{
		{"sh600519", PeriodDay},
		{"sh600519", Period5m},
		{"sh600519", Period60m},
		{"hk00700", PeriodDay},
		{"usAAPL", PeriodDay},
		{"usNVDA", PeriodDay},
		{"usBABA", PeriodDay},
	}
	for _, tc := range cases {
		bars, err := svc.KLine(ctx, tc.sym, tc.period, AdjustQFQ, 60)
		if err != nil {
			t.Errorf("KLine(%s, %s) failed: %v", tc.sym, tc.period, err)
			continue
		}
		if len(bars) < 5 {
			t.Errorf("KLine(%s, %s) returned too few bars: %d", tc.sym, tc.period, len(bars))
			continue
		}
		t.Logf("OK KLine(%s, %s): %d bars, last=%s close=%.2f", tc.sym, tc.period, len(bars), bars[len(bars)-1].Time, bars[len(bars)-1].Close)
	}
}

func TestEvaluateFundamentals(t *testing.T) {
	good := FundamentalCheck{
		Symbol:         "sh600519",
		Name:           "贵州茅台",
		PETTM:          22,
		ROE:            28,
		RevYoY:         16,
		NetProfitYoY:   21,
		DebtRatio:      20,
		TotalMarketCap: 20000,
	}
	EvaluateFundamentals(&good)
	if !good.Pass || good.Score < 90 {
		t.Fatalf("expected high score pass, got score=%d pass=%v", good.Score, good.Pass)
	}

	st := FundamentalCheck{
		Symbol:       "sz000001",
		Name:         "*ST测试",
		PETTM:        -15,
		ROE:          -10,
		NetProfitYoY: -60,
		DebtRatio:    85,
	}
	EvaluateFundamentals(&st)
	if st.Pass || !st.IsST || len(st.RiskFlags) < 3 {
		t.Fatalf("expected ST minefield fail, got %+v", st)
	}
}

func TestComputeBreadthTemperature(t *testing.T) {
	cold := MarketBreadth{UpCount: 500, DownCount: 4500, LimitUpCount: 10, LimitDownCount: 80, TotalAmount: 6000}
	ComputeBreadthTemperature(&cold)
	if cold.Temperature >= 25 || cold.Regime != "冰点" {
		t.Fatalf("expected 冰点, got temp=%d regime=%s", cold.Temperature, cold.Regime)
	}

	hot := MarketBreadth{UpCount: 4200, DownCount: 800, LimitUpCount: 110, LimitDownCount: 3, TotalAmount: 16000}
	ComputeBreadthTemperature(&hot)
	if hot.Temperature < 80 {
		t.Fatalf("expected hot temp >=80, got %d (%s)", hot.Temperature, hot.Regime)
	}
}
