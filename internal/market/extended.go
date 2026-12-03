package market

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ShareholderInfo holds A-share shareholder count & chip concentration data.
type ShareholderInfo struct {
	Symbol        string
	ReportDate    string
	HolderCount   int64
	ChangePct     float64 // QoQ % (negative = chips concentrating)
	Concentration string  // 筹码集中度描述
	AvgShares     float64
}

// FundEstimate holds real-time OTC mutual fund valuation.
type FundEstimate struct {
	Code       string
	Name       string
	NavDate    string
	Nav        float64
	EstNav     float64
	EstPct     float64
	UpdateTime string
}

// FuturesSnapshot holds China index futures (IF/IH/IC/IM) vs spot summary.
type FuturesSnapshot struct {
	Code      string
	Name      string
	Price     float64
	ChangePct float64
	SpotName  string
	SpotPrice float64
	Basis     float64 // futures - spot
}

// CalendarEvent represents a macro/policy event or economic calendar item.
type CalendarEvent struct {
	Date     string
	Time     string
	Country  string
	Title    string
	Category string
}

// FetchShareholderChips fetches latest A-share shareholder count & QoQ change from EastMoney Datacenter.
func FetchShareholderChips(ctx context.Context, client *http.Client, canonical string) (ShareholderInfo, error) {
	lower := strings.ToLower(canonical)
	if !strings.HasPrefix(lower, "sh") && !strings.HasPrefix(lower, "sz") && !strings.HasPrefix(lower, "bj") {
		return ShareholderInfo{}, fmt.Errorf("股东户数仅支持 A 股")
	}
	code := canonical[2:]
	params := url.Values{
		"reportName":  {"RPT_HOLDERNUM_DET"},
		"columns":     {"SECURITY_CODE,END_DATE,HOLDER_NUM,HOLDER_NUM_RATIO,AVG_FREE_SHARES,HOLD_FOCUS"},
		"filter":      {fmt.Sprintf(`(SECURITY_CODE="%s")`, code)},
		"pageNumber":  {"1"},
		"pageSize":    {"1"},
		"sortTypes":   {"-1"},
		"sortColumns": {"END_DATE"},
	}
	reqURL := "https://datacenter-web.eastmoney.com/api/data/v1/get?" + params.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return ShareholderInfo{}, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36")

	resp, err := client.Do(req)
	if err != nil {
		return ShareholderInfo{}, err
	}
	defer resp.Body.Close()

	var payload struct {
		Result *struct {
			Data []struct {
				EndDate        string  `json:"END_DATE"`
				HolderNum      float64 `json:"HOLDER_NUM"`
				HolderNumRatio float64 `json:"HOLDER_NUM_RATIO"`
				AvgFreeShares  float64 `json:"AVG_FREE_SHARES"`
				HoldFocus      string  `json:"HOLD_FOCUS"`
			} `json:"data"`
		} `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return ShareholderInfo{}, err
	}
	if payload.Result == nil || len(payload.Result.Data) == 0 {
		return ShareholderInfo{}, fmt.Errorf("暂无股东户数数据")
	}
	d := payload.Result.Data[0]
	reportDate := d.EndDate
	if len(reportDate) >= 10 {
		reportDate = reportDate[:10]
	}
	focus := strings.TrimSpace(d.HoldFocus)
	if focus == "" {
		if d.HolderNumRatio < -3 {
			focus = "趋于集中"
		} else if d.HolderNumRatio > 3 {
			focus = "趋于分散"
		} else {
			focus = "基本稳定"
		}
	}
	return ShareholderInfo{
		Symbol:        canonical,
		ReportDate:    reportDate,
		HolderCount:   int64(d.HolderNum),
		ChangePct:     d.HolderNumRatio,
		Concentration: focus,
		AvgShares:     d.AvgFreeShares,
	}, nil
}

// FetchFundEstimate fetches latest NAV & valuation for an OTC mutual fund from EastMoney mobile API.
func FetchFundEstimate(ctx context.Context, client *http.Client, code string) (FundEstimate, error) {
	code = strings.TrimSpace(code)
	reqURL := fmt.Sprintf("https://fundmobapi.eastmoney.com/FundMNewApi/FundMNFInfo?pageIndex=1&pageSize=1&plat=Android&appType=ttjj&product=EFund&Version=1&deviceid=1&Fcodes=%s", code)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return FundEstimate{}, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36")

	resp, err := client.Do(req)
	if err != nil {
		return FundEstimate{}, err
	}
	defer resp.Body.Close()

	var payload struct {
		Datas []struct {
			FCode     string `json:"FCODE"`
			ShortName string `json:"SHORTNAME"`
			PDate     string `json:"PDATE"`
			NAV       string `json:"NAV"`
			NavChgRt  string `json:"NAVCHGRT"`
			GSZ       string `json:"GSZ"`
			GSZZL     string `json:"GSZZL"`
			GZTime    string `json:"GZTIME"`
		} `json:"Datas"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return FundEstimate{}, err
	}
	if len(payload.Datas) == 0 {
		return FundEstimate{}, fmt.Errorf("基金 %s 暂无数据", code)
	}
	d := payload.Datas[0]
	nav := parseFloat(d.NAV)
	estNav := parseFloat(d.GSZ)
	estPct := parseFloat(d.GSZZL)
	if estNav == 0 {
		estNav = nav
	}
	if estPct == 0 {
		estPct = parseFloat(d.NavChgRt)
	}
	return FundEstimate{
		Code:       d.FCode,
		Name:       d.ShortName,
		NavDate:    d.PDate,
		Nav:        nav,
		EstNav:     estNav,
		EstPct:     estPct,
		UpdateTime: d.GZTime,
	}, nil
}

