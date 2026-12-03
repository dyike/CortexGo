package market

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// TelegraphItem represents a 7x24 breaking financial news flash (CLS / Sina).
type TelegraphItem struct {
	ID       string
	Time     string // "14:32:05"
	Title    string
	Content  string
	Level    string // "A" / "B" / "C" (A/B = highlighted)
	Subjects []string
	Source   string
}

// SectorFlow represents an industry or concept sector's daily capital flow.
type SectorFlow struct {
	Code       string
	Name       string
	ChangePct  float64
	NetInflow  float64 // 亿元 (positive = inflow, negative = outflow)
	LeaderName string
	LeaderPct  float64
	Kind       string // "industry" | "concept"
}

// ETFRankItem represents a listed ETF in the ranking table.
type ETFRankItem struct {
	Symbol    string
	Name      string
	Price     float64
	ChangePct float64
	Amount    float64 // 亿元
	Turnover  float64
}

// FetchCLSTelegraph fetches latest 7x24 breaking news from Cailian Press (new /api/cache endpoint),
// falling back automatically to Sina Finance 7x24 live feed.
func FetchCLSTelegraph(ctx context.Context, client *http.Client, count int) ([]TelegraphItem, error) {
	if count <= 0 {
		count = 30
	}
	items, err := fetchCLSCache(ctx, client, count)
	if err == nil && len(items) > 0 {
		return items, nil
	}
	return fetchSinaLiveNews(ctx, client, count)
}

func fetchCLSCache(ctx context.Context, client *http.Client, count int) ([]TelegraphItem, error) {
	reqURL := "https://www.cls.cn/api/cache?app=CailianpressWeb&name=telegraph&os=web&sv=8.7.9"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36")
	req.Header.Set("Referer", "https://www.cls.cn/")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("cls status %d", resp.StatusCode)
	}

	var payload struct {
		Data struct {
			RollData []struct {
				ID       int64  `json:"id"`
				Ctime    int64  `json:"ctime"`
				Title    string `json:"title"`
				Brief    string `json:"brief"`
				Content  string `json:"content"`
				Level    string `json:"level"`
				Subjects []struct {
					SubjectName string `json:"subject_name"`
				} `json:"subjects"`
			} `json:"roll_data"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, err
	}

	out := make([]TelegraphItem, 0, min(count, len(payload.Data.RollData)))
	for _, r := range payload.Data.RollData {
		if len(out) >= count {
			break
		}
		tStr := time.Unix(r.Ctime, 0).In(locShanghai).Format("15:04:05")
		subs := make([]string, 0, len(r.Subjects))
		for _, s := range r.Subjects {
			if s.SubjectName != "" {
				subs = append(subs, s.SubjectName)
			}
		}
		content := strings.TrimSpace(r.Content)
		if content == "" {
			content = strings.TrimSpace(r.Brief)
		}
		title := strings.TrimSpace(r.Title)
		if title == "" {
			if s := extractBracketTitle(content); s != "" {
				title = s
			} else if len([]rune(content)) > 36 {
				title = string([]rune(content)[:36]) + "…"
			} else {
				title = content
			}
		}
		out = append(out, TelegraphItem{
			ID:       fmt.Sprintf("%d", r.ID),
			Time:     tStr,
			Title:    title,
			Content:  content,
			Level:    r.Level,
			Subjects: subs,
			Source:   "财联社",
		})
	}
	return out, nil
}

func fetchSinaLiveNews(ctx context.Context, client *http.Client, count int) ([]TelegraphItem, error) {
	reqURL := fmt.Sprintf("https://zhibo.sina.com.cn/api/zhibo/feed?page=1&page_size=%d&zhibo_id=152&tag_id=0&dire=f&dpc=1&type=0", count)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36")
	req.Header.Set("Referer", "https://finance.sina.com.cn")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var payload struct {
		Result struct {
			Data struct {
				Feed struct {
					List []struct {
						ID         int64  `json:"id"`
						CreateTime string `json:"create_time"`
						RichText   string `json:"rich_text"`
					} `json:"list"`
				} `json:"feed"`
			} `json:"data"`
		} `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, err
	}

	out := make([]TelegraphItem, 0, len(payload.Result.Data.Feed.List))
	for _, r := range payload.Result.Data.Feed.List {
		tStr := r.CreateTime
		if parts := strings.Split(tStr, " "); len(parts) >= 2 {
			tStr = parts[1]
		}
		content := strings.TrimSpace(r.RichText)
		title := extractBracketTitle(content)
		if title == "" {
			if len([]rune(content)) > 36 {
				title = string([]rune(content)[:36]) + "…"
			} else {
				title = content
			}
		}
		out = append(out, TelegraphItem{
			ID:      fmt.Sprintf("sina-%d", r.ID),
			Time:    tStr,
			Title:   title,
			Content: content,
			Level:   "C",
			Source:  "新浪财经",
		})
	}
	return out, nil
}

func extractBracketTitle(s string) string {
	start := strings.Index(s, "【")
	end := strings.Index(s, "】")
	if start >= 0 && end > start+len("【") {
		return strings.TrimSpace(s[start+len("【") : end])
	}
	return ""
}

// FetchSectorFundFlow fetches top inflow & outflow industry or concept sectors.
// Uses Sina MoneyFlow (includes change% + netamount) with EastMoney dataapi/bkzj fallback.
func FetchSectorFundFlow(ctx context.Context, client *http.Client, kind string) ([]SectorFlow, error) {
	items, err := fetchSinaSectorFlow(ctx, client, kind)
	if err == nil && len(items) > 0 {
		return items, nil
	}
	return fetchEastMoneyBKZJ(ctx, client, kind)
}

