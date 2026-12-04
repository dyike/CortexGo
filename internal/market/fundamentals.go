package market

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// FundamentalCheck holds core financial health & minefield-screening metrics for a stock.
type FundamentalCheck struct {
	Symbol          string
	Name            string
	Market          string
	Price           float64
	PETTM           float64
	PB              float64
	ROE             float64 // %
	RevYoY          float64 // 营收同比 %
	NetProfitYoY    float64 // 净利润同比 %
	GrossMargin     float64 // 毛利率 %
	DebtRatio       float64 // 资产负债率 %
	TotalMarketCap  float64 // 亿元
	IsST            bool
	RiskFlags       []string
	Highlights      []string
	Score           int  // 0..100
	Pass            bool // true if no severe minefield flags and score >= 50
}

// MarketBreadth summarizes A-share market-wide sentiment &赚钱效应.
type MarketBreadth struct {
	UpCount        int
	DownCount      int
	FlatCount      int
	LimitUpCount   int
	LimitDownCount int
	TotalAmount    float64 // 两市总成交额 (亿元)
	Temperature    int     // 0..100
	Regime         string  // 冰点 / 偏冷 / 温和 / 偏热 / 过热
	SuggestedCap   string  // 建议总仓位上限
	UpdatedAt      time.Time
}

// ActiveStock represents a liquid stock returned by dynamic market screening.
type ActiveStock struct {
	Symbol    string
	Name      string
	Price     float64
	ChangePct float64
	Amount    float64 // 亿元
	Turnover  float64
	PE        float64
}

// EvaluateFundamentals scores a FundamentalCheck and populates RiskFlags, Highlights, Score, and Pass.
func EvaluateFundamentals(f *FundamentalCheck) {
	f.RiskFlags = nil
	f.Highlights = nil
	score := 70
	severe := false

	upperName := strings.ToUpper(f.Name)
	if strings.Contains(upperName, "ST") || strings.Contains(upperName, "退") {
		f.IsST = true
		severe = true
		score -= 45
		f.RiskFlags = append(f.RiskFlags, "ST/退市风险警示标的，严禁重仓")
	}
	if f.PETTM < 0 {
		score -= 20
		f.RiskFlags = append(f.RiskFlags, fmt.Sprintf("TTM 亏损 (PE=%.1f)", f.PETTM))
	} else if f.PETTM > 100 {
		score -= 12
		f.RiskFlags = append(f.RiskFlags, fmt.Sprintf("估值偏高 (PE=%.1f)", f.PETTM))
	} else if f.PETTM > 0 && f.PETTM <= 25 {
		score += 8
		f.Highlights = append(f.Highlights, fmt.Sprintf("估值合理 (PE=%.1f)", f.PETTM))
	}

	if f.ROE >= 15 {
		score += 12
		f.Highlights = append(f.Highlights, fmt.Sprintf("高盈利质量 (ROE=%.1f%%)", f.ROE))
	} else if f.ROE > 0 && f.ROE < 5 {
		score -= 8
		f.RiskFlags = append(f.RiskFlags, fmt.Sprintf("ROE 偏低 (%.1f%%)", f.ROE))
	} else if f.ROE < 0 {
		score -= 18
		f.RiskFlags = append(f.RiskFlags, fmt.Sprintf("ROE 为负 (%.1f%%)", f.ROE))
	}

	if f.NetProfitYoY <= -30 {
		score -= 18
		f.RiskFlags = append(f.RiskFlags, fmt.Sprintf("净利润大幅下滑 (%.1f%%)", f.NetProfitYoY))
	} else if f.NetProfitYoY >= 20 {
		score += 10
		f.Highlights = append(f.Highlights, fmt.Sprintf("净利高增长 (+%.1f%%)", f.NetProfitYoY))
	}

	if f.RevYoY <= -15 {
		score -= 10
		f.RiskFlags = append(f.RiskFlags, fmt.Sprintf("营收承压 (%.1f%%)", f.RevYoY))
	} else if f.RevYoY >= 15 {
		score += 5
		f.Highlights = append(f.Highlights, fmt.Sprintf("营收稳健增长 (+%.1f%%)", f.RevYoY))
	}

	if f.DebtRatio >= 75 {
		score -= 12
		f.RiskFlags = append(f.RiskFlags, fmt.Sprintf("高资产负债率 (%.1f%%)", f.DebtRatio))
	}
	if f.TotalMarketCap > 0 && f.TotalMarketCap < 25 {
		score -= 10
		f.RiskFlags = append(f.RiskFlags, fmt.Sprintf("微盘流动性风险 (总市值 %.1f 亿)", f.TotalMarketCap))
	}

	if score < 0 {
		score = 0
	}
	if score > 100 {
		score = 100
	}
	f.Score = score
	f.Pass = !severe && score >= 50
}

