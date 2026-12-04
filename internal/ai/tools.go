package ai

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/openmodu/modu/pkg/types"

	"github.com/dyike/CortexGo/internal/indicator"
	"github.com/dyike/CortexGo/internal/market"
	"github.com/dyike/CortexGo/internal/storage"
)

// BuildStockTools constructs the built-in modu tools for DeepSeek stock research.
func BuildStockTools(marketSvc *market.Service, db *storage.DB) []types.Tool {
	return []types.Tool{
		&quoteTool{marketSvc: marketSvc},
		&klineTechTool{marketSvc: marketSvc},
		&searchStockTool{marketSvc: marketSvc},
		&indicesTool{marketSvc: marketSvc},
		&watchlistTool{marketSvc: marketSvc, db: db},
		&newsTool{marketSvc: marketSvc},
		&sectorFlowTool{marketSvc: marketSvc},
		&shareholderTool{marketSvc: marketSvc},
		&futuresPolicyTool{marketSvc: marketSvc},
		&knowledgeSearchTool{db: db},
		&saveRecommendTool{db: db},
		&marketBreadthTool{marketSvc: marketSvc},
		&fundamentalCheckTool{marketSvc: marketSvc},
		&portfolioStatusTool{marketSvc: marketSvc, db: db},
		&positionSizeTool{db: db},
	}
}

func textResult(s string) types.ToolResult {
	return types.ToolResult{
		Content: []types.ContentBlock{&types.TextContent{Type: "text", Text: s}},
	}
}

// --- 1. get_stock_quote ---

type quoteTool struct {
	marketSvc *market.Service
}

func (t *quoteTool) Name() string  { return "get_stock_quote" }
func (t *quoteTool) Label() string { return "实时行情" }
func (t *quoteTool) Description() string {
	return "获取一只或多只股票/ETF（支持A股、港股、美股）的最新实时报价、涨跌幅、成交额、换手率、市盈率与总市值。"
}
func (t *quoteTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"symbols": map[string]any{
				"type":        "string",
				"description": "逗号分隔的股票代码，例如 'sh600519,hk00700,usNVDA' 或 '600519'",
			},
		},
		"required": []string{"symbols"},
	}
}
func (t *quoteTool) Execute(ctx context.Context, _ string, args map[string]any, _ types.ToolUpdateCallback) (types.ToolResult, error) {
	raw, _ := args["symbols"].(string)
	parts := strings.Split(raw, ",")
	syms := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			canon, _ := market.NormalizeSymbol(s)
			syms = append(syms, canon)
		}
	}
	if len(syms) == 0 {
		return textResult("未提供有效的股票代码"), nil
	}
	quotes, err := t.marketSvc.Quotes(ctx, syms)
	if err != nil {
		return textResult("获取行情失败: " + err.Error()), nil
	}
	var sb strings.Builder
	for _, sym := range syms {
		q, ok := quotes[sym]
		if !ok {
			sb.WriteString(fmt.Sprintf("- %s: 未找到行情\n", sym))
			continue
		}
		sb.WriteString(fmt.Sprintf(
			"- %s (%s, %s): 现价 %.2f, 涨跌 %+.2f (%+.2f%%), 今开 %.2f, 最高 %.2f, 最低 %.2f, 昨收 %.2f, 换手 %.2f%%, PE %.2f\n",
			q.Name, market.DisplayCode(q.Symbol), q.Market,
			q.Price, q.Change, q.ChangePct, q.Open, q.High, q.Low, q.PrevClose, q.Turnover, q.PE,
		))
	}
	return textResult(sb.String()), nil
}

// --- 2. get_kline_technicals ---

type klineTechTool struct {
	marketSvc *market.Service
}

