package backtest

import (
	"context"
	"fmt"
	"math"
	"strings"

	"github.com/openmodu/modu/pkg/agent"
	"github.com/openmodu/modu/pkg/types"

	"github.com/dyike/CortexGo/internal/ai"
	"github.com/dyike/CortexGo/internal/config"
	"github.com/dyike/CortexGo/internal/indicator"
	"github.com/dyike/CortexGo/internal/market"
)

// ReplayPoint records one historical anti-lookahead DeepSeek evaluation checkpoint.
type ReplayPoint struct {
	AsOfDate   string
	ClosePrice float64
	Verdict    string // "看多" | "观望" | "看空"
	Summary    string
	Return5D   float64
	Return10D  float64
	Hit        bool // true if verdict direction matched 5D actual move
}

// PromptReplayResult summarizes a DeepSeek prompt template historical replay run.
type PromptReplayResult struct {
	Symbol       string
	TemplateName string
	Points       []ReplayPoint
	HitRatePct   float64
	BullAvg5D    float64
	BullCount    int
}

// RunPromptReplay replays a DeepSeek prompt template on historical checkpoints with strict
// anti-lookahead truncation: DeepSeek ONLY sees bars[:cutoff+1] and indicators up to that date.
func RunPromptReplay(
	ctx context.Context,
	cfg config.Config,
	src KLineSource,
	symbol, templateName, templateContent string,
	checkpoints int,
	onPoint func(ReplayPoint),
) (PromptReplayResult, error) {
	model, err := ai.RegisterDeepSeek(cfg, cfg.FastModel)
	if err != nil {
		return PromptReplayResult{}, err
	}
	canon, _ := market.NormalizeSymbol(symbol)
	if canon == "" {
		return PromptReplayResult{}, fmt.Errorf("请输入有效的股票代码")
	}
	if checkpoints <= 0 || checkpoints > 6 {
		checkpoints = 4
	}

	bars, err := src.KLine(ctx, canon, market.PeriodDay, market.AdjustQFQ, 180)
	if err != nil {
		return PromptReplayResult{}, err
	}
	if len(bars) < 60 {
		return PromptReplayResult{}, fmt.Errorf("历史K线不足，无法进行历史回放")
	}

	// Pick evenly spaced historical cutoff indices leaving >= 10 bars forward to evaluate actual return
	indices := selectReplayIndices(len(bars), checkpoints)
	res := PromptReplayResult{
		Symbol:       canon,
		TemplateName: templateName,
	}

	var hits int
	var bullSum float64
	for _, cutoff := range indices {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		// STRICT ANTI-LOOKAHEAD: slice only bars up to cutoff inclusive
		hist := bars[:cutoff+1]
		ind := indicator.Compute(hist)
		b := hist[cutoff]

		snapshotPrompt := fmt.Sprintf(
			"【防未来数据历史回放 · 截至 %s】\n标的: %s\n收盘价: %.2f (当日 %+.2f%%)\n均线: MA5=%s, MA10=%s, MA20=%s\nMACD: DIF=%.3f, DEA=%.3f, HIST=%.3f\nKDJ: K=%.1f, D=%.1f, J=%.1f\nRSI6=%s\n\n【待测提示词策略】\n%s\n\n请严格仅基于上述截至 %s 的数据给出判断。第一行必须明确写出结论标签：[看多]、[观望] 或 [看空] 之一，随后用不超过 80 字说明核心依据。",
			b.Time, market.DisplayCode(canon), b.Close, b.ChangePct,
			fmtVal(ind.MA5[cutoff]), fmtVal(ind.MA10[cutoff]), fmtVal(ind.MA20[cutoff]),
			ind.DIF[cutoff], ind.DEA[cutoff], ind.MACDHist[cutoff],
			ind.K[cutoff], ind.D[cutoff], ind.J[cutoff],
			fmtVal(ind.RSI6[cutoff]), templateContent, b.Time,
		)

		ag := agent.NewAgent(types.Config{
			InitialState: &types.State{
				SystemPrompt: "你是量化投研回放评审员。严禁假设或使用截止日期之后的任何未来信息，仅依据给定行情快照给出 [看多]/[观望]/[看空] 判断。",
				Model:        model,
			},
		})
		var buf strings.Builder
		unsub := ag.Subscribe(func(ev types.Event) {
			if ev.Type == types.EventTypeMessageUpdate && ev.StreamEvent != nil && ev.StreamEvent.Type == types.EventTextDelta {
				buf.WriteString(ev.StreamEvent.Delta)
			}
		})
		err := ag.Prompt(ctx, snapshotPrompt)
		unsub()
		if err != nil {
			return res, err
		}

		raw := strings.TrimSpace(buf.String())
		verdict := parseVerdict(raw)
		summary := strings.ReplaceAll(raw, "\n", " ")
		if len([]rune(summary)) > 90 {
			summary = string([]rune(summary)[:90]) + "…"
		}

		r5 := forwardReturn(bars, cutoff, 5, b.Close)
		r10 := forwardReturn(bars, cutoff, 10, b.Close)
		hit := (verdict == "看多" && r5 > 0) || (verdict == "看空" && r5 < 0) || (verdict == "观望" && math.Abs(r5) < 2.5)
		if hit {
			hits++
		}
		if verdict == "看多" {
			res.BullCount++
			bullSum += r5
		}

		pt := ReplayPoint{
			AsOfDate:   b.Time,
			ClosePrice: b.Close,
			Verdict:    verdict,
			Summary:    summary,
			Return5D:   r5,
			Return10D:  r10,
			Hit:        hit,
		}
		res.Points = append(res.Points, pt)
		if onPoint != nil {
			onPoint(pt)
		}
	}

	if len(res.Points) > 0 {
		res.HitRatePct = float64(hits) / float64(len(res.Points)) * 100
	}
	if res.BullCount > 0 {
		res.BullAvg5D = bullSum / float64(res.BullCount)
	}
	return res, nil
}

func selectReplayIndices(totalBars, count int) []int {
	start := max(30, totalBars-count*22-12)
	end := totalBars - 11
	if end <= start {
		return []int{end}
	}
	if count == 1 {
		return []int{end}
	}
	step := (end - start) / (count - 1)
	if step < 5 {
		step = 5
	}
	var out []int
	for i := 0; i < count; i++ {
		idx := start + i*step
		if idx <= end {
			out = append(out, idx)
		}
	}
	return out
}

func parseVerdict(text string) string {
	switch {
	case strings.Contains(text, "看多") || strings.Contains(text, "买入"):
		return "看多"
	case strings.Contains(text, "看空") || strings.Contains(text, "卖出") || strings.Contains(text, "规避"):
		return "看空"
	default:
		return "观望"
	}
}

func fmtVal(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "N/A"
	}
	return fmt.Sprintf("%.2f", v)
}
