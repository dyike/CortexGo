package livetrade

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/dyike/CortexGo/internal/config"
	"github.com/dyike/CortexGo/internal/market"
)

const (
	maxAutoWatchlistSize    = 14
	sentimentRefreshCadence = 30 * time.Minute
)

// SentimentPick is a tape-verified US stock/ETF opportunity derived from real-time news sentiment.
type SentimentPick struct {
	Symbol         string          `json:"symbol"`
	Direction      string          `json:"direction"` // "BULLISH" | "BEARISH" | "HEDGE"
	SentimentScore float64         `json:"sentiment_score"`
	TapeScore      float64         `json:"tape_score"`
	CompositeScore float64         `json:"composite_score"`
	Catalyst       string          `json:"catalyst"`
	NewsTime       string          `json:"news_time"`
	Last           decimal.Decimal `json:"last"`
	ChangePct      float64         `json:"change_pct"`
	RelVsQQQ       float64         `json:"rel_vs_qqq"`
	TurnoverUSD    float64         `json:"turnover_usd"`
	Tag            string          `json:"tag"`
	Promoted       bool            `json:"promoted"`
}

// SentimentReport captures the latest automated news-sentiment scan & auto-selection run.
type SentimentReport struct {
	UpdatedAt       time.Time       `json:"updated_at"`
	MarketRegime    string          `json:"market_regime"`
	Summary         string          `json:"summary"`
	NewsCount       int             `json:"news_count"`
	Picks           []SentimentPick `json:"picks"`
	PromotedSymbols []string        `json:"promoted_symbols"`
}

// NewsProvider abstracts breaking 7x24 financial news fetching for testability.
type NewsProvider interface {
	Telegraph(ctx context.Context, count int) ([]market.TelegraphItem, error)
}

