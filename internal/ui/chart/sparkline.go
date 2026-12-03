package chart

import (
	"image"
	"math"

	"github.com/dyike/keel/gio/f32"
	"github.com/dyike/keel/gio/unit"
	"github.com/dyike/keel/ui/core"
	"github.com/dyike/keel/ui/el"
	"github.com/dyike/keel/ui/plot"
	"github.com/dyike/keel/ui/theme"

	"github.com/dyike/CortexGo/internal/market"
	"github.com/dyike/CortexGo/internal/ui"
)

// Sparkline renders a compact intraday preview chart for the watchlist detail drawer.
func Sparkline(points []market.IntradayPoint, prevClose float64, scheme string) el.Element {
	mc := ui.GetMarketColors(scheme)
	return el.Widget(core.Func(func(gtx core.C) core.D {
		size := gtx.Constraints.Max
		if size.X < 40 || size.Y < 30 || len(points) < 2 {
			return core.D{Size: size}
		}
		dp := func(v float32) float32 { return float32(gtx.Dp(unit.Dp(v))) }
		c := plot.Canvas{Context: gtx, Bounds: image.Rectangle{Max: size}}

		base := prevClose
		if base <= 0 {
			base = points[0].Price
		}
		minP, maxP := base, base
		for _, p := range points {
			if p.Price < minP {
				minP = p.Price
			}
			if p.Price > maxP {
				maxP = p.Price
			}
		}
		if maxP <= minP {
			maxP = minP + 1
		}
		pad := (maxP - minP) * 0.1
		yScale := plot.ScaleLinear{Domain: [2]float64{minP - pad, maxP + pad}, Range: [2]float64{float64(size.Y) - float64(dp(6)), float64(dp(6))}}

		if yBase, ok := yScale.Map(base); ok {
			plot.CrossLine{At: f32.Pt(0, float32(yBase)), Horizontal: true, Stroke: theme.Border, Width: dp(1)}.Paint(c)
		}

		slots := max(len(points), 240)
		step := float64(size.X-int(dp(8))) / float64(slots)
		pts := make([]f32.Point, 0, len(points))
		for i, p := range points {
			if py, ok := yScale.Map(p.Price); ok {
				pts = append(pts, f32.Pt(float32(dp(4))+float32(float64(i)*step), float32(py)))
			}
		}
		last := points[len(points)-1].Price
		lineCol := mc.DeltaColor(last - base)
		if math.Abs(last-base) < 1e-9 {
			lineCol = theme.Primary
		}
		plot.Line{Points: pts, Stroke: lineCol, Width: dp(1.5)}.Paint(c)
		return core.D{Size: size}
	})).H(el.Dp(120))
}
