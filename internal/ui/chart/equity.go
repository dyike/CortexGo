package chart

import (
	"fmt"
	"image"
	"image/color"
	"math"

	"github.com/dyike/keel/gio/f32"
	"github.com/dyike/keel/gio/unit"
	"github.com/dyike/keel/ui/core"
	"github.com/dyike/keel/ui/el"
	"github.com/dyike/keel/ui/plot"
	"github.com/dyike/keel/ui/theme"

	"github.com/dyike/CortexGo/internal/backtest"
)

// EquityCurve renders a Strategy NAV vs CSI 300 Benchmark NAV chart using keel/ui/plot.
func EquityCurve(points []backtest.EquityPoint) el.Element {
	return el.Widget(core.Func(func(gtx core.C) core.D {
		size := gtx.Constraints.Max
		if size.X < 80 || size.Y < 60 || len(points) < 2 {
			return core.D{Size: size}
		}
		dp := func(v float32) float32 { return float32(gtx.Dp(unit.Dp(v))) }
		padL, padR, padT, padB := dp(12), dp(54), dp(14), dp(22)
		plotLeft := float64(padL)
		plotRight := float64(size.X) - float64(padR)
		plotTop := float64(padT)
		plotBot := float64(size.Y) - float64(padB)
		if plotRight <= plotLeft+20 || plotBot <= plotTop+20 {
			return core.D{Size: size}
		}

		c := plot.Canvas{Context: gtx, Bounds: image.Rectangle{Max: size}}
		minV, maxV := 1.0, 1.0
		for _, pt := range points {
			minV = math.Min(minV, math.Min(pt.StrategyNAV, pt.BenchNAV))
			maxV = math.Max(maxV, math.Max(pt.StrategyNAV, pt.BenchNAV))
		}
		if maxV-minV < 0.02 {
			minV -= 0.02
			maxV += 0.02
		}
		pad := (maxV - minV) * 0.1
		yScale := plot.ScaleLinear{Domain: [2]float64{minV - pad, maxV + pad}, Range: [2]float64{plotBot, plotTop}}
		step := (plotRight - plotLeft) / float64(len(points)-1)

		gridCol := color.NRGBA{R: theme.Border.R, G: theme.Border.G, B: theme.Border.B, A: 0x70}
		ticks := yScale.Ticks(4)
		yTicks := make([]plot.AxisText, 0, len(ticks))
		for _, tv := range ticks {
			if py, ok := yScale.Map(tv); ok {
				plot.CrossLine{At: f32.Pt(0, float32(py)), Horizontal: true, Stroke: gridCol, Width: dp(0.75)}.Paint(c)
				yTicks = append(yTicks, plot.AxisText{Position: float32(py), Text: fmt.Sprintf("%.2f", tv)})
			}
		}
		// Baseline 1.00
		if yOne, ok := yScale.Map(1.0); ok {
			plot.CrossLine{At: f32.Pt(0, float32(yOne)), Horizontal: true, Stroke: theme.Muted, Width: dp(1)}.Paint(c)
		}

		stratPts := make([]f32.Point, 0, len(points))
		benchPts := make([]f32.Point, 0, len(points))
		for i, pt := range points {
			x := float32(plotLeft + float64(i)*step)
			if sy, ok := yScale.Map(pt.StrategyNAV); ok {
				stratPts = append(stratPts, f32.Pt(x, float32(sy)))
			}
			if by, ok := yScale.Map(pt.BenchNAV); ok {
				benchPts = append(benchPts, f32.Pt(x, float32(by)))
			}
		}

		// Benchmark (muted amber) behind Strategy (primary blue)
		plot.Line{Points: benchPts, Stroke: theme.RGB(0xF59E0B), Width: dp(1.3)}.Paint(c)
		plot.Line{Points: stratPts, Stroke: theme.Primary, Width: dp(2.0)}.Paint(c)

		plot.Axis{Side: plot.AxisRight, At: float32(plotRight), From: float32(plotTop), To: float32(plotBot), TickSize: dp(3), Width: dp(1), Ticks: yTicks, Stroke: theme.Border, TextColor: theme.Muted, TextSize: unit.Sp(10)}.Paint(c)

		// Bottom date ticks
		tickCount := min(5, len(points))
		var xTicks []plot.AxisText
		if tickCount >= 2 {
			for t := 0; t < tickCount; t++ {
				idx := t * (len(points) - 1) / (tickCount - 1)
				x := float32(plotLeft + float64(idx)*step)
				xTicks = append(xTicks, plot.AxisText{Position: x, Text: points[idx].Date})
			}
		}
		plot.Axis{Side: plot.AxisBottom, At: float32(plotBot), From: float32(plotLeft), To: float32(plotRight), TickSize: dp(3), Width: dp(1), Ticks: xTicks, Stroke: theme.Border, TextColor: theme.Muted, TextSize: unit.Sp(10)}.Paint(c)

		return core.D{Size: size}
	})).H(el.Dp(210))
}
