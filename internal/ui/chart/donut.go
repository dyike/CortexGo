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
)

// DonutSlice defines one segment of the portfolio allocation donut chart.
type DonutSlice struct {
	Label string
	Value float64
	Color color.NRGBA
}

// DonutChart renders a crisp ring chart using keel/ui/plot's Pie & Arc primitives,
// with center KPI text (e.g., "47%" / "总仓位").
func DonutChart(slices []DonutSlice, centerMain, centerSub string) el.Element {
	return el.Widget(core.Func(func(gtx core.C) core.D {
		size := gtx.Constraints.Max
		if size.X < 64 || size.Y < 64 {
			return core.D{Size: size}
		}
		dp := func(v float32) float32 { return float32(gtx.Dp(unit.Dp(v))) }
		cx := float32(size.X) / 2
		cy := float32(size.Y) / 2
		outer := float32(math.Min(float64(cx), float64(cy))) - dp(4)
		if outer < dp(24) {
			outer = dp(24)
		}
		inner := outer * 0.64

		c := plot.Canvas{Context: gtx, Bounds: image.Rectangle{Max: size}}
		center := f32.Pt(cx, cy)

		vals := make([]float64, 0, len(slices))
		cols := make([]color.NRGBA, 0, len(slices))
		for _, s := range slices {
			if s.Value > 0 {
				vals = append(vals, s.Value)
				cols = append(cols, s.Color)
			}
		}

		if len(vals) == 0 {
			plot.Arc{
				Center: center,
				Inner:  inner,
				Outer:  outer,
				Start:  0,
				End:    2 * math.Pi,
				Fill:   theme.Border,
			}.Paint(c)
		} else {
			pieSlices, err := plot.Pie(vals, -math.Pi/2, 2*math.Pi, 0.03)
			if err == nil {
				for _, ps := range pieSlices {
					col := theme.Primary
					if ps.Index >= 0 && ps.Index < len(cols) {
						col = cols[ps.Index]
					}
					plot.Arc{
						Center: center,
						Inner:  inner,
						Outer:  outer,
						Start:  ps.Start,
						End:    ps.End,
						Fill:   col,
					}.Paint(c)
				}
			}
		}

		if centerMain != "" {
			paintCenteredLabel(c, centerMain, float64(cx), float64(cy)-float64(dp(6)), theme.Text, 13)
		}
		if centerSub != "" {
			paintCenteredLabel(c, centerSub, float64(cx), float64(cy)+float64(dp(9)), theme.Muted, 9)
		}

		return core.D{Size: size}
	}))
}