// ComputeBreadthTemperature converts market breadth counts into a 0..100 temperature & position cap.
func ComputeBreadthTemperature(b *MarketBreadth) {
	total := b.UpCount + b.DownCount + b.FlatCount
	if total <= 0 {
		b.Temperature = 50
		b.Regime = "数据暂缺"
		b.SuggestedCap = "50%"
		return
	}
	upRatio := float64(b.UpCount) / float64(total) // 0..1
	// Combine breadth (60%), limit-up vs limit-down balance (25%), and turnover (15%)
	limitScore := 0.5
	if b.LimitUpCount+b.LimitDownCount > 0 {
		limitScore = float64(b.LimitUpCount) / float64(b.LimitUpCount+b.LimitDownCount)
	}
	amtScore := math.Min(b.TotalAmount/15000.0, 1.0) // 1.5万亿 = 1.0
	if b.TotalAmount <= 0 {
		amtScore = 0.5
	}
	temp := int(math.Round((upRatio*0.60 + limitScore*0.25 + amtScore*0.15) * 100))
	if temp < 0 {
		temp = 0
	}
	if temp > 100 {
		temp = 100
	}
	b.Temperature = temp
	switch {
	case temp < 25:
		b.Regime = "冰点"
		b.SuggestedCap = "0%~20%（防守为主，等待企稳）"
	case temp < 45:
		b.Regime = "偏冷"
		b.SuggestedCap = "20%~40%（轻仓试错，严控回撤）"
	case temp < 65:
		b.Regime = "温和"
		b.SuggestedCap = "50%~70%（结构性轮动，精选主线）"
	case temp < 82:
		b.Regime = "偏热"
		b.SuggestedCap = "70%~85%（顺势持有，移动止盈）"
	default:
		b.Regime = "过热"
		b.SuggestedCap = "50%~70%（谨防高位分歧，分批兑现）"
	}
}

