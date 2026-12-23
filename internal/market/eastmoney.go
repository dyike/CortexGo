package market

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

var usEastMoneySecIDCache sync.Map // canonical ("usO") -> resolved secid ("106.O")

func eastMoneySecIDCandidates(canonical string) []string {
	primary := ToEastMoneySecID(canonical)
	lower := strings.ToLower(canonical)
	if !strings.HasPrefix(lower, "us") {
		return []string{primary}
	}
	code := strings.ToUpper(canonical[2:])
	if code == "" || code == "IXIC" {
		return []string{primary}
	}
	all := []string{"105." + code, "106." + code, "107." + code}
	if cached, ok := usEastMoneySecIDCache.Load(canonical); ok {
		if cid, ok2 := cached.(string); ok2 && cid != "" {
			out := []string{cid}
			for _, s := range all {
				if s != cid {
					out = append(out, s)
				}
			}
			return out
		}
	}
	return all
}

// FetchEastMoneyKLine fetches K-line bars (supports 5m, 15m, 60m, day, week, month) from EastMoney.
func FetchEastMoneyKLine(ctx context.Context, client *http.Client, canonical string, period Period, adjust Adjust, count int) ([]KLineBar, error) {
	if count <= 0 {
		count = 240
	}
	klt := "101"
	switch period {
	case Period5m:
		klt = "5"
	case Period15m:
		klt = "15"
	case Period60m:
		klt = "60"
	case PeriodDay:
		klt = "101"
	case PeriodWeek:
		klt = "102"
	case PeriodMonth:
		klt = "103"
	}
	fqt := "1" // qfq
	switch adjust {
	case AdjustHFQ:
		fqt = "2"
	case AdjustNone:
		fqt = "0"
	}

	candidates := eastMoneySecIDCandidates(canonical)
	var klines []string
	var lastErr error
	for _, secid := range candidates {
		params := url.Values{
			"secid":   {secid},
			"fields1": {"f1,f2,f3,f4,f5,f6"},
			"fields2": {"f51,f52,f53,f54,f55,f56,f57,f58,f59,f60,f61"},
			"klt":     {klt},
			"fqt":     {fqt},
			"end":     {"20500101"},
			"lmt":     {fmt.Sprintf("%d", count)},
		}
		reqURL := "https://push2his.eastmoney.com/api/qt/stock/kline/get?" + params.Encode()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
		if err != nil {
			lastErr = err
			continue
		}
		req.Close = true
		req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36")
		req.Header.Set("Referer", "https://quote.eastmoney.com/")

		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		var payload struct {
			Data *struct {
				KLines []string `json:"klines"`
			} `json:"data"`
		}
		decErr := json.NewDecoder(resp.Body).Decode(&payload)
		resp.Body.Close()
		if decErr != nil {
			lastErr = decErr
			continue
		}
		if payload.Data != nil && len(payload.Data.KLines) > 0 {
			klines = payload.Data.KLines
			if len(candidates) > 1 {
				usEastMoneySecIDCache.Store(canonical, secid)
			}
			break
		}
	}
	if len(klines) == 0 {
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, fmt.Errorf("eastmoney returned no kline data for %s", canonical)
	}

	bars := make([]KLineBar, 0, len(klines))
	for _, row := range klines {
		parts := strings.Split(row, ",")
		if len(parts) < 9 {
			continue
		}
		bars = append(bars, KLineBar{
			Time:      parts[0],
			Open:      parseFloat(parts[1]),
			Close:     parseFloat(parts[2]),
			High:      parseFloat(parts[3]),
			Low:       parseFloat(parts[4]),
			Volume:    parseFloat(parts[5]),
			Amount:    parseFloat(parts[6]),
			ChangePct: parseFloat(parts[8]),
		})
	}
	return bars, nil
}

// SearchEastMoney searches A-share, HK, US stocks & ETFs by code, Chinese name, or pinyin initials.
func SearchEastMoney(ctx context.Context, client *http.Client, query string, count int) ([]SearchResult, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, nil
	}
	if count <= 0 {
		count = 15
	}
	params := url.Values{
		"input": {q},
		"type":  {"14"},
		"token": {"D43BF722C8E33BDC906FB84D85E326E8"},
		"count": {fmt.Sprintf("%d", count)},
	}
	reqURL := "https://searchapi.eastmoney.com/api/suggest/get?" + params.Encode()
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
		QuotationCodeTable struct {
			Data []struct {
				Code            string `json:"Code"`
				Name            string `json:"Name"`
				PinYin          string `json:"PinYin"`
				QuoteID         string `json:"QuoteID"`
				SecurityType    string `json:"SecurityType"`
				SecurityTypeName string `json:"SecurityTypeName"`
				MktNum          string `json:"MktNum"`
			} `json:"Data"`
		} `json:"QuotationCodeTable"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, err
	}

	results := make([]SearchResult, 0, len(payload.QuotationCodeTable.Data))
	seen := make(map[string]bool)
	for _, item := range payload.QuotationCodeTable.Data {
		canon, mkt, exch := mapEastMoneySearchItem(item.MktNum, item.Code, item.SecurityTypeName)
		if canon == "" || seen[canon] {
			continue
		}
		seen[canon] = true
		results = append(results, SearchResult{
			Symbol:   canon,
			Code:     item.Code,
			Name:     item.Name,
			Market:   mkt,
			Exchange: exch,
		})
	}
	return results, nil
}

func mapEastMoneySearchItem(mktNum, code, typeName string) (canon, mkt, exch string) {
	switch mktNum {
	case "1": // SH
		canon = "sh" + code
		mkt = classifyCNMarket("sh", code)
		if strings.Contains(typeName, "ETF") || strings.Contains(typeName, "基金") {
			mkt = MarketETF
		}
		return canon, mkt, "SH"
	case "0": // SZ / BJ
		if strings.HasPrefix(code, "4") || strings.HasPrefix(code, "8") {
			return "bj" + code, MarketCN, "BJ"
		}
		canon = "sz" + code
		mkt = classifyCNMarket("sz", code)
		if strings.Contains(typeName, "ETF") || strings.Contains(typeName, "基金") {
			mkt = MarketETF
		}
		return canon, mkt, "SZ"
	case "116", "128": // HK
		if isDigits(code) && len(code) < 5 {
			code = strings.Repeat("0", 5-len(code)) + code
		}
		return "hk" + strings.ToUpper(code), MarketHK, "HK"
	case "105", "106", "107": // US
		return "us" + strings.ToUpper(code), MarketUS, "US"
	default:
		return "", "", ""
	}
}
