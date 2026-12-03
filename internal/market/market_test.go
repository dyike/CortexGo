package market

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestLiveMarketEndpoints(t *testing.T) {
	if os.Getenv("CORTEX_LIVE_TEST") != "1" {
		t.Skip("set CORTEX_LIVE_TEST=1 to run live network checks")
	}
	svc := NewService()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	news, err := svc.Telegraph(ctx, 5)
	if err != nil || len(news) == 0 {
		t.Errorf("Telegraph: count=%d err=%v", len(news), err)
	}
	ind, err := svc.SectorFlow(ctx, "industry")
	if err != nil || len(ind) == 0 {
		t.Errorf("SectorFlow(industry): count=%d err=%v", len(ind), err)
	}
	con, err := svc.SectorFlow(ctx, "concept")
	if err != nil || len(con) == 0 {
		t.Errorf("SectorFlow(concept): count=%d err=%v", len(con), err)
	}
	etf, err := svc.ETFRanking(ctx, 20)
	if err != nil || len(etf) == 0 {
		t.Errorf("ETFRanking: count=%d err=%v", len(etf), err)
	}
	fund, err := svc.FundEstimate(ctx, "110011")
	if err != nil || fund.Name == "" {
		t.Errorf("FundEstimate: fund=%+v err=%v", fund, err)
	}
	fut, err := svc.IndexFutures(ctx)
	if err != nil || len(fut) == 0 {
		t.Errorf("IndexFutures: count=%d err=%v", len(fut), err)
	}
	pol, err := svc.PolicyAndCalendar(ctx)
	if err != nil || len(pol) == 0 {
		t.Errorf("PolicyAndCalendar: count=%d err=%v", len(pol), err)
	}
	t.Logf("ALL LIVE OK: news=%d ind=%d con=%d etf=%d fund=%s fut=%d pol=%d",
		len(news), len(ind), len(con), len(etf), fund.Name, len(fut), len(pol))
}

func TestNormalizeSymbol(t *testing.T) {
	cases := []struct {
		in      string
		wantSym string
		wantMkt string
	}{
		{"600519", "sh600519", MarketCN},
		{"600519.SH", "sh600519", MarketCN},
		{"sh600519", "sh600519", MarketCN},
		{"300750", "sz300750", MarketCN},
		{"510300", "sh510300", MarketETF},
		{"159915.SZ", "sz159915", MarketETF},
		{"00700.HK", "hk00700", MarketHK},
		{"hk700", "hk00700", MarketHK},
		{"NVDA", "usNVDA", MarketUS},
		{"usAAPL", "usAAPL", MarketUS},
	}
	for _, tc := range cases {
		gotSym, gotMkt := NormalizeSymbol(tc.in)
		if gotSym != tc.wantSym || gotMkt != tc.wantMkt {
			t.Errorf("NormalizeSymbol(%q) = (%q, %q), want (%q, %q)", tc.in, gotSym, gotMkt, tc.wantSym, tc.wantMkt)
		}
	}
}

func TestDisplayCode(t *testing.T) {
	if got := DisplayCode("sh600519"); got != "600519.SH" {
		t.Fatalf("got %q", got)
	}
	if got := DisplayCode("hk00700"); got != "00700.HK" {
		t.Fatalf("got %q", got)
	}
	if got := DisplayCode("usNVDA"); got != "NVDA" {
		t.Fatalf("got %q", got)
	}
}
