package chart

import (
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

// MiniEquityCurve renders a compact dual-line live equity vs QQQ benchmark sparkline
// designed to sit directly inside the top broadcast hero ribbon.
func MiniEquityCurve(points []backtest.EquityPoint, stratCol color.NRGBA) el.Element {
	return el.Widget(core.Func(func(gtx core.C) core.D {
		size := gtx.Constraints.Max
		if size.X < 60 || size.Y < 28 {
			return core.D{Size: size}
		}
		dp := func(v float32) float32 { return float32(gtx.Dp(unit.Dp(v))) }
		c := plot.Canvas{Context: gtx, Bounds: image.Rectangle{Max: size}}

		padX, padY := float64(dp(4)), float64(dp(4))
		left, right := padX, float64(size.X)-padX
		top, bot := padY, float64(size.Y)-padY
		if right <= left+10 || bot <= top+10 {
			return core.D{Size: size}
		}

		if len(points) < 2 {
			// Flat baseline at 1.00 before first 2 points arrive
			midY := float32((top + bot) / 2)
			plot.CrossLine{At: f32.Pt(0, midY), Horizontal: true, Stroke: theme.Border, Width: dp(1)}.Paint(c)
			plot.Line{
				Points: []f32.Point{f32.Pt(float32(left), midY), f32.Pt(float32(right), midY)},
				Stroke: stratCol,
				Width:  dp(1.5),
			}.Paint(c)
			return core.D{Size: size}
		}

		minV, maxV := 1.0, 1.0
		for _, pt := range points {
			minV = math.Min(minV, math.Min(pt.StrategyNAV, pt.BenchNAV))
			maxV = math.Max(maxV, math.Max(pt.StrategyNAV, pt.BenchNAV))
		}
		if maxV-minV < 0.005 {
			minV -= 0.005
			maxV += 0.005
		}
		pad := (maxV - minV) * 0.15
		yScale := plot.ScaleLinear{Domain: [2]float64{minV - pad, maxV + pad}, Range: [2]float64{bot, top}}
		step := (right - left) / float64(len(points)-1)

		if yOne, ok := yScale.Map(1.0); ok {
			plot.CrossLine{At: f32.Pt(0, float32(yOne)), Horizontal: true, Stroke: color.NRGBA{R: theme.Muted.R, G: theme.Muted.G, B: theme.Muted.B, A: 0x60}, Width: dp(0.8)}.Paint(c)
		}

		stratPts := make([]f32.Point, 0, len(points))
		benchPts := make([]f32.Point, 0, len(points))
		basePts := make([]f32.Point, 0, len(points))
		for i, pt := range points {
			x := float32(left + float64(i)*step)
			if sy, ok := yScale.Map(pt.StrategyNAV); ok {
				stratPts = append(stratPts, f32.Pt(x, float32(sy)))
				basePts = append(basePts, f32.Pt(x, float32(bot)))
			}
			if by, ok := yScale.Map(pt.BenchNAV); ok {
				benchPts = append(benchPts, f32.Pt(x, float32(by)))
			}
		}

		if len(stratPts) == len(basePts) && len(stratPts) >= 2 {
			plot.Area{
				Upper: stratPts,
				Lower: basePts,
				Fill:  color.NRGBA{R: stratCol.R, G: stratCol.G, B: stratCol.B, A: 0x26},
			}.Paint(c)
		}
		plot.Line{Points: benchPts, Stroke: color.NRGBA{R: 0x94, G: 0xA3, B: 0xB8, A: 0x90}, Width: dp(1.0)}.Paint(c)
		plot.Line{Points: stratPts, Stroke: stratCol, Width: dp(1.8)}.Paint(c)
		if len(stratPts) > 0 {
			plot.Dot{At: stratPts[len(stratPts)-1], Radius: dp(2.8), Fill: stratCol}.Paint(c)
		}

		return core.D{Size: size}
	}))
}
