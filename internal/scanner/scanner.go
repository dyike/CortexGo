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
)

// ScanHit represents a matched stock from a market scan.
type ScanHit struct {
	Symbol    string
	Name      string
	Price     float64
	ChangePct float64
	Direction string // "buy" | "sell" | "mass"
	Signal    string
	Score     int
	MassVal   float64
}

// DefaultScanPool contains representative liquid A-share leaders across core sectors.
var DefaultScanPool = []struct{ Symbol, Name string }{
	{"sh600519", "贵州茅台"}, {"sz300750", "宁德时代"}, {"sh601318", "中国平安"},
	{"sh600036", "招商银行"}, {"sz000858", "五粮液"}, {"sz002594", "比亚迪"},
	{"sh600900", "长江电力"}, {"sh601899", "紫金矿业"}, {"sh600276", "恒瑞医药"},
	{"sz000333", "美的集团"}, {"sh601012", "隆基绿能"}, {"sz002475", "立讯精密"},
	{"sh600030", "中信证券"}, {"sz300059", "东方财富"}, {"sh688981", "中芯国际"},
	{"sz002230", "科大讯飞"}, {"sh600585", "海螺水泥"}, {"sh601857", "中国石油"},
	{"sh601088", "中国神华"}, {"sz300308", "中际旭创"}, {"sh603259", "药明康德"},
	{"sz002371", "北方华创"}, {"sh688111", "金山办公"}, {"sh600887", "伊利股份"},
}

// Scan runs a concurrent pure-Go scan across the target pool.
func Scan(ctx context.Context, marketSvc *market.Service, mode ScanMode) []ScanHit {
	type job struct{ sym, name string }
	jobs := make(chan job, len(DefaultScanPool))
	for _, s := range DefaultScanPool {
		jobs <- job{sym: s.Symbol, name: s.Name}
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
				bars, err := marketSvc.KLine(ctx, j.sym, market.PeriodDay, market.AdjustQFQ, 90)
				if err != nil || len(bars) < 40 {
					continue
				}
				ind := indicator.Compute(bars)
				last := len(bars) - 1
				b := bars[last]

				if mode == ModeMass {
					miVal := ind.Mass[last]
					if ind.MassAlert && !math.IsNaN(ind.MA20[last]) && b.Close >= ind.MA20[last]*0.97 {
						mu.Lock()
						hits = append(hits, ScanHit{
							Symbol:    j.sym,
							Name:      j.name,
							Price:     b.Close,
							ChangePct: b.ChangePct,
							Direction: "mass",
							Signal:    fmt.Sprintf("MASS 反转预警 (MI=%.2f)", miVal),
							Score:     int(miVal),
							MassVal:   miVal,
						})
						mu.Unlock()
					}
					continue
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
					mu.Lock()
					hits = append(hits, ScanHit{
						Symbol:    j.sym,
						Name:      j.name,
						Price:     b.Close,
						ChangePct: b.ChangePct,
						Direction: dir,
						Signal:    joinReasons(reasons),
						Score:     score,
					})
					mu.Unlock()
				}
			}
		}()
	}
	wg.Wait()

	sort.Slice(hits, func(i, j int) bool { return hits[i].Score > hits[j].Score })
	return hits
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