// FetchIndexFutures fetches IF/IH/IC/IM main futures vs spot index comparison.
func FetchIndexFutures(ctx context.Context, client *http.Client) ([]FuturesSnapshot, error) {
	pairs := []struct {
		futCode  string
		futName  string
		spotSym  string
		spotName string
	}{
		{"cffexIF0", "IF 沪深300期指", "sh000300", "沪深300"},
		{"cffexIH0", "IH 上证50期指", "sh000016", "上证50"},
		{"cffexIC0", "IC 中证500期指", "sh000905", "中证500"},
		{"cffexIM0", "IM 中证1000期指", "sh000852", "中证1000"},
	}

	spotSyms := make([]string, len(pairs))
	for i, p := range pairs {
		spotSyms[i] = p.spotSym
	}
	spotQuotes, _ := FetchTencentQuotes(ctx, client, spotSyms)

	// Fetch futures from Sina hq.sinajs.cn
	futCodes := []string{"CFF_RE_IF0", "CFF_RE_IH0", "CFF_RE_IC0", "CFF_RE_IM0"}
	reqURL := "https://hq.sinajs.cn/list=" + strings.Join(futCodes, ",")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Referer", "https://finance.sina.com.cn/")
	req.Header.Set("User-Agent", "Mozilla/5.0")

	resp, err := client.Do(req)
	var futPrices [4]float64
	var futPcts [4]float64
	if err == nil {
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		lines := strings.Split(decodeGBK(raw), "\n")
		for i := 0; i < len(lines) && i < 4; i++ {
			eq := strings.Index(lines[i], "=")
			if eq < 0 {
				continue
			}
			val := strings.Trim(strings.TrimSuffix(strings.TrimSpace(lines[i][eq+1:]), ";"), `"`)
			fields := strings.Split(val, ",")
			if len(fields) >= 15 {
				price := parseFloat(fields[3])
				prev := parseFloat(fields[14])
				futPrices[i] = price
				if prev > 0 && price > 0 {
					futPcts[i] = (price - prev) / prev * 100
				}
			}
		}
	}

	out := make([]FuturesSnapshot, 0, len(pairs))
	for i, p := range pairs {
		sq := spotQuotes[p.spotSym]
		fp := futPrices[i]
		fpct := futPcts[i]
		if fp == 0 {
			fp = sq.Price
			fpct = sq.ChangePct
		}
		out = append(out, FuturesSnapshot{
			Code:      strings.TrimPrefix(p.futCode, "cffex"),
			Name:      p.futName,
			Price:     fp,
			ChangePct: fpct,
			SpotName:  p.spotName,
			SpotPrice: sq.Price,
			Basis:     fp - sq.Price,
		})
	}
	return out, nil
}

