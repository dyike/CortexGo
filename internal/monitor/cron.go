package monitor

import (
	"context"
	"fmt"
	"time"

	"github.com/dyike/CortexGo/internal/backtest"
	"github.com/dyike/CortexGo/internal/notify"
	"github.com/dyike/CortexGo/internal/storage"
)

// RunCronTick checks all enabled CronTasks and executes any due weekday task once per day.
func (e *Engine) RunCronTick(ctx context.Context, now time.Time) {
	wd := now.Weekday()
	if wd == time.Saturday || wd == time.Sunday {
		return
	}
	tasks, err := e.db.ListCronTasks()
	if err != nil {
		return
	}
	curHM := now.Format("15:04")
	today := now.Format("2006-01-02")

	for _, t := range tasks {
		if !t.Enabled || t.Schedule != curHM {
			continue
		}
		if t.Kind == "weekly_review" && wd != time.Friday {
			continue
		}
		if t.Kind == "monthly_review" && !IsLastWeekdayOfMonth(now) {
			continue
		}
		if t.LastRunAt != nil && t.LastRunAt.Format("2006-01-02") == today {
			continue
		}
		e.ExecuteCronTask(ctx, t)
	}
}

// IsLastWeekdayOfMonth reports whether now is the last Monday-Friday of its calendar month.
func IsLastWeekdayOfMonth(now time.Time) bool {
	next := now.AddDate(0, 0, 1)
	for next.Month() == now.Month() {
		if next.Weekday() != time.Saturday && next.Weekday() != time.Sunday {
			return false
		}
		next = next.AddDate(0, 0, 1)
	}
	return now.Weekday() != time.Saturday && now.Weekday() != time.Sunday
}

// ExecuteCronTask runs a single CronTask immediately and optionally pushes to Feishu/DingTalk.
func (e *Engine) ExecuteCronTask(ctx context.Context, task storage.CronTask) string {
	var msg string
	switch task.Kind {
	case "morning_strategy":
		rep, err := e.GenerateReview(ctx, "morning", nil)
		if err != nil {
			msg = "失败: " + err.Error()
		} else {
			msg = "已生成: " + rep.Title
			if task.PushBot {
				notify.SendAll(ctx, e.cfgMgr.Get(), rep.Title, rep.Content)
			}
		}
	case "daily_review":
		rep, err := e.GenerateReview(ctx, "daily", nil)
		if err != nil {
			msg = "失败: " + err.Error()
		} else {
			msg = "已生成: " + rep.Title
			if task.PushBot {
				notify.SendAll(ctx, e.cfgMgr.Get(), rep.Title, rep.Content)
			}
		}
	case "weekly_review":
		rep, err := e.GenerateReview(ctx, "weekly", nil)
		if err != nil {
			msg = "失败: " + err.Error()
		} else {
			msg = "已生成: " + rep.Title
			if task.PushBot {
				notify.SendAll(ctx, e.cfgMgr.Get(), rep.Title, rep.Content)
			}
		}
	case "monthly_review":
		rep, err := e.GenerateReview(ctx, "monthly", nil)
		if err != nil {
			msg = "失败: " + err.Error()
		} else {
			msg = "已生成: " + rep.Title
			if task.PushBot {
				notify.SendAll(ctx, e.cfgMgr.Get(), rep.Title, rep.Content)
			}
		}
	case "signal_scan":
		fired, err := e.ScanNow(ctx)
		if err != nil {
			msg = "失败: " + err.Error()
		} else {
			msg = fmt.Sprintf("扫描完成，触发 %d 条信号", len(fired))
		}
	case "recommend_backtest":
		stats, err := backtest.RunRecommendations(ctx, e.db, e.marketSvc)
		if err != nil {
			msg = "失败: " + err.Error()
		} else {
			msg = fmt.Sprintf("回测 %d 条，5日胜率 %.1f%%，均收益 %+.2f%%", stats.TestedCount, stats.WinRate5D, stats.AvgReturn5D)
		}
	default:
		msg = "未知任务类型"
	}
	_ = e.db.MarkCronTaskRun(task.ID, time.Now(), msg)
	return msg
}
