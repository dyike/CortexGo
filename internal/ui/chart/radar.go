package chart

import (
	"fmt"
	"image"
	"image/color"
	"math"

	"github.com/dyike/keel/gio/f32"
	"github.com/dyike/keel/gio/op/clip"
	"github.com/dyike/keel/gio/op/paint"
	"github.com/dyike/keel/gio/unit"
	"github.com/dyike/keel/ui/core"
	"github.com/dyike/keel/ui/el"
	"github.com/dyike/keel/ui/plot"
	"github.com/dyike/keel/ui/theme"
)

// RadarAxis represents one dimension on the 6-axis AI decision radar.
type RadarAxis struct {
	Label string
	Score float64 // 0..100
}

// RadarChart renders a 6-axis hexagonal decision radar with concentric rings,
// translucent score polygon, vertex dots, and perimeter score labels.
func RadarChart(axes []RadarAxis, centerLabel string, accent color.NRGBA) el.Element {
	if len(axes) < 3 {
		return el.Div()
	}
	return el.Widget(core.Func(func(gtx core.C) core.D {
		size := gtx.Constraints.Max
		if size.X < 120 || size.Y < 120 {
			return core.D{Size: size}
		}
		dp := func(v float32) float32 { return float32(gtx.Dp(unit.Dp(v))) }
		cx := float64(size.X) / 2
		cy := float64(size.Y) / 2
		radius := math.Min(cx, cy) - float64(dp(42))
		if radius < 28 {
			radius = 28
		}

		c := plot.Canvas{Context: gtx, Bounds: image.Rectangle{Max: size}}
		n := len(axes)
		angleAt := func(i int) float64 {
			return -math.Pi/2 + float64(i)*2*math.Pi/float64(n)
		}
		ptAt := func(i int, r float64) f32.Point {
			a := angleAt(i)
			return f32.Pt(float32(cx+r*math.Cos(a)), float32(cy+r*math.Sin(a)))
		}

		// Concentric polygon grid rings (25%, 50%, 75%, 100%)
		ringCol := color.NRGBA{R: theme.Border.R, G: theme.Border.G, B: theme.Border.B, A: 0x95}
		for _, frac := range []float64{0.25, 0.5, 0.75, 1.0} {
			pts := make([]f32.Point, n+1)
			for i := 0; i < n; i++ {
				pts[i] = ptAt(i, radius*frac)
			}
			pts[n] = pts[0]
			plot.Line{Points: pts, Stroke: ringCol, Width: dp(0.8)}.Paint(c)
		}

		// Spokes from center to outer vertices
		for i := 0; i < n; i++ {
			plot.Line{
				Points: []f32.Point{f32.Pt(float32(cx), float32(cy)), ptAt(i, radius)},
				Stroke: ringCol,
				Width:  dp(0.75),
			}.Paint(c)
		}

		// Score polygon vertices
		scorePts := make([]f32.Point, n+1)
		for i, ax := range axes {
			v := math.Max(0, math.Min(100, ax.Score)) / 100.0
			scorePts[i] = ptAt(i, radius*v)
		}
		scorePts[n] = scorePts[0]

		// Filled translucent score polygon via Gio clip.Path
		var path clip.Path
		path.Begin(gtx.Ops)
		path.MoveTo(scorePts[0])
		for i := 1; i < n; i++ {
			path.LineTo(scorePts[i])
		}
		path.Close()
		fillCol := color.NRGBA{R: accent.R, G: accent.G, B: accent.B, A: 0x45}
		paint.FillShape(gtx.Ops, fillCol, clip.Outline{Path: path.End()}.Op())

		// Crisp outline and vertex dots
		plot.Line{Points: scorePts, Stroke: accent, Width: dp(1.8)}.Paint(c)
		for i := 0; i < n; i++ {
			plot.Dot{At: scorePts[i], Radius: dp(3.0), Fill: accent}.Paint(c)
		}

		// Perimeter labels via Keel plot.Axis text painter
		labelR := radius + float64(dp(22))
		for i, ax := range axes {
			a := angleAt(i)
			lx := cx + labelR*math.Cos(a)
			ly := cy + labelR*math.Sin(a)
			txt := fmt.Sprintf("%s %.0f", ax.Label, ax.Score)
			paintCenteredLabel(c, txt, lx, ly, theme.Muted, 10)
		}

		if centerLabel != "" {
			paintCenteredLabel(c, centerLabel, cx, cy, theme.Text, 11)
		}

		return core.D{Size: size}
	})).Grow().MinH(el.Dp(190))
}

func paintCenteredLabel(c plot.Canvas, text string, x, y float64, col color.NRGBA, sp float32) {
	dp := func(v float32) float32 { return float32(c.Context.Dp(unit.Dp(v))) }
	px := float32(x)
	py := float32(y) - dp(sp*0.65)
	plot.Axis{
		Side:      plot.AxisBottom,
		At:        py,
		From:      px,
		To:        px,
		TickSize:  0,
		Width:     0,
		Ticks:     []plot.AxisText{{Position: px, Text: text}},
		Stroke:    color.NRGBA{},
		TextColor: col,
		TextSize:  unit.Sp(sp),
	}.Paint(c)
}
