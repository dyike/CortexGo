package market

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/transform"
)

func decodeGBK(data []byte) string {
	decoded, err := io.ReadAll(transform.NewReader(strings.NewReader(string(data)), simplifiedchinese.GBK.NewDecoder()))
	if err != nil {
		return string(data)
	}
	return string(decoded)
}

// FetchTencentQuotes fetches batch real-time quotes from Tencent's free endpoint.
func FetchTencentQuotes(ctx context.Context, client *http.Client, symbols []string) (map[string]Quote, error) {
	if len(symbols) == 0 {
		return map[string]Quote{}, nil
	}
	tCodes := make([]string, 0, len(symbols))
	codeToCanonical := make(map[string]string, len(symbols))
	for _, sym := range symbols {
		canon, _ := NormalizeSymbol(sym)
		tc := ToTencentCode(canon)
		tCodes = append(tCodes, tc)
		codeToCanonical[strings.ToLower(tc)] = canon
	}

	reqURL := "https://qt.gtimg.cn/q=" + strings.Join(tCodes, ",")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36")
	req.Header.Set("Referer", "https://gu.qq.com/")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	body := decodeGBK(raw)
	now := time.Now()
	result := make(map[string]Quote, len(symbols))

	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "v_") {
			continue
		}
		eq := strings.Index(line, "=")
		if eq <= 2 {
			continue
		}
		rawKey := strings.ToLower(strings.TrimPrefix(line[:eq], "v_"))
		// Tencent replaces "." with "_" in variable names (e.g. v_us_IXIC)
		rawKeyDot := strings.ReplaceAll(rawKey, "_", ".")
		canon, ok := codeToCanonical[rawKey]
		if !ok {
			canon, ok = codeToCanonical[rawKeyDot]
		}
		if !ok {
			canon, _ = NormalizeSymbol(rawKey)
		}

		val := strings.TrimSpace(line[eq+1:])
		val = strings.TrimSuffix(val, ";")
		val = strings.Trim(val, `"`)
		fields := strings.Split(val, "~")
		if len(fields) < 35 {
			continue
		}

		_, mkt := NormalizeSymbol(canon)
		q := Quote{
			Symbol:    canon,
			Name:      strings.TrimSpace(fields[1]),
			Market:    mkt,
			Price:     parseFloat(fields[3]),
			PrevClose: parseFloat(fields[4]),
			Open:      parseFloat(fields[5]),
			Volume:    parseFloat(fields[6]),
			Change:    parseFloat(fields[31]),
			ChangePct: parseFloat(fields[32]),
			High:      parseFloat(fields[33]),
			Low:       parseFloat(fields[34]),
			UpdatedAt: now,
		}
		if len(fields) > 37 {
			q.Amount = parseFloat(fields[37])
		}
		if len(fields) > 38 {
			q.Turnover = parseFloat(fields[38])
		}
		if len(fields) > 39 {
			q.PE = parseFloat(fields[39])
		}
		if len(fields) > 45 {
			q.MarketCap = parseFloat(fields[45])
		}
		// Fallback compute change if missing
		if q.Price > 0 && q.PrevClose > 0 && q.Change == 0 && q.Price != q.PrevClose {
			q.Change = q.Price - q.PrevClose
			q.ChangePct = (q.Change / q.PrevClose) * 100
		}
		result[canon] = q
	}
	return result, nil
}

