package ai

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/openmodu/modu/pkg/agent"
	"github.com/openmodu/modu/pkg/types"

	"github.com/dyike/CortexGo/internal/market"
	"github.com/dyike/CortexGo/internal/storage"
)

// DebateStages lists the ordered stages of the DeepSeek Multi-Agent Bull/Bear Debate.
var DebateStages = []string{
	"市场与技术分析",
	"多头研究员",
	"空头研究员",
	"交易策略制定",
	"风控最终裁决",
}

// RunMultiAgentDebate runs a 5-stage DeepSeek Multi-Agent research & debate workflow
// using openmodu/modu's Agent loop for each role.
func (s *Service) RunMultiAgentDebate(ctx context.Context, sessionID, modelID, symbolInput string, cb StreamCallbacks) {
	cfg := s.cfgMgr.Get()
	if modelID == "" {
		modelID = cfg.DeepModel
	}
	model, err := RegisterDeepSeek(cfg, modelID)
	if err != nil {
		if cb.OnError != nil {
			cb.OnError(err)
		}
		return
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	canon, mkt := market.NormalizeSymbol(symbolInput)
	if canon == "" {
		if cb.OnError != nil {
			cb.OnError(fmt.Errorf("请输入有效的股票代码，例如 600519、00700 或 NVDA"))
		}
		return
	}
	display := market.DisplayCode(canon)
	userText := fmt.Sprintf("启动深度多空研判：%s (%s)", display, mkt)
	_, _ = s.db.AppendChatMessage(storage.ChatMessage{
		SessionID: sessionID,
		Role:      "user",
		Content:   userText,
		CreatedAt: time.Now(),
	})

	rec := &partRecorder{}

	runStage := func(idx int, sysPrompt, prompt string, withTools bool) (string, error) {
		title := DebateStages[idx]
		if cb.OnStageChange != nil {
			cb.OnStageChange(idx, title)
		}
		var tools []types.Tool
		if withTools {
			tools = BuildStockTools(s.marketSvc, s.db)
		}
		ag := agent.NewAgent(types.Config{
			InitialState: &types.State{
				SystemPrompt: sysPrompt,
				Model:        model,
				Tools:        tools,
			},
		})
		s.setActive(ag, cancel)

		var buf strings.Builder
		unsub := ag.Subscribe(func(ev types.Event) {
			if ev.Type == types.EventTypeMessageUpdate && ev.StreamEvent != nil {
				if ev.StreamEvent.Type == types.EventTextDelta && ev.StreamEvent.Delta != "" {
					buf.WriteString(ev.StreamEvent.Delta)
					rec.appendText(PartKindText, ev.StreamEvent.Delta)
					if cb.OnTextDelta != nil {
						cb.OnTextDelta(ev.StreamEvent.Delta)
					}
				} else if ev.StreamEvent.Type == types.EventThinkingDelta && ev.StreamEvent.Delta != "" {
					rec.appendText(PartKindThinking, ev.StreamEvent.Delta)
					if cb.OnThinkingDelta != nil {
						cb.OnThinkingDelta(ev.StreamEvent.Delta)
					}
				}
			} else if ev.Type == types.EventTypeToolExecutionStart {
				rec.startTool(ev.ToolName, "")
				if cb.OnToolStart != nil {
					cb.OnToolStart(ev.ToolName, "")
				}
			} else if ev.Type == types.EventTypeToolExecutionEnd {
				rec.endTool(ev.ToolName, "完成", ev.IsError)
				if cb.OnToolEnd != nil {
					cb.OnToolEnd(ev.ToolName, "完成", ev.IsError)
				}
			}
		})
		defer unsub()

		if err := ag.Prompt(runCtx, prompt); err != nil {
			return "", err
		}
		out := strings.TrimSpace(buf.String())
		if cb.OnStageOutput != nil {
			cb.OnStageOutput(title, out)
		}
		return out, nil
	}

	defer s.clearActive()

	var report strings.Builder
	report.WriteString(fmt.Sprintf("# %s 深度多空研判报告\n\n", display))
	emitHeader := func(h string) {
		chunk := "\n\n## " + h + "\n\n"
		report.WriteString(chunk)
		rec.appendText(PartKindText, chunk)
		if cb.OnTextDelta != nil {
			cb.OnTextDelta(chunk)
		}
	}

	// Stage 0: Market & Technical Analyst (with real tools)
	emitHeader("1. 市场与技术分析")
	marketReport, err := runStage(
		0,
		"你是资深市场与技术分析师。必须先调用工具获取目标标的的实时行情、日K线与技术指标、基本面排雷体检(get_fundamental_check)以及大盘情绪温度计(get_market_breadth)，然后输出客观简洁的事实摘要（基本面排雷结论、大盘温度、趋势结构、量价、均线、MACD/KDJ/RSI 与关键支撑阻力位）。控制在 450 字以内。",
		fmt.Sprintf("请调用工具采集 %s (%s) 的最新实时行情、日K线技术指标、基本面排雷体检及大盘情绪温度，并输出结构化事实报告。", canon, display),
		true,
	)
	if err != nil {
		if cb.OnError != nil {
			cb.OnError(err)
		}
		return
	}
	report.WriteString(marketReport)

	// Stage 1: Bull Researcher
	emitHeader("2. 多头研究员观点 (Bull)")
	bullReport, err := runStage(
		1,
		"你是多头研究员。基于给定的市场与技术事实，提炼最具说服力的看多逻辑、催化剂与右侧信号，保持数据驱动，不空喊口号。控制在 300 字以内。",
		fmt.Sprintf("标的：%s\n\n【市场与技术事实】\n%s\n\n请给出多头核心论据：", display, marketReport),
		false,
	)
	if err != nil {
		if cb.OnError != nil {
			cb.OnError(err)
		}
		return
	}
	report.WriteString(bullReport)

	// Stage 2: Bear Researcher
	emitHeader("3. 空头研究员反驳 (Bear)")
	bearReport, err := runStage(
		2,
		"你是空头研究员与质疑者。基于市场事实并针对多头论据进行犀利反驳，指出估值/趋势/量能背离/大盘拖累等下行风险。控制在 300 字以内。",
		fmt.Sprintf("标的：%s\n\n【市场与技术事实】\n%s\n\n【多头观点】\n%s\n\n请给出空头反驳与主要风险点：", display, marketReport, bullReport),
		false,
	)
	if err != nil {
		if cb.OnError != nil {
			cb.OnError(err)
		}
		return
	}
	report.WriteString(bearReport)

	// Stage 3: Trader Strategy
	emitHeader("4. 交易策略方案 (Trader)")
	traderReport, err := runStage(
		3,
		"你是实战交易员。综合多空辩论结果，给出具体可执行的交易预案：方向倾向、参考关注区间、止损位、目标位与仓位节奏。控制在 300 字以内。",
		fmt.Sprintf("标的：%s\n\n【多头论据】\n%s\n\n【空头反驳】\n%s\n\n请制定交易策略：", display, bullReport, bearReport),
		false,
	)
	if err != nil {
		if cb.OnError != nil {
			cb.OnError(err)
		}
		return
	}
	report.WriteString(traderReport)

	// Stage 4: Risk Judge Final Verdict
	emitHeader("5. 风控评审最终裁决 (Risk Judge)")
	riskReport, err := runStage(
		4,
		"你是首席风控评审官。请先调用 get_portfolio_status 查看用户当前模拟盘仓位与历史胜率归因，若有明确入场价与止损价可调用 calc_position_size 计算合理股数。结合空头风险与大盘温度给出最终评级（强烈关注 / 逢低关注 / 观望等待 / 规避风险）、具体建议股数/仓位上限、核心失效条件与纪律提示。控制在 350 字以内。",
		fmt.Sprintf("标的：%s\n\n【交易策略】\n%s\n\n【空头风险】\n%s\n\n请先查询账户风控与归因状态，再给出最终裁决：", display, traderReport, bearReport),
		true,
	)
	if err != nil {
		if cb.OnError != nil {
			cb.OnError(err)
		}
		return
	}
	report.WriteString(riskReport)

	finalMarkdown := report.String()
	parts, traces, finalReasoning, _ := rec.snapshot()
	_, _ = s.db.AppendChatMessage(storage.ChatMessage{
		SessionID: sessionID,
		Role:      "assistant",
		Reasoning: finalReasoning,
		Content:   finalMarkdown,
		MetaJSON:  MarshalMessageMeta(parts),
		CreatedAt: time.Now(),
	})

	if cb.OnDone != nil {
		cb.OnDone(finalReasoning, finalMarkdown, traces)
	}
}