// FetchPolicyAndCalendar fetches policy/macro headlines and upcoming investment calendar items from CLS.
func FetchPolicyAndCalendar(ctx context.Context, client *http.Client) ([]CalendarEvent, error) {
	items, err := FetchCLSTelegraph(ctx, client, 40)
	if err != nil {
		return nil, err
	}
	policyKeys := []string{"央行", "证监会", "发改委", "财政部", "工信部", "商务部", "国务院", "降准", "降息", "政策", "PMI", "CPI", "美联储", "会议", "发布"}
	today := time.Now().In(locShanghai).Format("2006-01-02")
	var out []CalendarEvent
	for _, it := range items {
		text := it.Title + " " + it.Content
		matched := false
		for _, k := range policyKeys {
			if strings.Contains(text, k) {
				matched = true
				break
			}
		}
		if !matched && it.Level != "A" {
			continue
		}
		cat := "部委/宏观政策"
		if strings.Contains(text, "美联储") || strings.Contains(text, "CPI") || strings.Contains(text, "PMI") {
			cat = "宏观日历"
		}
		out = append(out, CalendarEvent{
			Date:     today,
			Time:     it.Time,
			Country:  "CN/Global",
			Title:    it.Title,
			Category: cat,
		})
		if len(out) >= 20 {
			break
		}
	}
	return out, nil
}

// ShareholderChips returns cached shareholder count & chip concentration for an A-share symbol.
func (s *Service) ShareholderChips(ctx context.Context, symbol string) (ShareholderInfo, error) {
	canon, _ := NormalizeSymbol(symbol)
	key := "chips:" + canon
	if v, ok := s.getCache(key); ok {
		return v.(ShareholderInfo), nil
	}
	info, err := FetchShareholderChips(ctx, s.client, canon)
	if err != nil {
		return ShareholderInfo{}, err
	}
	s.setCache(key, info, 6*time.Hour)
	return info, nil
}

// FundEstimate returns cached real-time OTC fund valuation.
func (s *Service) FundEstimate(ctx context.Context, code string) (FundEstimate, error) {
	key := "fund:" + code
	if v, ok := s.getCache(key); ok {
		return v.(FundEstimate), nil
	}
	est, err := FetchFundEstimate(ctx, s.client, code)
	if err != nil {
		return FundEstimate{}, err
	}
	s.setCache(key, est, 60*time.Second)
	return est, nil
}

// IndexFutures returns cached IF/IH/IC/IM futures vs spot snapshots.
func (s *Service) IndexFutures(ctx context.Context) ([]FuturesSnapshot, error) {
	const key = "futures:index"
	if v, ok := s.getCache(key); ok {
		return v.([]FuturesSnapshot), nil
	}
	list, err := FetchIndexFutures(ctx, s.client)
	if err != nil {
		return nil, err
	}
	s.setCache(key, list, 30*time.Second)
	return list, nil
}

// PolicyAndCalendar returns cached macro/policy news & investment calendar events.
func (s *Service) PolicyAndCalendar(ctx context.Context) ([]CalendarEvent, error) {
	const key = "policy:cal"
	if v, ok := s.getCache(key); ok {
		return v.([]CalendarEvent), nil
	}
	list, err := FetchPolicyAndCalendar(ctx, s.client)
	if err != nil {
		return nil, err
	}
	s.setCache(key, list, 2*time.Minute)
	return list, nil
}
