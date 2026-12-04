package scanner

import (
	"context"
	"fmt"
	"math"
	"sort"
	"sync"

	"github.com/dyike/CortexGo/internal/indicator"
	"github.com/dyike/CortexGo/internal/market"
)

// ScanMode selects the market scanning strategy.
type ScanMode string

const (
	ModeResonance ScanMode = "resonance" // 多指标共振 + 九转 + 背离
	ModeMass      ScanMode = "mass"      // MASS 梅斯反转预警扫描
	ModeBreakout  ScanMode = "breakout"  // 放量趋势突破（均线多头 + 放量 + 突破20日高）
)

// ScanPool selects which universe of stocks to scan.
type ScanPool string

const (
	PoolLeaders    ScanPool = "leaders"   // 核心龙头 24 股
	PoolWatchlist  ScanPool = "watchlist" // 用户自选股
	PoolActiveTop  ScanPool = "active50"  // 两市活跃成交额 Top 50 (动态拉取)
)

// PoolItem represents a candidate stock in a scan universe.
type PoolItem struct {
	Symbol string
	Name   string
}

// ScanOptions configures multi-pool, multi-mode scanning with optional fundamental screening.
type ScanOptions struct {
	Mode               ScanMode
	Pool               ScanPool
	Watchlist          []PoolItem
	FilterFundamentals bool // filter out ST / minefield stocks (score < 50)
	ActiveCount        int  // default 50 for PoolActiveTop
}

// ScanHit represents a matched stock from a market scan.
type ScanHit struct {
	Symbol           string
	Name             string
	Price            float64
	ChangePct        float64
	Direction        string // "buy" | "sell" | "mass"
	Signal           string
	Score            int
	MassVal          float64
	FundamentalScore int
	RiskNote         string
}

// DefaultScanPool contains representative liquid A-share leaders across core sectors.
var DefaultScanPool = []PoolItem{
	{"sh600519", "贵州茅台"}, {"sz300750", "宁德时代"}, {"sh601318", "中国平安"},
	{"sh600036", "招商银行"}, {"sz000858", "五粮液"}, {"sz002594", "比亚迪"},
	{"sh600900", "长江电力"}, {"sh601899", "紫金矿业"}, {"sh600276", "恒瑞医药"},
	{"sz000333", "美的集团"}, {"sh601012", "隆基绿能"}, {"sz002475", "立讯精密"},
	{"sh600030", "中信证券"}, {"sz300059", "东方财富"}, {"sh688981", "中芯国际"},
	{"sz002230", "科大讯飞"}, {"sh600585", "海螺水泥"}, {"sh601857", "中国石油"},
	{"sh601088", "中国神华"}, {"sz300308", "中际旭创"}, {"sh603259", "药明康德"},
	{"sz002371", "北方华创"}, {"sh688111", "金山办公"}, {"sh600887", "伊利股份"},
}

// Scan runs a concurrent pure-Go scan across the default leaders pool.
func Scan(ctx context.Context, marketSvc *market.Service, mode ScanMode) []ScanHit {
	return ScanWithOptions(ctx, marketSvc, ScanOptions{
		Mode: mode,
		Pool: PoolLeaders,
	})
}

// ScanWithOptions runs a concurrent scan over the chosen universe with optional fundamental filtering.
func ScanWithOptions(ctx context.Context, marketSvc *market.Service, opts ScanOptions) []ScanHit {
	pool := resolvePool(ctx, marketSvc, opts)
	if len(pool) == 0 {
		return nil
	}

	jobs := make(chan PoolItem, len(pool))
	for _, s := range pool {
		jobs <- s
	}
	close(jobs)

	var (
		mu   sync.Mutex
		hits []ScanHit
		wg   sync.WaitGroup
	)
	workers := 6
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				if ctx.Err() != nil {
					return
				}
				bars, err := marketSvc.KLine(ctx, j.Symbol, market.PeriodDay, market.AdjustQFQ, 90)
				if err != nil || len(bars) < 40 {
					continue
				}
				ind := indicator.Compute(bars)
				last := len(bars) - 1
				b := bars[last]

				hit, matched := evaluateScanTarget(j, bars, &ind, opts.Mode)
				if !matched {
					continue
				}

				if opts.FilterFundamentals {
					if fc, err := marketSvc.FundamentalCheck(ctx, j.Symbol); err == nil {
						hit.FundamentalScore = fc.Score
						if !fc.Pass {
							continue // filter out ST / minefields
						}
						if len(fc.RiskFlags) > 0 {
							hit.RiskNote = fc.RiskFlags[0]
						} else if len(fc.Highlights) > 0 {
							hit.RiskNote = fc.Highlights[0]
						}
						// Boost score slightly for high-quality fundamentals
						if fc.Score >= 80 {
							hit.Score++
						}
					}
				}
				_ = b

				mu.Lock()
				hits = append(hits, hit)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	sort.Slice(hits, func(i, j int) bool { return hits[i].Score > hits[j].Score })
	return hits
}