// FetchTencentIntraday fetches minute-by-minute intraday points for A/HK/US symbols.
func FetchTencentIntraday(ctx context.Context, client *http.Client, canonical string) ([]IntradayPoint, float64, error) {
	tc := ToTencentCode(canonical)
	reqURL := "https://web.ifzq.gtimg.cn/appstock/app/minute/query?code=" + tc
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36")

	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	var payload struct {
		Data map[string]struct {
			Data struct {
				Data []string `json:"data"`
			} `json:"data"`
			QT map[string][]string `json:"qt"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, 0, err
	}
	entry, ok := payload.Data[tc]
	if !ok {
		for _, v := range payload.Data {
			entry = v
			ok = true
			break
		}
	}
	if !ok {
		return nil, 0, fmt.Errorf("no intraday data for %s", canonical)
	}

	var prevClose float64
	for _, qt := range entry.QT {
		if len(qt) > 4 {
			prevClose = parseFloat(qt[4])
			break
		}
	}

	points := make([]IntradayPoint, 0, len(entry.Data.Data))
	var sumPrice float64
	for i, row := range entry.Data.Data {
		parts := strings.Fields(row)
		if len(parts) < 3 {
			continue
		}
		tStr := parts[0]
		if len(tStr) == 4 {
			tStr = tStr[:2] + ":" + tStr[2:]
		}
		price := parseFloat(parts[1])
		vol := parseFloat(parts[2])
		sumPrice += price
		avg := sumPrice / float64(i+1)
		if len(parts) >= 4 {
			if amt := parseFloat(parts[3]); amt > 0 && vol > 0 {
				// Tencent CN intraday gives cumulative volume in lots (100 shares) and amount in yuan
				if candidate := amt / (vol * 100); candidate > price*0.5 && candidate < price*1.5 {
					avg = candidate
				}
			}
		}
		points = append(points, IntradayPoint{
			Time:   tStr,
			Price:  price,
			Avg:    avg,
			Volume: vol,
		})
	}
	return points, prevClose, nil
}

// FetchTencentKLine fetches daily/weekly/monthly K-line bars from Tencent ifzq.
func FetchTencentKLine(ctx context.Context, client *http.Client, canonical string, period Period, adjust Adjust, count int) ([]KLineBar, error) {
	if count <= 0 {
		count = 240
	}
	pStr := "day"
	switch period {
	case PeriodWeek:
		pStr = "week"
	case PeriodMonth:
		pStr = "month"
	case PeriodDay:
		pStr = "day"
	default:
		return nil, fmt.Errorf("tencent kline only supports day/week/month, got %s", period)
	}
	adj := string(adjust)
	if adj == "" || adj == string(AdjustNone) {
		adj = ""
	}
	tc := ToTencentCode(canonical)
	param := fmt.Sprintf("%s,%s,,,%d,%s", tc, pStr, count, adj)
	reqURL := "https://web.ifzq.gtimg.cn/appstock/app/fqkline/get?param=" + param

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var raw struct {
		Data map[string]map[string]json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, err
	}
	stockMap, ok := raw.Data[tc]
	if !ok {
		for _, v := range raw.Data {
			stockMap = v
			ok = true
			break
		}
	}
	if !ok {
		return nil, fmt.Errorf("no kline data for %s", canonical)
	}

	keys := []string{adj + pStr, pStr}
	var rows [][]any
	for _, k := range keys {
		if msg, exists := stockMap[k]; exists {
			if err := json.Unmarshal(msg, &rows); err == nil && len(rows) > 0 {
				break
			}
		}
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("empty kline rows for %s", canonical)
	}

	bars := make([]KLineBar, 0, len(rows))
	var prevClose float64
	for _, r := range rows {
		if len(r) < 6 {
			continue
		}
		bar := KLineBar{
			Time:   anyToString(r[0]),
			Open:   anyToFloat(r[1]),
			Close:  anyToFloat(r[2]),
			High:   anyToFloat(r[3]),
			Low:    anyToFloat(r[4]),
			Volume: anyToFloat(r[5]),
		}
		if prevClose > 0 {
			bar.ChangePct = (bar.Close - prevClose) / prevClose * 100
		}
		prevClose = bar.Close
		bars = append(bars, bar)
	}
	return bars, nil
}

func parseFloat(s string) float64 {
	s = strings.TrimSpace(s)
	if s == "" || s == "-" {
		return 0
	}
	v, _ := strconv.ParseFloat(s, 64)
	return v
}

func anyToString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	default:
		return ""
	}
}

func anyToFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case string:
		return parseFloat(x)
	default:
		return 0
	}
}