func (t *klineTechTool) Name() string  { return "get_kline_technicals" }
func (t *klineTechTool) Label() string { return "K线与技术指标" }
func (t *klineTechTool) Description() string {
	return "获取指定股票/ETF 的近期 K 线及完整技术指标（MA5/10/20/60、布林带 BOLL、MACD、KDJ、RSI、多指标共振买卖信号）。"
}
func (t *klineTechTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"symbol": map[string]any{
				"type":        "string",
				"description": "股票代码，例如 sh600519, hk00700, usNVDA",
			},
			"period": map[string]any{
				"type":        "string",
				"enum":        []string{"day", "week", "60m"},
				"description": "K线周期，默认 day",
			},
		},
		"required": []string{"symbol"},
	}
}
func (t *klineTechTool) Execute(ctx context.Context, _ string, args map[string]any, _ types.ToolUpdateCallback) (types.ToolResult, error) {
	rawSym, _ := args["symbol"].(string)
	canon, _ := market.NormalizeSymbol(rawSym)
	if canon == "" {
		return textResult("请提供有效的股票代码"), nil
	}
	period := market.PeriodDay
	if p, ok := args["period"].(string); ok && p != "" {
		period = market.Period(p)
	}
	bars, err := t.marketSvc.KLine(ctx, canon, period, market.AdjustQFQ, 120)
	if err != nil {
		return textResult("获取K线失败: " + err.Error()), nil
	}
	if len(bars) == 0 {
		return textResult("暂无K线数据"), nil
	}
	ind := indicator.Compute(bars)
	last := len(bars) - 1
	b := bars[last]

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("标的 %s (%s 周期, 前复权, 最新 %s):\n", market.DisplayCode(canon), period, b.Time))
	sb.WriteString(fmt.Sprintf("最新K线: 开 %.2f / 高 %.2f / 低 %.2f / 收 %.2f (%+.2f%%) / 量 %.0f\n", b.Open, b.High, b.Low, b.Close, b.ChangePct, b.Volume))
	sb.WriteString(fmt.Sprintf("均线: MA5=%s, MA10=%s, MA20=%s, MA60=%s\n", fmtNaN(ind.MA5[last]), fmtNaN(ind.MA10[last]), fmtNaN(ind.MA20[last]), fmtNaN(ind.MA60[last])))
	sb.WriteString(fmt.Sprintf("布林带: UPPER=%s, MID=%s, LOWER=%s\n", fmtNaN(ind.BollUpper[last]), fmtNaN(ind.BollMid[last]), fmtNaN(ind.BollLower[last])))
	sb.WriteString(fmt.Sprintf("MACD: DIF=%.3f, DEA=%.3f, HIST=%.3f\n", ind.DIF[last], ind.DEA[last], ind.MACDHist[last]))
	sb.WriteString(fmt.Sprintf("KDJ: K=%.2f, D=%.2f, J=%.2f\n", ind.K[last], ind.D[last], ind.J[last]))
	sb.WriteString(fmt.Sprintf("RSI: RSI6=%s, RSI12=%s, RSI24=%s\n", fmtNaN(ind.RSI6[last]), fmtNaN(ind.RSI12[last]), fmtNaN(ind.RSI24[last])))

	// Recent signals
	if len(ind.Signals) > 0 {
		sb.WriteString("近期多指标共振信号:\n")
		startSig := max(0, len(ind.Signals)-5)
		for _, sig := range ind.Signals[startSig:] {
			sb.WriteString(fmt.Sprintf("  - %s [%s] %s (收盘 %.2f, 强度 %d)\n", bars[sig.Index].Time, sig.Label, sig.Reason, bars[sig.Index].Close, sig.Score))
		}
	}

	// Last 8 bars table
	sb.WriteString("最近8根K线:\n")
	startBar := max(0, len(bars)-8)
	for _, bar := range bars[startBar:] {
		sb.WriteString(fmt.Sprintf("  %s | O:%.2f H:%.2f L:%.2f C:%.2f (%+.2f%%)\n", bar.Time, bar.Open, bar.High, bar.Low, bar.Close, bar.ChangePct))
	}
	return textResult(sb.String()), nil
}

// --- 3. search_stocks ---

type searchStockTool struct {
	marketSvc *market.Service
}

func (t *searchStockTool) Name() string  { return "search_stocks" }
func (t *searchStockTool) Label() string { return "搜索股票" }
func (t *searchStockTool) Description() string {
	return "按中文名称、代码或拼音首字母搜索 A股、港股、美股或 ETF，返回规范股票代码。"
}
func (t *searchStockTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"query": map[string]any{"type": "string", "description": "股票名称、代码或拼音，如 '茅台'、'gzmt'、'NVDA'"},
		},
		"required": []string{"query"},
	}
}
func (t *searchStockTool) Execute(ctx context.Context, _ string, args map[string]any, _ types.ToolUpdateCallback) (types.ToolResult, error) {
	q, _ := args["query"].(string)
	res, err := t.marketSvc.Search(ctx, q)
	if err != nil {
		return textResult("搜索失败: " + err.Error()), nil
	}
	if len(res) == 0 {
		return textResult("未搜索到相关标的"), nil
	}
	var sb strings.Builder
	for i, r := range res {
		if i >= 8 {
			break
		}
		sb.WriteString(fmt.Sprintf("- %s | 代码: %s (%s) | 市场: %s\n", r.Name, r.Symbol, market.DisplayCode(r.Symbol), r.Market))
	}
	return textResult(sb.String()), nil
}