func resolvePool(ctx context.Context, marketSvc *market.Service, opts ScanOptions) []PoolItem {
	switch opts.Pool {
	case PoolWatchlist:
		if len(opts.Watchlist) > 0 {
			return opts.Watchlist
		}
		return DefaultScanPool
	case PoolActiveTop:
		cnt := opts.ActiveCount
		if cnt <= 0 {
			cnt = 50
		}
		active, err := marketSvc.ActiveAShares(ctx, cnt)
		if err == nil && len(active) > 0 {
			out := make([]PoolItem, 0, len(active))
			for _, a := range active {
				out = append(out, PoolItem{Symbol: a.Symbol, Name: a.Name})
			}
			return out
		}
		return DefaultScanPool
	default:
		return DefaultScanPool
	}
}

func evaluateScanTarget(j PoolItem, bars []market.KLineBar, ind *indicator.Series, mode ScanMode) (ScanHit, bool) {
	last := len(bars) - 1
	b := bars[last]

	if mode == ModeMass {
		miVal := ind.Mass[last]
		if ind.MassAlert && !math.IsNaN(ind.MA20[last]) && b.Close >= ind.MA20[last]*0.97 {
			return ScanHit{
				Symbol:    j.Symbol,
				Name:      j.Name,
				Price:     b.Close,
				ChangePct: b.ChangePct,
				Direction: "mass",
				Signal:    fmt.Sprintf("MASS 反转预警 (MI=%.2f)", miVal),
				Score:     int(miVal),
				MassVal:   miVal,
			}, true
		}
		return ScanHit{}, false
	}

	if mode == ModeBreakout {
		// Volume breakout: Close > 20-day high (excluding today), Vol > 1.8x VolMA5, MA5 > MA10 > MA20
		if math.IsNaN(ind.MA5[last]) || math.IsNaN(ind.MA10[last]) || math.IsNaN(ind.MA20[last]) || math.IsNaN(ind.VolMA5[last]) {
			return ScanHit{}, false
		}
		prev20High := 0.0
		for k := max(0, last-20); k < last; k++ {
			if bars[k].High > prev20High {
				prev20High = bars[k].High
			}
		}
		bullAlign := ind.MA5[last] > ind.MA10[last] && ind.MA10[last] > ind.MA20[last]
		volSurge := ind.VolMA5[last] > 0 && b.Volume >= ind.VolMA5[last]*1.6
		breakHigh := prev20High > 0 && b.Close > prev20High
		if bullAlign && (volSurge || breakHigh) && b.ChangePct > 0 {
			score := 2
			var reasons []string
			reasons = append(reasons, "均线多头")
			if breakHigh {
				score += 2
				reasons = append(reasons, "突破20日高")
			}
			if volSurge {
				score += 2
				reasons = append(reasons, fmt.Sprintf("放量%.1fx", b.Volume/ind.VolMA5[last]))
			}
			return ScanHit{
				Symbol:    j.Symbol,
				Name:      j.Name,
				Price:     b.Close,
				ChangePct: b.ChangePct,
				Direction: "buy",
				Signal:    joinReasons(reasons),
				Score:     score,
			}, true
		}
		return ScanHit{}, false
	}

	// Resonance / Nine-Turn / Divergence scan over recent 3 bars
	var reasons []string
	dir := ""
	score := 0

	for i := len(ind.Signals) - 1; i >= 0; i-- {
		sig := ind.Signals[i]
		if sig.Index >= last-3 {
			dir = sig.Direction
			score += sig.Score
			reasons = append(reasons, sig.Reason)
			break
		}
	}
	if len(ind.NineTurn) == len(bars) {
		if nt := ind.NineTurn[last]; nt == -9 {
			if dir == "" {
				dir = "buy"
			}
			score += 2
			reasons = append(reasons, "低9转")
		} else if nt == 9 {
			if dir == "" {
				dir = "sell"
			}
			score += 2
			reasons = append(reasons, "高9转")
		}
	}
	for i := len(ind.Divergences) - 1; i >= 0; i-- {
		div := ind.Divergences[i]
		if div.Index >= last-3 {
			if div.Direction == "bull" {
				if dir == "" {
					dir = "buy"
				}
				score += 2
				reasons = append(reasons, div.Indicator+"底背离")
			} else {
				if dir == "" {
					dir = "sell"
				}
				score += 2
				reasons = append(reasons, div.Indicator+"顶背离")
			}
			break
		}
	}

	if score > 0 && len(reasons) > 0 {
		return ScanHit{
			Symbol:    j.Symbol,
			Name:      j.Name,
			Price:     b.Close,
			ChangePct: b.ChangePct,
			Direction: dir,
			Signal:    joinReasons(reasons),
			Score:     score,
		}, true
	}
	return ScanHit{}, false
}

func joinReasons(list []string) string {
	out := ""
	for i, s := range list {
		if i > 0 {
			out += " + "
		}
		out += s
	}
	return out
}