// RunSentimentSelection fetches breaking 7x24 financial news, extracts US equity/ETF catalysts
// with AI, verifies live price/liquidity/relative-strength on Longbridge, and optionally
// promotes top confirmed bullish/hedge picks into the live watchlist & subscription stream.
func (e *Engine) RunSentimentSelection(ctx context.Context, autoPromote bool) (SentimentReport, error) {
	var newsProv NewsProvider
	if e.newsProvider != nil {
		newsProv = e.newsProvider
	} else if e.marketSvc != nil {
		newsProv = e.marketSvc
	}
	if newsProv == nil {
		return SentimentReport{}, fmt.Errorf("未配置舆情资讯数据源")
	}

	sentProv, ok := e.sentimentClient.(SentimentProvider)
	if !ok || sentProv == nil {
		if sp, ok2 := e.aiClient.(SentimentProvider); ok2 && sp != nil {
			sentProv = sp
		}
	}
	if sentProv == nil {
		return SentimentReport{}, fmt.Errorf("当前 AI 客户端不支持舆情结构化选股")
	}

	newsCtx, cancelNews := context.WithTimeout(ctx, 12*time.Second)
	headlines, err := newsProv.Telegraph(newsCtx, 30)
	cancelNews()
	if err != nil {
		return SentimentReport{}, fmt.Errorf("拉取 7x24 财经快讯失败: %w", err)
	}
	if len(headlines) == 0 {
		return SentimentReport{}, fmt.Errorf("当前未拉取到最新财经快讯")
	}

	var sb strings.Builder
	for i, h := range headlines {
		if i >= 25 {
			break
		}
		text := strings.TrimSpace(h.Content)
		if text == "" {
			text = strings.TrimSpace(h.Title)
		}
		r := []rune(text)
		if len(r) > 140 {
			text = string(r[:140]) + "…"
		}
		sb.WriteString(fmt.Sprintf("%d. [%s][%s] %s\n", i+1, h.Time, h.Source, text))
	}

	activeMkt := e.activeMarket(e.now())
	isHK := config.IsHKMarket(activeMkt)
	snap := e.SnapshotState()
	benchChg := 0.0
	if bq, ok := snap.Quotes[snap.BenchmarkSymbol]; ok && bq.Last.IsPositive() {
		benchChg = bq.ChangePct()
	}

	sysPrompt := `你是资深美股事件驱动量化分析师。你的任务是从 7x24 实时财经快讯中筛选出**直接影响美股上市公司或高流动性美股 ETF** 的舆情催化，输出结构化选股列表。
规则：
1. 只输出真实、高流动性、可在美股交易的代码（纯大写字母，如 GOOGL、GM、XLE、XOM、CVX、OXY、USO、GLD、TLT、TSLA、NVDA、AVAV、MSTR、COIN、PSQ 等）；忽略纯 A 股/港股且无美股映射的新闻。
2. 严禁混淆相近或单字母代码：例如西方石油是 OXY、原油 ETF 是 USO/XLE（O 是房地产信托 Realty Income，不是石油股）；AT&T 是 T、福特是 F。若不确定准确代码，宁可不输出。
3. 明确区分方向：
   - BULLISH：个股合作、财报/订单/政策利好、板块资金催化；
   - HEDGE：地缘冲突升级、宏观数据爆冷引发避险（如原油能源 XLE/XOM/USO、黄金 GLD、美债 TLT、纳指反向 PSQ）；
   - BEARISH：监管处罚、诉讼、调查、业绩预警等利空（供交易员避雷，不用于做多）。
4. 严禁臆造新闻中不存在的催化；最多输出 8 个关联度最高的标的，并给出 0-100 的舆情强度分。`
	userPrompt := fmt.Sprintf("当前大盘基准 %s 日内涨跌幅约 %+.2f%%。\n以下是最新 7x24 财经快讯：\n%s\n请提炼当前美股舆情主线与关联美股标的。",
		market.DisplayCode(snap.BenchmarkSymbol), benchChg, sb.String())

	if isHK {
		sysPrompt = `你是资深港股（HKEX）事件驱动量化分析师。你的任务是从 7x24 实时财经快讯中筛选出**直接影响港股上市公司或高流动性港股 ETF** 的舆情催化，输出结构化选股列表。
规则：
1. 只输出真实、高流动性、可在香港联交所交易的 5 位数字代码（如 00700 腾讯、09988 阿里、03690 美团、01810 小米、00981 中芯国际、01211 比亚迪、02015 理想、00883 中海油、00857 中石油、01088 中国神华、02318 中国平安、00388 港交所、02800 盈富基金、03033 南方恒生科技、07226 两倍看多恒科、07552 两倍看空恒科）。
2. 明确区分方向：
   - BULLISH：个股利好、政策/产业催化、业绩/订单/南向资金受益；
   - HEDGE：避险或大盘走弱受益（如石油煤炭 00883/00857/01088、高股息防御、反向 ETF 07552/07500）；
   - BEARISH：监管处罚、配售减持、业绩预警、诉讼或重大利空（供交易员避雷，不用于做多）。
3. 严禁臆造新闻中不存在的催化，最多输出 8 个关联度最高的港股标的，并给出 0-100 的舆情强度分。`
		userPrompt = fmt.Sprintf("当前港股基准 %s 日内涨跌幅约 %+.2f%%。\n以下是最新 7x24 财经快讯：\n%s\n请提炼当前港股舆情主线与关联港股标的（symbol 请输出 5 位数字代码如 00700）。",
			market.DisplayCode(snap.BenchmarkSymbol), benchChg, sb.String())
	}

	aiCtx, cancelAI := context.WithTimeout(ctx, 45*time.Second)
	ext, err := sentProv.ExtractSentiment(aiCtx, sysPrompt, userPrompt)
	cancelAI()
	if err != nil {
		return SentimentReport{}, err
	}

	// Normalize & deduplicate extracted tickers for active market (US or HK)
	seen := make(map[string]bool)
	rawByCanon := make(map[string]SentimentPickRaw)
	symsToQuote := []string{snap.BenchmarkSymbol}
	for _, p := range ext.Picks {
		rawSym := strings.ToUpper(strings.TrimSpace(p.Symbol))
		if rawSym == "" || len(rawSym) > 10 {
			continue
		}
		var canon string
		mkt := market.MarketUS
		if isHK {
			clean := strings.TrimSuffix(strings.TrimPrefix(rawSym, "HK"), ".HK")
			digitsOnly := clean != "" && len(clean) <= 5
			for _, ch := range clean {
				if ch < '0' || ch > '9' {
					digitsOnly = false
					break
				}
			}
			if !digitsOnly {
				continue
			}
			canon, mkt = market.NormalizeSymbol(clean + ".HK")
			if canon == "" || mkt != market.MarketHK {
				continue
			}
		} else {
			if len(rawSym) > 6 {
				continue
			}
			valid := true
			for _, ch := range rawSym {
				if ch < 'A' || ch > 'Z' {
					valid = false
					break
				}
			}
			if !valid {
				continue
			}
			canon, mkt = market.NormalizeSymbol(rawSym)
			if canon == "" || mkt != market.MarketUS {
				continue
			}
		}
		if seen[canon] {
			continue
		}
		seen[canon] = true
		p.Symbol = canon
		p.Direction = strings.ToUpper(strings.TrimSpace(p.Direction))
		rawByCanon[canon] = p
		symsToQuote = append(symsToQuote, canon)
	}

	// Tape verification via Longbridge batch quotes (fallback to free marketSvc)
	quoteMap := make(map[string]QuoteSnapshot, len(symsToQuote))
	if bp, ok := e.feed.(QuoteBatchProvider); ok && e.feed != nil && e.feed.Status().Connected {
		qCtx, qCancel := context.WithTimeout(ctx, 10*time.Second)
		if qs, qErr := bp.FetchBatchQuotes(qCtx, symsToQuote); qErr == nil {
			for _, q := range qs {
				quoteMap[q.Symbol] = q
			}
		}
		qCancel()
	}
	if len(quoteMap) <= 1 && e.marketSvc != nil {
		qCtx, qCancel := context.WithTimeout(ctx, 10*time.Second)
		if mqs, qErr := e.marketSvc.Quotes(qCtx, symsToQuote); qErr == nil {
			now := e.now()
			for _, mq := range mqs {
				if mq.Price <= 0 {
					continue
				}
				c, _ := market.NormalizeSymbol(mq.Symbol)
				quoteMap[c] = QuoteSnapshot{
					Symbol:     c,
					Last:       decimal.NewFromFloat(mq.Price),
					PrevClose:  decimal.NewFromFloat(mq.PrevClose),
					High:       decimal.NewFromFloat(mq.High),
					Low:        decimal.NewFromFloat(mq.Low),
					Volume:     int64(mq.Volume),
					Turnover:   decimal.NewFromFloat(mq.Amount),
					QuoteTime:  now,
					ReceivedAt: now,
				}
			}
		}
		qCancel()
	}

	if bq, ok := quoteMap[snap.BenchmarkSymbol]; ok && bq.Last.IsPositive() {
		benchChg = bq.ChangePct()
	}

	now := e.now()
	picks := make([]SentimentPick, 0, len(rawByCanon))
	for canon, raw := range rawByCanon {
		q, hasQ := quoteMap[canon]
		if !hasQ || !q.Last.IsPositive() {
			continue
		}
		chg := q.ChangePct()
		rel := chg - benchChg
		turnF, _ := q.Turnover.Float64()
		lastF, _ := q.Last.Float64()
		if turnF <= 0 && q.Volume > 0 {
			turnF = float64(q.Volume) * lastF
		}
		// Reject illiquid penny/micro-cap noise (< $3M turnover when reported)
		if turnF > 0 && turnF < 3e6 {
			continue
		}

		sentScore := clampScore(raw.SentimentScore)
		tapeScore := 50.0
		tag := "舆情观察"

		switch raw.Direction {
		case "BEARISH":
			// Bearish picks are kept as risk alerts for the AI trader, not buy candidates
			tapeScore = clampScore(50 - chg*6)
			tag = "舆情利空"
		case "HEDGE":
			tapeScore = clampScore(55 + rel*5 + math.Max(0, chg)*4)
			if chg > 0 && rel > 0.5 {
				tag = "避险共振"
			} else {
				tag = "避险观察"
			}
		default: // BULLISH
			tapeScore = clampScore(50 + rel*6 + chg*3)
			if chg >= 0 && rel >= 0.5 {
				tag = "舆情共振"
			} else if chg < -1.5 {
				// Price strongly disagrees with positive news ("sell the news") -> demote
				tapeScore = math.Min(tapeScore, 32)
				tag = "利好分歧"
			} else {
				tag = "舆情催化"
			}
		}

		comp := finiteOrZero(clampScore(sentScore*0.55 + tapeScore*0.45))
		picks = append(picks, SentimentPick{
			Symbol:         canon,
			Direction:      raw.Direction,
			SentimentScore: finiteOrZero(sentScore),
			TapeScore:      finiteOrZero(tapeScore),
			CompositeScore: comp,
			Catalyst:       strings.TrimSpace(raw.Catalyst),
			NewsTime:       strings.TrimSpace(raw.NewsTime),
			Last:           q.Last,
			ChangePct:      finiteOrZero(chg),
			RelVsQQQ:       finiteOrZero(rel),
			TurnoverUSD:    turnF,
			Tag:            tag,
		})
	}

	sort.SliceStable(picks, func(i, j int) bool {
		// Put actionable BULLISH/HEDGE confirmed picks above BEARISH warnings
		bi := picks[i].Direction == "BEARISH"
		bj := picks[j].Direction == "BEARISH"
		if bi != bj {
			return !bi
		}
		return picks[i].CompositeScore > picks[j].CompositeScore
	})

	// Auto-promote top confirmed BULLISH / HEDGE picks into active LiveWatchlist (max 2 per scan)
	var promoted []string
	if autoPromote {
		cfg := e.cfgMgr.Get()
		activeWatch := cfg.WatchlistFor(activeMkt)
		watchSet := make(map[string]bool, len(activeWatch))
		for _, s := range activeWatch {
			c, _ := market.NormalizeSymbol(s)
			watchSet[c] = true
		}
		heldSet := make(map[string]bool, len(snap.Positions))
		for _, p := range snap.Positions {
			heldSet[p.Symbol] = true
		}
		coreList := config.DefaultLiveWatchlist()
		if isHK {
			coreList = config.DefaultHKLiveWatchlist()
		}
		coreSet := make(map[string]bool, len(coreList))
		for _, s := range coreList {
			c, _ := market.NormalizeSymbol(s)
			coreSet[c] = true
		}

		for i := range picks {
			if len(promoted) >= 2 {
				break
			}
			pk := &picks[i]
			if pk.Direction == "BEARISH" || watchSet[pk.Symbol] {
				continue
			}
			// Guard against LLM hallucinating single-letter tickers (e.g. "O" REIT confused with oil/OXY)
			if len(market.DisplayCode(pk.Symbol)) < 2 {
				continue
			}
			if pk.CompositeScore < 68 || pk.Tag == "利好分歧" {
				continue
			}
			if pk.TurnoverUSD > 0 && pk.TurnoverUSD < 1e7 {
				continue
			}
			// Keep watchlist compact (<= maxAutoWatchlistSize) by rotating out oldest non-core, non-held symbol
			if len(watchSet) >= maxAutoWatchlistSize {
				e.pruneOneNonCoreWatchSymbol(coreSet, heldSet, promoted)
			}
			if err := e.AddWatchSymbol(pk.Symbol); err == nil {
				pk.Promoted = true
				watchSet[pk.Symbol] = true
				promoted = append(promoted, pk.Symbol)
			}
		}
	}

	report := SentimentReport{
		UpdatedAt:       now,
		MarketRegime:    ext.MarketRegime,
		Summary:         strings.TrimSpace(ext.Summary),
		NewsCount:       len(headlines),
		Picks:           picks,
		PromotedSymbols: promoted,
	}

	// Merge sentiment picks to the top of Discoveries so the UI shows catalyst-driven picks immediately
	watchSetNow := make(map[string]bool)
	for _, s := range e.cfgMgr.Get().WatchlistFor(activeMkt) {
		c, _ := market.NormalizeSymbol(s)
		watchSetNow[c] = true
	}
	merged := make([]DiscoveredStock, 0, len(picks)+8)
	mergedSeen := make(map[string]bool)
	for _, pk := range picks {
		if pk.Direction == "BEARISH" {
			continue
		}
		mergedSeen[pk.Symbol] = true
		merged = append(merged, DiscoveredStock{
			Symbol:      pk.Symbol,
			Name:        LookupSymbolName(pk.Symbol),
			Last:        pk.Last,
			ChangePct:   pk.ChangePct,
			RelVsQQQ:    pk.RelVsQQQ,
			TurnoverUSD: pk.TurnoverUSD,
			Score:       pk.CompositeScore,
			Tag:         pk.Tag,
			Reason:      pk.Catalyst,
			InWatchlist: watchSetNow[pk.Symbol],
			ScannedAt:   now,
		})
	}
	e.mu.Lock()
	if e.discoveriesByMkt == nil {
		e.discoveriesByMkt = make(map[string][]DiscoveredStock)
	}
	if e.sentimentByMkt == nil {
		e.sentimentByMkt = make(map[string]SentimentReport)
	}
	for _, prev := range e.discoveriesByMkt[activeMkt] {
		if !mergedSeen[prev.Symbol] && len(merged) < 12 {
			prev.InWatchlist = watchSetNow[prev.Symbol]
			merged = append(merged, prev)
		}
	}
	e.sentimentByMkt[activeMkt] = report
	e.discoveriesByMkt[activeMkt] = merged
	e.mu.Unlock()
	e.notify()

	return report, nil
}

func (e *Engine) pruneOneNonCoreWatchSymbol(coreSet, heldSet map[string]bool, keep []string) {
	keepSet := make(map[string]bool, len(keep))
	for _, s := range keep {
		keepSet[s] = true
	}
	cfg := e.cfgMgr.Get()
	for _, s := range cfg.WatchlistFor(e.activeMarket(e.now())) {
		c, _ := market.NormalizeSymbol(s)
		if !coreSet[c] && !heldSet[c] && !keepSet[c] {
			_ = e.RemoveWatchSymbol(c)
			return
		}
	}
}