// --- 4. get_market_indices ---

type indicesTool struct {
	marketSvc *market.Service
}

func (t *indicesTool) Name() string  { return "get_market_indices" }
func (t *indicesTool) Label() string { return "大盘指数" }
func (t *indicesTool) Description() string {
	return "获取上证指数、深证成指、创业板指、恒生指数、纳斯达克指数的最新行情及当前交易时段状态。"
}
func (t *indicesTool) Parameters() any {
	return map[string]any{"type": "object", "properties": map[string]any{}}
}
func (t *indicesTool) Execute(ctx context.Context, _ string, _ map[string]any, _ types.ToolUpdateCallback) (types.ToolResult, error) {
	idx, err := t.marketSvc.Indices(ctx)
	if err != nil {
		return textResult("获取大盘指数失败: " + err.Error()), nil
	}
	var sb strings.Builder
	sb.WriteString("市场状态: " + market.MarketStatusSummary(time.Now()) + "\n")
	for _, q := range idx {
		sb.WriteString(fmt.Sprintf("- %s (%s): %.2f (%+.2f%%)\n", q.Name, market.DisplayCode(q.Symbol), q.Price, q.ChangePct))
	}
	return textResult(sb.String()), nil
}

// --- 5. get_watchlist ---

type watchlistTool struct {
	marketSvc *market.Service
	db        *storage.DB
}

func (t *watchlistTool) Name() string  { return "get_watchlist" }
func (t *watchlistTool) Label() string { return "自选股列表" }
func (t *watchlistTool) Description() string {
	return "获取用户当前的自选股列表及每只标的的最新实时价格与涨跌幅。仅当用户明确询问自己的自选股、持仓或要求结合自选池评估时才调用；解读一般财经快讯、宏观政策或单只个股时不要调用。"
}
func (t *watchlistTool) Parameters() any {
	return map[string]any{"type": "object", "properties": map[string]any{}}
}
func (t *watchlistTool) Execute(ctx context.Context, _ string, _ map[string]any, _ types.ToolUpdateCallback) (types.ToolResult, error) {
	items, err := t.db.ListWatchlist()
	if err != nil {
		return textResult("读取自选股失败: " + err.Error()), nil
	}
	if len(items) == 0 {
		return textResult("用户当前自选股为空"), nil
	}
	syms := make([]string, len(items))
	for i, it := range items {
		syms[i] = it.Symbol
	}
	quotes, _ := t.marketSvc.Quotes(ctx, syms)
	var sb strings.Builder
	for _, it := range items {
		if q, ok := quotes[it.Symbol]; ok && q.Price > 0 {
			sb.WriteString(fmt.Sprintf("- %s (%s, %s): 现价 %.2f (%+.2f%%)\n", q.Name, market.DisplayCode(it.Symbol), it.Market, q.Price, q.ChangePct))
		} else {
			sb.WriteString(fmt.Sprintf("- %s (%s, %s)\n", it.Name, market.DisplayCode(it.Symbol), it.Market))
		}
	}
	return textResult(sb.String()), nil
}

// --- 6. get_market_news ---

type newsTool struct {
	marketSvc *market.Service
}

func (t *newsTool) Name() string  { return "get_market_news" }
func (t *newsTool) Label() string { return "财经快讯" }
func (t *newsTool) Description() string {
	return "获取财联社最新 7×24 财经快讯电报，用于了解当日政策、行业催化与突发事件。"
}
func (t *newsTool) Parameters() any {
	return map[string]any{"type": "object", "properties": map[string]any{}}
}
func (t *newsTool) Execute(ctx context.Context, _ string, _ map[string]any, _ types.ToolUpdateCallback) (types.ToolResult, error) {
	items, err := t.marketSvc.Telegraph(ctx, 12)
	if err != nil {
		return textResult("获取财经快讯失败: " + err.Error()), nil
	}
	var sb strings.Builder
	for _, it := range items {
		sb.WriteString(fmt.Sprintf("- [%s] %s\n", it.Time, it.Content))
	}
	return textResult(sb.String()), nil
}