// FetchFundamentalCheck fetches financial & valuation metrics from EastMoney public quote endpoint.
func FetchFundamentalCheck(ctx context.Context, client *http.Client, symbol string) (FundamentalCheck, error) {
	canon, mkt := NormalizeSymbol(symbol)
	if canon == "" {
		return FundamentalCheck{}, fmt.Errorf("无效代码: %s", symbol)
	}
	secid := ToEastMoneySecID(canon)
	if secid == "" {
		return FundamentalCheck{}, fmt.Errorf("暂不支持该标的的基本面体检: %s", canon)
	}
	// Fields: f43 price, f58 name, f116 totalCap, f162 PE(TTM), f167 PB, f173 ROE,
	// f183 rev, f184 revYoY, f185 netProfitYoY, f186 grossMargin, f188 debtRatio
	reqURL := fmt.Sprintf(
		"https://push2.eastmoney.com/api/qt/stock/get?secid=%s&fields=f43,f58,f116,f162,f167,f173,f184,f185,f186,f188",
		url.QueryEscape(secid),
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return FundamentalCheck{}, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36")
	req.Header.Set("Referer", "https://quote.eastmoney.com/")

	resp, err := client.Do(req)
	if err != nil {
		return FundamentalCheck{}, err
	}
	defer resp.Body.Close()

	var payload struct {
		Data map[string]any `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return FundamentalCheck{}, err
	}
	if len(payload.Data) == 0 {
		return FundamentalCheck{}, fmt.Errorf("暂无基本面数据: %s", canon)
	}

	num := func(k string) float64 {
		v, ok := payload.Data[k]
		if !ok || v == nil {
			return 0
		}
		if f, ok := v.(float64); ok {
			return f
		}
		return 0
	}
	name, _ := payload.Data["f58"].(string)
	if name == "" {
		name = DisplayCode(canon)
	}

	res := FundamentalCheck{
		Symbol:         canon,
		Name:           name,
		Market:         mkt,
		Price:          num("f43") / 100.0,
		TotalMarketCap: num("f116") / 1e8,
		PETTM:          num("f162") / 100.0,
		PB:             num("f167") / 100.0,
		ROE:            num("f173"),
		RevYoY:         num("f184"),
		NetProfitYoY:   num("f185"),
		GrossMargin:    num("f186"),
		DebtRatio:      num("f188"),
	}
	EvaluateFundamentals(&res)
	return res, nil
}

// FetchActiveAShares retrieves the most liquid non-ST A-shares ranked by daily turnover amount.
func FetchActiveAShares(ctx context.Context, client *http.Client, count int) ([]ActiveStock, error) {
	if count <= 0 {
		count = 60
	}
	reqURL := fmt.Sprintf(
		"https://push2.eastmoney.com/api/qt/clist/get?pn=1&pz=%d&po=1&np=1&fltt=2&invt=2&fid=f6&fs=m:0+t:6,m:0+t:80,m:1+t:2,m:1+t:23&fields=f2,f3,f6,f8,f9,f12,f13,f14",
		count+15,
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36")
	req.Header.Set("Referer", "https://quote.eastmoney.com/")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var payload struct {
		Data *struct {
			Diff []struct {
				Price     any    `json:"f2"`
				ChangePct any    `json:"f3"`
				Amount    any    `json:"f6"`
				Turnover  any    `json:"f8"`
				PE        any    `json:"f9"`
				Code      string `json:"f12"`
				Market    int    `json:"f13"`
				Name      string `json:"f14"`
			} `json:"diff"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, err
	}
	if payload.Data == nil {
		return nil, fmt.Errorf("未获取到活跃A股列表")
	}

	toFloat := func(v any) float64 {
		if f, ok := v.(float64); ok {
			return f
		}
		return 0
	}

	out := make([]ActiveStock, 0, count)
	for _, d := range payload.Data.Diff {
		if len(out) >= count {
			break
		}
		upName := strings.ToUpper(d.Name)
		if strings.Contains(upName, "ST") || strings.Contains(upName, "退") || d.Code == "" {
			continue
		}
		prefix := "sz"
		if d.Market == 1 {
			prefix = "sh"
		}
		out = append(out, ActiveStock{
			Symbol:    prefix + d.Code,
			Name:      d.Name,
			Price:     toFloat(d.Price),
			ChangePct: toFloat(d.ChangePct),
			Amount:    toFloat(d.Amount) / 1e8,
			Turnover:  toFloat(d.Turnover),
			PE:        toFloat(d.PE),
		})
	}
	return out, nil
}

// FetchMarketBreadth queries A-share up/down/limit counts and total turnover from EastMoney.
func FetchMarketBreadth(ctx context.Context, client *http.Client) (MarketBreadth, error) {
	// Fetch Shanghai + Shenzhen index amounts and breadth stats
	reqURL := "https://push2.eastmoney.com/api/qt/ulist.np/get?fltt=2&secids=1.000001,0.399001&fields=f6,f104,f105,f106"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return MarketBreadth{}, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36")
	req.Header.Set("Referer", "https://quote.eastmoney.com/")

	resp, err := client.Do(req)
	if err != nil {
		return MarketBreadth{}, err
	}
	defer resp.Body.Close()

	var payload struct {
		Data *struct {
			Diff []struct {
				Amount float64 `json:"f6"`
				Up     int     `json:"f104"`
				Down   int     `json:"f105"`
				Flat   int     `json:"f106"`
			} `json:"diff"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return MarketBreadth{}, err
	}
	if payload.Data == nil || len(payload.Data.Diff) == 0 {
		return MarketBreadth{}, fmt.Errorf("未获取到全市场涨跌家数")
	}

	b := MarketBreadth{UpdatedAt: time.Now()}
	for _, d := range payload.Data.Diff {
		b.UpCount += d.Up
		b.DownCount += d.Down
		b.FlatCount += d.Flat
		b.TotalAmount += d.Amount / 1e8
	}

	// Best-effort count of limit-up (>=9.8%) & limit-down (<=-9.8%) from top gainers/losers
	b.LimitUpCount = countExtremeMoves(ctx, client, true)
	b.LimitDownCount = countExtremeMoves(ctx, client, false)
	ComputeBreadthTemperature(&b)
	return b, nil
}

func countExtremeMoves(ctx context.Context, client *http.Client, up bool) int {
	po := 1
	if !up {
		po = 0
	}
	reqURL := fmt.Sprintf(
		"https://push2.eastmoney.com/api/qt/clist/get?pn=1&pz=120&po=%d&np=1&fltt=2&invt=2&fid=f3&fs=m:0+t:6,m:0+t:80,m:1+t:2,m:1+t:23&fields=f3",
		po,
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return 0
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36")
	resp, err := client.Do(req)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()

	var payload struct {
		Data *struct {
			Diff []struct {
				Pct any `json:"f3"`
			} `json:"diff"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil || payload.Data == nil {
		return 0
	}
	cnt := 0
	for _, d := range payload.Data.Diff {
		pct, ok := d.Pct.(float64)
		if !ok {
			continue
		}
		if up && pct >= 9.8 {
			cnt++
		} else if !up && pct <= -9.8 {
			cnt++
		}
	}
	return cnt
}

// FundamentalCheck returns cached financial health & risk screening for a symbol.
func (s *Service) FundamentalCheck(ctx context.Context, symbol string) (FundamentalCheck, error) {
	canon, _ := NormalizeSymbol(symbol)
	key := "fundcheck:" + canon
	if v, ok := s.getCache(key); ok {
		return v.(FundamentalCheck), nil
	}
	res, err := FetchFundamentalCheck(ctx, s.client, canon)
	if err != nil {
		return FundamentalCheck{}, err
	}
	s.setCache(key, res, 30*time.Minute)
	return res, nil
}

// ActiveAShares returns cached top active liquid A-shares.
func (s *Service) ActiveAShares(ctx context.Context, count int) ([]ActiveStock, error) {
	key := fmt.Sprintf("active_a:%d", count)
	if v, ok := s.getCache(key); ok {
		return v.([]ActiveStock), nil
	}
	res, err := FetchActiveAShares(ctx, s.client, count)
	if err != nil {
		return nil, err
	}
	s.setCache(key, res, 5*time.Minute)
	return res, nil
}

// MarketBreadth returns cached A-share market breadth & temperature.
func (s *Service) MarketBreadth(ctx context.Context) (MarketBreadth, error) {
	const key = "market_breadth"
	if v, ok := s.getCache(key); ok {
		return v.(MarketBreadth), nil
	}
	res, err := FetchMarketBreadth(ctx, s.client)
	if err != nil {
		return MarketBreadth{}, err
	}
	s.setCache(key, res, 60*time.Second)
	return res, nil
}