func fetchSinaSectorFlow(ctx context.Context, client *http.Client, kind string) ([]SectorFlow, error) {
	fenlei := "0" // 行业板块
	if kind == "concept" {
		fenlei = "1" // 概念板块
	}
	reqURL := fmt.Sprintf("https://vip.stock.finance.sina.com.cn/quotes_service/api/json_v2.php/MoneyFlow.ssl_bkzj_bk?page=1&num=80&sort=netamount&asc=0&fenlei=%s", fenlei)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36")
	req.Header.Set("Referer", "https://finance.sina.com.cn")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var rows []struct {
		Category       string `json:"category"`
		Name           string `json:"name"`
		AvgChangeRatio string `json:"avg_changeratio"`
		NetAmount      string `json:"netamount"`
		TSName         string `json:"ts_name"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rows); err != nil {
		return nil, err
	}
	out := make([]SectorFlow, 0, len(rows))
	for _, r := range rows {
		netYuan, _ := strconv.ParseFloat(r.NetAmount, 64)
		chgRatio, _ := strconv.ParseFloat(r.AvgChangeRatio, 64)
		out = append(out, SectorFlow{
			Code:       r.Category,
			Name:       r.Name,
			ChangePct:  chgRatio * 100,
			NetInflow:  netYuan / 1e8,
			LeaderName: r.TSName,
			Kind:       kind,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].NetInflow > out[j].NetInflow })
	return out, nil
}

func fetchEastMoneyBKZJ(ctx context.Context, client *http.Client, kind string) ([]SectorFlow, error) {
	code := "m%3A90%2Bs%3A4" // industry
	if kind == "concept" {
		code = "m%3A90%2Bt%3A3"
	}
	reqURL := "https://data.eastmoney.com/dataapi/bkzj/getbkzj?key=f62&code=" + code
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36")
	req.Header.Set("Referer", "https://data.eastmoney.com/")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var payload struct {
		Data *struct {
			Diff []struct {
				Code      string  `json:"f12"`
				Name      string  `json:"f14"`
				NetInflow float64 `json:"f62"`
			} `json:"diff"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, err
	}
	if payload.Data == nil || len(payload.Data.Diff) == 0 {
		return nil, fmt.Errorf("东财板块资金返回为空")
	}
	out := make([]SectorFlow, 0, len(payload.Data.Diff))
	for _, d := range payload.Data.Diff {
		out = append(out, SectorFlow{
			Code:      d.Code,
			Name:      d.Name,
			NetInflow: d.NetInflow / 1e8,
			Kind:      kind,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].NetInflow > out[j].NetInflow })
	return out, nil
}

// LiquidETFUniverse lists major liquid A-share/cross-border ETFs for fast, unthrottled Tencent batch quotes.
var LiquidETFUniverse = []string{
	"sh510300", "sh510050", "sh510500", "sh512100", "sh588000", "sz159915",
	"sh513180", "sh513050", "sh513100", "sh513500", "sh518880", "sh510880",
	"sh512480", "sh512880", "sh512010", "sh512170", "sh512660", "sh512800",
	"sz159995", "sz159819", "sh515030", "sh515790", "sh512690", "sz159869",
	"sh512980", "sh562500", "sh515220", "sh516160", "sz159928", "sh512000",
}

// FetchETFRanking fetches live quotes for top liquid A-share ETFs via Tencent batch quotes
// and ranks them by daily turnover amount descending.
func FetchETFRanking(ctx context.Context, client *http.Client, limit int) ([]ETFRankItem, error) {
	quotes, err := FetchTencentQuotes(ctx, client, LiquidETFUniverse)
	if err != nil {
		return nil, err
	}
	out := make([]ETFRankItem, 0, len(quotes))
	for _, sym := range LiquidETFUniverse {
		q, ok := quotes[sym]
		if !ok || q.Price <= 0 {
			continue
		}
		out = append(out, ETFRankItem{
			Symbol:    sym,
			Name:      q.Name,
			Price:     q.Price,
			ChangePct: q.ChangePct,
			Amount:    q.Amount / 10000.0, // Tencent CN amount is in 万元 -> 亿元
			Turnover:  q.Turnover,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Amount > out[j].Amount })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// Telegraph returns cached 7x24 CLS/Sina telegraph news.
func (s *Service) Telegraph(ctx context.Context, count int) ([]TelegraphItem, error) {
	key := fmt.Sprintf("cls:%d", count)
	if v, ok := s.getCache(key); ok {
		return v.([]TelegraphItem), nil
	}
	items, err := FetchCLSTelegraph(ctx, s.client, count)
	if err != nil {
		return nil, err
	}
	s.setCache(key, items, 30*time.Second)
	return items, nil
}

// SectorFlow returns cached industry or concept capital flow.
func (s *Service) SectorFlow(ctx context.Context, kind string) ([]SectorFlow, error) {
	key := "sectorflow:" + kind
	if v, ok := s.getCache(key); ok {
		return v.([]SectorFlow), nil
	}
	items, err := FetchSectorFundFlow(ctx, s.client, kind)
	if err != nil {
		return nil, err
	}
	s.setCache(key, items, 60*time.Second)
	return items, nil
}

// ETFRanking returns cached listed ETF ranking.
func (s *Service) ETFRanking(ctx context.Context, limit int) ([]ETFRankItem, error) {
	key := fmt.Sprintf("etf:%d", limit)
	if v, ok := s.getCache(key); ok {
		return v.([]ETFRankItem), nil
	}
	items, err := FetchETFRanking(ctx, s.client, limit)
	if err != nil {
		return nil, err
	}
	s.setCache(key, items, 30*time.Second)
	return items, nil
}