// --- 7. get_sector_flow ---

type sectorFlowTool struct {
	marketSvc *market.Service
}

func (t *sectorFlowTool) Name() string  { return "get_sector_flow" }
func (t *sectorFlowTool) Label() string { return "板块资金流向" }
func (t *sectorFlowTool) Description() string {
	return "获取当日 A 股行业或概念板块的主力资金净流入 Top 5 与净流出 Top 5。"
}
func (t *sectorFlowTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"kind": map[string]any{
				"type":        "string",
				"enum":        []string{"industry", "concept"},
				"description": "行业板块 industry 或概念板块 concept，默认 industry",
			},
		},
	}
}
func (t *sectorFlowTool) Execute(ctx context.Context, _ string, args map[string]any, _ types.ToolUpdateCallback) (types.ToolResult, error) {
	kind, _ := args["kind"].(string)
	if kind != "concept" {
		kind = "industry"
	}
	list, err := t.marketSvc.SectorFlow(ctx, kind)
	if err != nil {
		return textResult("获取板块资金失败: " + err.Error()), nil
	}
	if len(list) == 0 {
		return textResult("暂无板块资金数据"), nil
	}
	var sb strings.Builder
	sb.WriteString("净流入 Top 5:\n")
	for i := 0; i < min(5, len(list)); i++ {
		s := list[i]
		sb.WriteString(fmt.Sprintf("- %s: 净流入 %+.2f亿, 涨跌 %+.2f%%, 领涨 %s\n", s.Name, s.NetInflow, s.ChangePct, s.LeaderName))
	}
	sb.WriteString("净流出 Top 5:\n")
	for i := len(list) - 1; i >= max(0, len(list)-5); i-- {
		s := list[i]
		sb.WriteString(fmt.Sprintf("- %s: 净流入 %+.2f亿, 涨跌 %+.2f%%\n", s.Name, s.NetInflow, s.ChangePct))
	}
	return textResult(sb.String()), nil
}

// --- 8. get_shareholder_chips ---

type shareholderTool struct {
	marketSvc *market.Service
}

func (t *shareholderTool) Name() string  { return "get_shareholder_chips" }
func (t *shareholderTool) Label() string { return "股东户数与筹码" }
func (t *shareholderTool) Description() string {
	return "获取 A 股最新报告期的股东户数、环比变化与筹码集中度评估。"
}
func (t *shareholderTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"symbol": map[string]any{"type": "string", "description": "A股代码，如 sh600519"},
		},
		"required": []string{"symbol"},
	}
}
func (t *shareholderTool) Execute(ctx context.Context, _ string, args map[string]any, _ types.ToolUpdateCallback) (types.ToolResult, error) {
	sym, _ := args["symbol"].(string)
	info, err := t.marketSvc.ShareholderChips(ctx, sym)
	if err != nil {
		return textResult("获取股东户数失败: " + err.Error()), nil
	}
	return textResult(fmt.Sprintf("%s 截至 %s: 股东户数 %d 户, 较上期环比 %+.2f%%, 筹码状态: %s",
		market.DisplayCode(info.Symbol), info.ReportDate, info.HolderCount, info.ChangePct, info.Concentration)), nil
}

// --- 9. get_futures_and_policy ---

type futuresPolicyTool struct {
	marketSvc *market.Service
}

func (t *futuresPolicyTool) Name() string  { return "get_futures_and_policy" }
func (t *futuresPolicyTool) Label() string { return "期指与政策日历" }
func (t *futuresPolicyTool) Description() string {
	return "获取 IF/IH/IC/IM 股指期货主力贴水/升水概况以及当日部委政策与宏观日历。"
}
func (t *futuresPolicyTool) Parameters() any {
	return map[string]any{"type": "object", "properties": map[string]any{}}
}
func (t *futuresPolicyTool) Execute(ctx context.Context, _ string, _ map[string]any, _ types.ToolUpdateCallback) (types.ToolResult, error) {
	futs, _ := t.marketSvc.IndexFutures(ctx)
	pols, _ := t.marketSvc.PolicyAndCalendar(ctx)
	var sb strings.Builder
	sb.WriteString("股指期货 vs 现货基差:\n")
	for _, f := range futs {
		sb.WriteString(fmt.Sprintf("- %s: %.2f (%+.2f%%), 现货 %.2f, 基差 %+.2f\n", f.Name, f.Price, f.ChangePct, f.SpotPrice, f.Basis))
	}
	sb.WriteString("最新政策与宏观日历:\n")
	for i, p := range pols {
		if i >= 6 {
			break
		}
		sb.WriteString(fmt.Sprintf("- [%s %s] %s\n", p.Time, p.Category, p.Title))
	}
	return textResult(sb.String()), nil
}

// --- 10. search_knowledge_base ---

type knowledgeSearchTool struct {
	db *storage.DB
}

func (t *knowledgeSearchTool) Name() string  { return "search_knowledge_base" }
func (t *knowledgeSearchTool) Label() string { return "知识库与长期记忆" }
func (t *knowledgeSearchTool) Description() string {
	return "检索用户本地私有知识库与长期投资记忆笔记（如交易纪律、个人复盘经验、研报摘录）。"
}
func (t *knowledgeSearchTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"query": map[string]any{"type": "string", "description": "搜索关键词，留空返回最新笔记"},
		},
	}
}
func (t *knowledgeSearchTool) Execute(_ context.Context, _ string, args map[string]any, _ types.ToolUpdateCallback) (types.ToolResult, error) {
	q, _ := args["query"].(string)
	docs, err := t.db.ListKnowledgeDocs(q, 8)
	if err != nil {
		return textResult("检索知识库失败: " + err.Error()), nil
	}
	if len(docs) == 0 {
		return textResult("本地知识库暂无匹配记录"), nil
	}
	var sb strings.Builder
	for _, d := range docs {
		sb.WriteString(fmt.Sprintf("### %s [%s]\n%s\n\n", d.Title, d.Category, d.Content))
	}
	return textResult(sb.String()), nil
}

// --- 11. save_recommendation ---

type saveRecommendTool struct {
	db *storage.DB
}

func (t *saveRecommendTool) Name() string  { return "save_recommendation" }
func (t *saveRecommendTool) Label() string { return "记录AI推荐" }
func (t *saveRecommendTool) Description() string {
	return "当给出明确个股关注/买入建议时，记录到本地推荐库以便后续自动进行 5日/10日/20日 回测统计。"
}
func (t *saveRecommendTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"symbol":       map[string]any{"type": "string", "description": "股票代码"},
			"name":         map[string]any{"type": "string", "description": "股票名称"},
			"rating":       map[string]any{"type": "string", "description": "评级：强烈关注/逢低关注/观望"},
			"entry_price":  map[string]any{"type": "number", "description": "参考入场价"},
			"target_price": map[string]any{"type": "number", "description": "目标价"},
			"stop_loss":    map[string]any{"type": "number", "description": "止损价"},
			"reason":       map[string]any{"type": "string", "description": "核心推荐理由"},
		},
		"required": []string{"symbol", "name", "rating", "reason"},
	}
}
func (t *saveRecommendTool) Execute(_ context.Context, _ string, args map[string]any, _ types.ToolUpdateCallback) (types.ToolResult, error) {
	sym, _ := args["symbol"].(string)
	canon, _ := market.NormalizeSymbol(sym)
	name, _ := args["name"].(string)
	rating, _ := args["rating"].(string)
	reason, _ := args["reason"].(string)
	entry, _ := args["entry_price"].(float64)
	target, _ := args["target_price"].(float64)
	stop, _ := args["stop_loss"].(float64)

	_, err := t.db.AddRecommendation(storage.Recommendation{
		Symbol:      canon,
		Name:        name,
		Rating:      rating,
		EntryPrice:  entry,
		TargetPrice: target,
		StopLoss:    stop,
		Reason:      reason,
		Model:       "deepseek",
	})
	if err != nil {
		return textResult("记录推荐失败: " + err.Error()), nil
	}
	return textResult(fmt.Sprintf("已将 %s (%s) [%s] 记入推荐回测库", name, market.DisplayCode(canon), rating)), nil
}

func fmtNaN(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "N/A"
	}
	return fmt.Sprintf("%.2f", v)
}
