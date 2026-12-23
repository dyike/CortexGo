package chart

import (
	"fmt"
	"image"
	"image/color"
	"math"

	"github.com/dyike/keel/gio/f32"
	"github.com/dyike/keel/gio/io/event"
	"github.com/dyike/keel/gio/io/pointer"
	"github.com/dyike/keel/gio/op/clip"
	"github.com/dyike/keel/gio/unit"
	"github.com/dyike/keel/ui/core"
	"github.com/dyike/keel/ui/el"
	"github.com/dyike/keel/ui/plot"
	"github.com/dyike/keel/ui/theme"

	"github.com/dyike/CortexGo/internal/indicator"
	"github.com/dyike/CortexGo/internal/market"
	"github.com/dyike/CortexGo/internal/ui"
)

// OverlayMode controls the main-pane technical overlay.
type OverlayMode string

const (
	OverlayMA   OverlayMode = "MA"
	OverlayBOLL OverlayMode = "BOLL"
	OverlayNone OverlayMode = "NONE"
)

// SubPaneMode controls the bottom indicator sub-pane.
type SubPaneMode string

const (
	SubMACD SubPaneMode = "MACD"
	SubKDJ  SubPaneMode = "KDJ"
	SubRSI  SubPaneMode = "RSI"
)

// DrawTool controls interactive drawing on the K-line main pane.
type DrawTool string

const (
	DrawNone       DrawTool = "none"
	DrawTrendLine  DrawTool = "trendline"
	DrawMeasureBox DrawTool = "measure"
)

type drawing struct {
	tool DrawTool
	a, b f32.Point
}

// KLineView is a custom interactive 3-pane financial chart (Main + Volume + Indicator)
// built on Keel's ui/plot primitives.
type KLineView struct {
	bars           []market.KLineBar
	ind            indicator.Series
	intraday       []market.IntradayPoint
	prevClose      float64
	isIntraday     bool
	overlay        OverlayMode
	subMode        SubPaneMode
	showSignals    bool
	showNineTurn   bool
	showDivergence bool
	showVPVR       bool
	drawTool       DrawTool
	drawings       []drawing
	activeDraw     *drawing
	colorScheme    string

	// Viewport window into bars [startIdx : startIdx+visibleCount]
	visibleCount int
	endOffset    int // bars from right edge (0 = latest bar visible)

	// Pointer state
	hovering  bool
	hoverPos  f32.Point
	hoverIdx  int // index within visible slice, or -1
	dragging  bool
	dragStart float32
	dragEnd0  int
	ptrTag    int
}

// NewKLineView constructs an interactive KLineView.
func NewKLineView() *KLineView {
	return &KLineView{
		overlay:        OverlayMA,
		subMode:        SubMACD,
		showSignals:    true,
		showNineTurn:   true,
		showDivergence: true,
		showVPVR:       false,
		drawTool:       DrawNone,
		colorScheme:    "cn",
		visibleCount:   80,
		hoverIdx:       -1,
	}
}

// SetColorScheme switches between "cn" (红涨绿跌) and "us" (绿涨红跌).
func (k *KLineView) SetColorScheme(scheme string) {
	k.colorScheme = scheme
}

// SetOverlay sets the main-pane overlay ("MA", "BOLL", "NONE").
func (k *KLineView) SetOverlay(m OverlayMode) {
	k.overlay = m
}

// SetSubPane sets the bottom indicator ("MACD", "KDJ", "RSI").
func (k *KLineView) SetSubPane(m SubPaneMode) {
	k.subMode = m
}

// SetShowSignals toggles B/S resonance markers.
func (k *KLineView) SetShowSignals(show bool) {
	k.showSignals = show
}

// SetShowNineTurn toggles TD Sequential 9-turn markers.
func (k *KLineView) SetShowNineTurn(show bool) {
	k.showNineTurn = show
}

// SetShowDivergence toggles MACD/RSI automatic divergence markers.
func (k *KLineView) SetShowDivergence(show bool) {
	k.showDivergence = show
}

// SetShowVPVR toggles Volume Profile (VPVR) horizontal distribution.
func (k *KLineView) SetShowVPVR(show bool) {
	k.showVPVR = show
}

// SetDrawTool switches interactive drawing mode (DrawNone / DrawTrendLine / DrawMeasureBox).
func (k *KLineView) SetDrawTool(t DrawTool) {
	k.drawTool = t
	k.activeDraw = nil
}

// ClearDrawings removes all user-drawn annotations.
func (k *KLineView) ClearDrawings() {
	k.drawings = nil
	k.activeDraw = nil
}

// SetBars replaces the K-line dataset and recomputes indicators.
func (k *KLineView) SetBars(bars []market.KLineBar) {
	k.isIntraday = false
	k.bars = bars
	k.ind = indicator.Compute(bars)
	k.endOffset = 0
	if k.visibleCount < 20 {
		k.visibleCount = 80
	}
	k.hoverIdx = -1
}

// SetIntraday switches the chart to intraday minute mode.
func (k *KLineView) SetIntraday(pts []market.IntradayPoint, prevClose float64) {
	k.isIntraday = true
	k.intraday = pts
	k.prevClose = prevClose
	k.hoverIdx = -1
}

// Render renders the HUD readout bar + interactive 3-pane chart canvas.
func (k *KLineView) Render(cx *el.Context) el.Element {
	mc := ui.GetMarketColors(k.colorScheme)
	empty := (k.isIntraday && len(k.intraday) == 0) || (!k.isIntraday && len(k.bars) == 0)
	if empty {
		msg := "暂无 K 线数据，请搜索或选择标的"
		if k.isIntraday {
			msg = "暂无分时数据，等待行情加载或切换标的"
		}
		return el.Div().Grow().MinH(el.Dp(0)).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).
			Items(el.Center).Justify(el.Center).Child(
			el.Text(msg).TextSize(12).TextColor(theme.Muted),
		)
	}
	hud := k.renderHUD(mc)

	canvas := el.Widget(core.Func(func(gtx core.C) core.D {
		size := gtx.Constraints.Max
		if size.X < 60 || size.Y < 80 {
			return core.D{Size: size}
		}
		k.handlePointer(gtx, size)
		if k.isIntraday {
			k.paintIntraday(gtx, size, mc)
		} else {
			k.paintKLine(gtx, size, mc)
		}
		return core.D{Size: size}
	})).Grow()

	return el.Div().Grow().MinH(el.Dp(0)).Items(el.Stretch).Gap(4).Child(
		hud,
		el.Div().Grow().MinH(el.Dp(0)).Rounded(theme.RadiusLg).Bg(theme.Surface).Border(1, theme.Border).Child(canvas),
	)
}

func (k *KLineView) renderHUD(mc ui.MarketColors) el.Element {
	row := el.Div().Row().Wrap().Items(el.Center).Gap(6).Px(2).Py(0)
	if k.isIntraday {
		if len(k.intraday) == 0 {
			return row.Child(el.Text("暂无分时数据").TextSize(11).MaxLines(1).TextColor(theme.Muted))
		}
		idx := len(k.intraday) - 1
		if k.hovering && k.hoverIdx >= 0 && k.hoverIdx < len(k.intraday) {
			idx = k.hoverIdx
		}
		p := k.intraday[idx]
		pct := 0.0
		if k.prevClose > 0 {
			pct = (p.Price - k.prevClose) / k.prevClose * 100
		}
		return row.Child(
			el.Text(p.Time).TextSize(11).Mono().MaxLines(1).NoShrink().TextColor(theme.Muted),
			el.Text(fmt.Sprintf("价 %.2f", p.Price)).TextSize(11).Mono().Bold().MaxLines(1).NoShrink().TextColor(mc.DeltaColor(pct)),
			el.Text(fmt.Sprintf("%+.2f%%", pct)).TextSize(11).Mono().MaxLines(1).NoShrink().TextColor(mc.DeltaColor(pct)),
			el.Text(fmt.Sprintf("均 %.2f", p.Avg)).TextSize(11).Mono().MaxLines(1).NoShrink().TextColor(mc.VWAP),
		)
	}

	if len(k.bars) == 0 {
		return row.Child(el.Text("暂无 K 线数据，请搜索或选择标的").TextSize(11).MaxLines(1).TextColor(theme.Muted))
	}

	start, end := k.visibleRange()
	barIdx := end - 1
	if k.hovering && k.hoverIdx >= 0 && start+k.hoverIdx < end {
		barIdx = start + k.hoverIdx
	}
	b := k.bars[barIdx]
	cDelta := mc.DeltaColor(b.Close - b.Open)
	if b.ChangePct != 0 {
		cDelta = mc.DeltaColor(b.ChangePct)
	}
	barTime := b.Time
	if len(barTime) == 16 && barTime[4] == '-' && barTime[10] == ' ' {
		// Compact "2026-12-22 23:45" -> "12-22 23:45" so the HUD stays on one crisp line
		barTime = barTime[5:]
	}

	row.Child(
		el.Text(barTime).TextSize(10).Mono().MaxLines(1).NoShrink().TextColor(theme.Muted),
		el.Text(fmt.Sprintf("开 %.2f", b.Open)).TextSize(10).Mono().MaxLines(1).NoShrink().TextColor(theme.Text),
		el.Text(fmt.Sprintf("高 %.2f", b.High)).TextSize(10).Mono().MaxLines(1).NoShrink().TextColor(mc.Up),
		el.Text(fmt.Sprintf("低 %.2f", b.Low)).TextSize(10).Mono().MaxLines(1).NoShrink().TextColor(mc.Down),
		el.Text(fmt.Sprintf("收 %.2f", b.Close)).TextSize(10).Mono().Bold().MaxLines(1).NoShrink().TextColor(cDelta),
		el.Text(fmt.Sprintf("%+.2f%%", b.ChangePct)).TextSize(10).Mono().MaxLines(1).NoShrink().TextColor(cDelta),
	)
	if k.overlay == OverlayMA && barIdx < len(k.ind.MA5) {
		if !math.IsNaN(k.ind.MA5[barIdx]) {
			row.Child(el.Text(fmt.Sprintf("MA5 %.2f", k.ind.MA5[barIdx])).TextSize(10).Mono().MaxLines(1).NoShrink().TextColor(mc.MA5))
		}
		if !math.IsNaN(k.ind.MA10[barIdx]) {
			row.Child(el.Text(fmt.Sprintf("MA10 %.2f", k.ind.MA10[barIdx])).TextSize(10).Mono().MaxLines(1).NoShrink().TextColor(mc.MA10))
		}
		if !math.IsNaN(k.ind.MA20[barIdx]) {
			row.Child(el.Text(fmt.Sprintf("MA20 %.2f", k.ind.MA20[barIdx])).TextSize(10).Mono().MaxLines(1).NoShrink().TextColor(mc.MA20))
		}
	} else if k.overlay == OverlayBOLL && barIdx < len(k.ind.BollMid) && !math.IsNaN(k.ind.BollMid[barIdx]) {
		row.Child(
			el.Text(fmt.Sprintf("UPPER %.2f", k.ind.BollUpper[barIdx])).TextSize(11).Mono().MaxLines(1).NoShrink().TextColor(mc.BollUp),
			el.Text(fmt.Sprintf("MID %.2f", k.ind.BollMid[barIdx])).TextSize(11).Mono().MaxLines(1).NoShrink().TextColor(mc.BollMid),
			el.Text(fmt.Sprintf("LOWER %.2f", k.ind.BollLower[barIdx])).TextSize(11).Mono().MaxLines(1).NoShrink().TextColor(mc.BollLo),
		)
	}
	return row
}

func (k *KLineView) visibleRange() (start, end int) {
	n := len(k.bars)
	if n == 0 {
		return 0, 0
	}
	vis := k.visibleCount
	if vis < 20 {
		vis = 20
	}
	if vis > n {
		vis = n
	}
	maxOffset := n - vis
	if k.endOffset < 0 {
		k.endOffset = 0
	}
	if k.endOffset > maxOffset {
		k.endOffset = maxOffset
	}
	end = n - k.endOffset
	start = end - vis
	if start < 0 {
		start = 0
	}
	return start, end
}

func (k *KLineView) handlePointer(gtx core.C, size image.Point) {
	defer clip.Rect{Max: size}.Push(gtx.Ops).Pop()
	event.Op(gtx.Ops, &k.ptrTag)

	for {
		ev, ok := gtx.Event(pointer.Filter{
			Target: &k.ptrTag,
			Kinds:  pointer.Move | pointer.Enter | pointer.Leave | pointer.Press | pointer.Drag | pointer.Release | pointer.Scroll,
			ScrollY: pointer.ScrollRange{Min: -120, Max: 120},
		})
		if !ok {
			break
		}
		pe, ok := ev.(pointer.Event)
		if !ok {
			continue
		}
		switch pe.Kind {
		case pointer.Enter, pointer.Move:
			k.hovering = true
			k.hoverPos = pe.Position
		case pointer.Leave:
			k.hovering = false
			k.hoverIdx = -1
			k.dragging = false
		case pointer.Press:
			if k.drawTool != DrawNone {
				k.activeDraw = &drawing{tool: k.drawTool, a: pe.Position, b: pe.Position}
			} else {
				k.dragging = true
				k.dragStart = pe.Position.X
				k.dragEnd0 = k.endOffset
			}
		case pointer.Drag:
			k.hovering = true
			k.hoverPos = pe.Position
			if k.activeDraw != nil {
				k.activeDraw.b = pe.Position
			} else if k.dragging && !k.isIntraday && len(k.bars) > 0 {
				plotW := float32(size.X) - float32(gtx.Dp(unit.Dp(74)))
				if plotW > 20 {
					barW := plotW / float32(max(k.visibleCount, 1))
					deltaBars := int((pe.Position.X - k.dragStart) / max(barW, 2))
					k.endOffset = k.dragEnd0 + deltaBars
					k.visibleRange()
				}
			}
		case pointer.Release:
			if k.activeDraw != nil {
				k.activeDraw.b = pe.Position
				k.drawings = append(k.drawings, *k.activeDraw)
				k.activeDraw = nil
			}
			k.dragging = false
		case pointer.Scroll:
			if !k.isIntraday && len(k.bars) > 20 {
				step := max(k.visibleCount/8, 4)
				if pe.Scroll.Y > 0 {
					k.visibleCount = min(k.visibleCount+step, min(len(k.bars), 240))
				} else if pe.Scroll.Y < 0 {
					k.visibleCount = max(k.visibleCount-step, 20)
				}
				k.visibleRange()
			}
		}
	}
}

func (k *KLineView) paintKLine(gtx core.C, size image.Point, mc ui.MarketColors) {
	start, end := k.visibleRange()
	vis := k.bars[start:end]
	if len(vis) == 0 {
		return
	}

	dp := func(v float32) float32 { return float32(gtx.Dp(unit.Dp(v))) }
	padL := dp(10)
	padR := dp(62) // right price axis
	padT := dp(12)
	padB := dp(24) // bottom date axis
	gap := dp(8)

	totalH := float32(size.Y) - padT - padB - gap*2
	if totalH < 60 {
		return
	}
	mainH := totalH * 0.60
	volH := totalH * 0.16
	subH := totalH - mainH - volH

	mainTop := padT
	mainBot := mainTop + mainH
	volTop := mainBot + gap
	volBot := volTop + volH
	subTop := volBot + gap
	subBot := subTop + subH

	plotLeft := float64(padL)
	plotRight := float64(size.X) - float64(padR)
	if plotRight <= plotLeft+20 {
		return
	}

	c := plot.Canvas{Context: gtx, Bounds: image.Rectangle{Max: size}}
	n := len(vis)
	step := (plotRight - plotLeft) / float64(n)
	barW := math.Max(1.5, step*0.66)

	// Map hover X -> bar index
	if k.hovering && float64(k.hoverPos.X) >= plotLeft && float64(k.hoverPos.X) <= plotRight {
		idx := int((float64(k.hoverPos.X) - plotLeft) / step)
		if idx < 0 {
			idx = 0
		}
		if idx >= n {
			idx = n - 1
		}
		k.hoverIdx = idx
	} else {
		k.hoverIdx = -1
	}

	// Compute price min/max
	minP, maxP := math.Inf(1), math.Inf(-1)
	maxVol := 0.0
	for i, b := range vis {
		if b.Low < minP {
			minP = b.Low
		}
		if b.High > maxP {
			maxP = b.High
		}
		if b.Volume > maxVol {
			maxVol = b.Volume
		}
		gi := start + i
		if k.overlay == OverlayBOLL && gi < len(k.ind.BollUpper) {
			if !math.IsNaN(k.ind.BollUpper[gi]) && k.ind.BollUpper[gi] > maxP {
				maxP = k.ind.BollUpper[gi]
			}
			if !math.IsNaN(k.ind.BollLower[gi]) && k.ind.BollLower[gi] < minP {
				minP = k.ind.BollLower[gi]
			}
		}
	}
	if !isFinite(minP) || !isFinite(maxP) || maxP <= minP {
		minP, maxP = 0, 100
	}
	marginP := (maxP - minP) * 0.06
	yPrice := plot.ScaleLinear{Domain: [2]float64{minP - marginP, maxP + marginP}, Range: [2]float64{float64(mainBot), float64(mainTop)}}
	if maxVol <= 0 {
		maxVol = 1
	}
	yVol := plot.ScaleLinear{Domain: [2]float64{0, maxVol * 1.1}, Range: [2]float64{float64(volBot), float64(volTop)}}

	gridColor := color.NRGBA{R: theme.Border.R, G: theme.Border.G, B: theme.Border.B, A: 0x70}

	// Main pane horizontal grid & right Y-axis
	pTicks := yPrice.Ticks(5)
	yAxisTicks := make([]plot.AxisText, 0, len(pTicks))
	for _, tv := range pTicks {
		if py, ok := yPrice.Map(tv); ok {
			plot.CrossLine{At: f32.Pt(0, float32(py)), Horizontal: true, Stroke: gridColor, Width: dp(0.75)}.Paint(c)
			yAxisTicks = append(yAxisTicks, plot.AxisText{Position: float32(py), Text: fmt.Sprintf("%.2f", tv)})
		}
	}
	plot.Axis{Side: plot.AxisRight, At: float32(plotRight), From: mainTop, To: mainBot, TickSize: dp(3), Width: dp(1), Ticks: yAxisTicks, Stroke: theme.Border, TextColor: theme.Muted, TextSize: unit.Sp(10)}.Paint(c)

	// Separator lines between panes
	plot.CrossLine{At: f32.Pt(0, volTop-gap/2), Horizontal: true, Stroke: theme.Border, Width: dp(1)}.Paint(c)
	plot.CrossLine{At: f32.Pt(0, subTop-gap/2), Horizontal: true, Stroke: theme.Border, Width: dp(1)}.Paint(c)

	// Draw candlesticks & volume bars
	for i, b := range vis {
		cx := plotLeft + (float64(i)+0.5)*step
		yO, _ := yPrice.Map(b.Open)
		yC, _ := yPrice.Map(b.Close)
		yH, _ := yPrice.Map(b.High)
		yL, _ := yPrice.Map(b.Low)

		col := mc.Up
		if b.Close < b.Open {
			col = mc.Down
		}
		// Wick
		plot.Line{
			Points: []f32.Point{f32.Pt(float32(cx), float32(yH)), f32.Pt(float32(cx), float32(yL))},
			Stroke: col,
			Width:  dp(1),
		}.Paint(c)
		// Body
		topY := math.Min(yO, yC)
		botY := math.Max(yO, yC)
		if botY-topY < float64(dp(1)) {
			botY = topY + float64(dp(1))
		}
		plot.Bar{
			Rect: plot.Rectangle{
				Min: f32.Pt(float32(cx-barW/2), float32(topY)),
				Max: f32.Pt(float32(cx+barW/2), float32(botY)),
			},
			Fill: col,
		}.Paint(c)

		// Volume bar
		yv, _ := yVol.Map(b.Volume)
		volCol := color.NRGBA{R: col.R, G: col.G, B: col.B, A: 0xB0}
		plot.Bar{
			Rect: plot.Rectangle{
				Min: f32.Pt(float32(cx-barW/2), float32(yv)),
				Max: f32.Pt(float32(cx+barW/2), volBot),
			},
			Fill: volCol,
		}.Paint(c)
	}

	// Main pane overlays (MA or BOLL)
	paintSeries := func(series []float64, yScale plot.ScaleLinear, stroke color.NRGBA, w float32) {
		if len(series) < end {
			return
		}
		var pts []f32.Point
		for i := 0; i < n; i++ {
			v := series[start+i]
			if math.IsNaN(v) || math.IsInf(v, 0) {
				if len(pts) > 1 {
					plot.Line{Points: pts, Stroke: stroke, Width: w}.Paint(c)
				}
				pts = pts[:0]
				continue
			}
			cx := plotLeft + (float64(i)+0.5)*step
			if py, ok := yScale.Map(v); ok {
				pts = append(pts, f32.Pt(float32(cx), float32(py)))
			}
		}
		if len(pts) > 1 {
			plot.Line{Points: pts, Stroke: stroke, Width: w}.Paint(c)
		}
	}

	switch k.overlay {
	case OverlayMA:
		paintSeries(k.ind.MA5, yPrice, mc.MA5, dp(1.2))
		paintSeries(k.ind.MA10, yPrice, mc.MA10, dp(1.2))
		paintSeries(k.ind.MA20, yPrice, mc.MA20, dp(1.2))
		paintSeries(k.ind.MA60, yPrice, mc.MA60, dp(1.2))
	case OverlayBOLL:
		paintSeries(k.ind.BollUpper, yPrice, mc.BollUp, dp(1.2))
		paintSeries(k.ind.BollMid, yPrice, mc.BollMid, dp(1.2))
		paintSeries(k.ind.BollLower, yPrice, mc.BollLo, dp(1.2))
	}

	// Volume MAs
	paintSeries(k.ind.VolMA5, yVol, mc.MA5, dp(1))
	paintSeries(k.ind.VolMA10, yVol, mc.MA10, dp(1))

	// Volume Profile (VPVR) on left edge of main pane
	if k.showVPVR {
		vp := indicator.VolumeProfile(vis, 20)
		maxBVol := 0.0
		for _, b := range vp {
			if b.TotalVol > maxBVol {
				maxBVol = b.TotalVol
			}
		}
		if maxBVol > 0 {
			maxBarLen := (plotRight - plotLeft) * 0.22
			for _, b := range vp {
				yLo, ok1 := yPrice.Map(b.PriceLow)
				yHi, ok2 := yPrice.Map(b.PriceHigh)
				if !ok1 || !ok2 {
					continue
				}
				wBuy := (b.BuyVol / maxBVol) * maxBarLen
				wSell := (b.SellVol / maxBVol) * maxBarLen
				plot.Bar{
					Rect: plot.Rectangle{Min: f32.Pt(float32(plotLeft), float32(yHi)), Max: f32.Pt(float32(plotLeft+wBuy), float32(yLo))},
					Fill: color.NRGBA{R: mc.Up.R, G: mc.Up.G, B: mc.Up.B, A: 0x38},
				}.Paint(c)
				plot.Bar{
					Rect: plot.Rectangle{Min: f32.Pt(float32(plotLeft+wBuy), float32(yHi)), Max: f32.Pt(float32(plotLeft+wBuy+wSell), float32(yLo))},
					Fill: color.NRGBA{R: mc.Down.R, G: mc.Down.G, B: mc.Down.B, A: 0x38},
				}.Paint(c)
				if b.IsPOC {
					yMid := float32((yLo + yHi) / 2)
					plot.CrossLine{At: f32.Pt(0, yMid), Horizontal: true, Stroke: color.NRGBA{R: 0xE8, G: 0x79, B: 0xF9, A: 0xB0}, Width: dp(1)}.Paint(c)
				}
			}
		}
	}

	// Buy/Sell resonance signal dots
	if k.showSignals {
		for _, sig := range k.ind.Signals {
			if sig.Index < start || sig.Index >= end {
				continue
			}
			li := sig.Index - start
			cx := plotLeft + (float64(li)+0.5)*step
			if sig.Direction == "buy" {
				if py, ok := yPrice.Map(vis[li].Low); ok {
					plot.Dot{At: f32.Pt(float32(cx), float32(py)+dp(6)), Radius: dp(4), Fill: mc.Up}.Paint(c)
				}
			} else {
				if py, ok := yPrice.Map(vis[li].High); ok {
					plot.Dot{At: f32.Pt(float32(cx), float32(py)-dp(6)), Radius: dp(4), Fill: mc.Down}.Paint(c)
				}
			}
		}
	}

	// TD Sequential Nine-Turn (9转) completion markers
	if k.showNineTurn && len(k.ind.NineTurn) >= end {
		for i := 0; i < n; i++ {
			nt := k.ind.NineTurn[start+i]
			if nt != 9 && nt != -9 {
				continue
			}
			cx := plotLeft + (float64(i)+0.5)*step
			if nt == 9 {
				if py, ok := yPrice.Map(vis[i].High); ok {
					plot.Dot{At: f32.Pt(float32(cx), float32(py)-dp(12)), Radius: dp(3.5), Fill: theme.RGB(0xF59E0B)}.Paint(c)
				}
			} else {
				if py, ok := yPrice.Map(vis[i].Low); ok {
					plot.Dot{At: f32.Pt(float32(cx), float32(py)+dp(12)), Radius: dp(3.5), Fill: theme.RGB(0x38BDF8)}.Paint(c)
				}
			}
		}
	}

	// Automatic MACD/RSI Divergence markers
	if k.showDivergence {
		for _, div := range k.ind.Divergences {
			if div.Index < start || div.Index >= end {
				continue
			}
			li := div.Index - start
			cx := plotLeft + (float64(li)+0.5)*step
			if div.Direction == "bull" {
				if py, ok := yPrice.Map(vis[li].Low); ok {
					plot.Dot{At: f32.Pt(float32(cx), float32(py)+dp(17)), Radius: dp(3.5), Fill: theme.RGB(0xC084FC)}.Paint(c)
				}
			} else {
				if py, ok := yPrice.Map(vis[li].High); ok {
					plot.Dot{At: f32.Pt(float32(cx), float32(py)-dp(17)), Radius: dp(3.5), Fill: theme.RGB(0xFB7185)}.Paint(c)
				}
			}
		}
	}

	// User drawings (TrendLine & MeasureBox)
	paintDrawing := func(d drawing) {
		switch d.tool {
		case DrawTrendLine:
			col := theme.RGB(0xFBBF24)
			plot.Line{Points: []f32.Point{d.a, d.b}, Stroke: col, Width: dp(1.6)}.Paint(c)
			plot.Dot{At: d.a, Radius: dp(3), Fill: col}.Paint(c)
			plot.Dot{At: d.b, Radius: dp(3), Fill: col}.Paint(c)
		case DrawMeasureBox:
			minX, maxX := min(d.a.X, d.b.X), max(d.a.X, d.b.X)
			minY, maxY := min(d.a.Y, d.b.Y), max(d.a.Y, d.b.Y)
			fill := color.NRGBA{R: theme.Primary.R, G: theme.Primary.G, B: theme.Primary.B, A: 0x26}
			plot.Bar{Rect: plot.Rectangle{Min: f32.Pt(minX, minY), Max: f32.Pt(maxX, maxY)}, Fill: fill}.Paint(c)
			plot.Line{Points: []f32.Point{
				f32.Pt(minX, minY), f32.Pt(maxX, minY),
				f32.Pt(maxX, maxY), f32.Pt(minX, maxY),
				f32.Pt(minX, minY),
			}, Stroke: theme.Primary, Width: dp(1)}.Paint(c)
		}
	}
	for _, d := range k.drawings {
		paintDrawing(d)
	}
	if k.activeDraw != nil {
		paintDrawing(*k.activeDraw)
	}

	// Sub-pane (MACD / KDJ / RSI)
	k.paintSubPane(c, dp, start, end, plotLeft, plotRight, step, barW, subTop, subBot, mc, paintSeries)

	// Bottom time axis
	tickCount := min(6, n)
	var xTicks []plot.AxisText
	if tickCount >= 2 {
		for t := 0; t < tickCount; t++ {
			idx := t * (n - 1) / (tickCount - 1)
			cx := plotLeft + (float64(idx)+0.5)*step
			lbl := vis[idx].Time
			if len(lbl) > 10 {
				lbl = lbl[5:]
			}
			xTicks = append(xTicks, plot.AxisText{Position: float32(cx), Text: lbl})
		}
	}
	plot.Axis{Side: plot.AxisBottom, At: subBot + dp(2), From: float32(plotLeft), To: float32(plotRight), TickSize: dp(3), Width: dp(1), Ticks: xTicks, Stroke: theme.Border, TextColor: theme.Muted, TextSize: unit.Sp(10)}.Paint(c)

	// Interactive crosshair
	if k.hovering && k.hoverIdx >= 0 {
		cx := float32(plotLeft + (float64(k.hoverIdx)+0.5)*step)
		crossCol := color.NRGBA{R: theme.Primary.R, G: theme.Primary.G, B: theme.Primary.B, A: 0xAA}
		plot.CrossLine{At: f32.Pt(cx, 0), Vertical: true, Stroke: crossCol, Width: dp(1)}.Paint(c)
		if k.hoverPos.Y >= mainTop && k.hoverPos.Y <= subBot {
			plot.CrossLine{At: f32.Pt(0, k.hoverPos.Y), Horizontal: true, Stroke: crossCol, Width: dp(1)}.Paint(c)
		}
	}
}

func (k *KLineView) paintSubPane(
	c plot.Canvas,
	dp func(float32) float32,
	start, end int,
	plotLeft, plotRight, step, barW float64,
	subTop, subBot float32,
	mc ui.MarketColors,
	paintSeries func([]float64, plot.ScaleLinear, color.NRGBA, float32),
) {
	n := end - start
	switch k.subMode {
	case SubMACD:
		minV, maxV := 0.0, 0.0
		for i := start; i < end && i < len(k.ind.DIF); i++ {
			for _, v := range []float64{k.ind.DIF[i], k.ind.DEA[i], k.ind.MACDHist[i]} {
				if v < minV {
					minV = v
				}
				if v > maxV {
					maxV = v
				}
			}
		}
		if maxV == minV {
			minV, maxV = -1, 1
		}
		pad := (maxV - minV) * 0.12
		ySub := plot.ScaleLinear{Domain: [2]float64{minV - pad, maxV + pad}, Range: [2]float64{float64(subBot), float64(subTop)}}
		yZero, _ := ySub.Map(0)
		plot.CrossLine{At: f32.Pt(0, float32(yZero)), Horizontal: true, Stroke: theme.Border, Width: dp(0.75)}.Paint(c)

		for i := 0; i < n && start+i < len(k.ind.MACDHist); i++ {
			v := k.ind.MACDHist[start+i]
			cx := plotLeft + (float64(i)+0.5)*step
			yv, _ := ySub.Map(v)
			col := mc.Up
			if v < 0 {
				col = mc.Down
			}
			plot.Bar{
				Rect: plot.Rectangle{
					Min: f32.Pt(float32(cx-barW*0.35), float32(math.Min(yv, yZero))),
					Max: f32.Pt(float32(cx+barW*0.35), float32(math.Max(yv, yZero))),
				},
				Fill: col,
			}.Paint(c)
		}
		paintSeries(k.ind.DIF, ySub, mc.MA5, dp(1.2))
		paintSeries(k.ind.DEA, ySub, mc.MA10, dp(1.2))
		paintSubAxis(c, dp, ySub, plotRight, subTop, subBot)

	case SubKDJ:
		ySub := plot.ScaleLinear{Domain: [2]float64{-10, 110}, Range: [2]float64{float64(subBot), float64(subTop)}}
		for _, ref := range []float64{20, 80} {
			if yr, ok := ySub.Map(ref); ok {
				plot.CrossLine{At: f32.Pt(0, float32(yr)), Horizontal: true, Stroke: theme.Border, Width: dp(0.75)}.Paint(c)
			}
		}
		paintSeries(k.ind.K, ySub, mc.MA5, dp(1.2))
		paintSeries(k.ind.D, ySub, mc.MA10, dp(1.2))
		paintSeries(k.ind.J, ySub, mc.MA20, dp(1.2))
		paintSubAxis(c, dp, ySub, plotRight, subTop, subBot)

	case SubRSI:
		ySub := plot.ScaleLinear{Domain: [2]float64{0, 100}, Range: [2]float64{float64(subBot), float64(subTop)}}
		for _, ref := range []float64{30, 70} {
			if yr, ok := ySub.Map(ref); ok {
				plot.CrossLine{At: f32.Pt(0, float32(yr)), Horizontal: true, Stroke: theme.Border, Width: dp(0.75)}.Paint(c)
			}
		}
		paintSeries(k.ind.RSI6, ySub, mc.MA5, dp(1.2))
		paintSeries(k.ind.RSI12, ySub, mc.MA10, dp(1.2))
		paintSeries(k.ind.RSI24, ySub, mc.MA20, dp(1.2))
		paintSubAxis(c, dp, ySub, plotRight, subTop, subBot)
	}
}

func paintSubAxis(c plot.Canvas, dp func(float32) float32, ySub plot.ScaleLinear, plotRight float64, subTop, subBot float32) {
	ticks := ySub.Ticks(3)
	out := make([]plot.AxisText, 0, len(ticks))
	for _, tv := range ticks {
		if py, ok := ySub.Map(tv); ok {
			out = append(out, plot.AxisText{Position: float32(py), Text: fmt.Sprintf("%.1f", tv)})
		}
	}
	plot.Axis{Side: plot.AxisRight, At: float32(plotRight), From: subTop, To: subBot, TickSize: dp(3), Width: dp(1), Ticks: out, Stroke: theme.Border, TextColor: theme.Muted, TextSize: unit.Sp(10)}.Paint(c)
}

func (k *KLineView) paintIntraday(gtx core.C, size image.Point, mc ui.MarketColors) {
	pts := k.intraday
	if len(pts) == 0 {
		return
	}
	dp := func(v float32) float32 { return float32(gtx.Dp(unit.Dp(v))) }
	padL, padR, padT, padB := dp(10), dp(62), dp(14), dp(24)
	plotLeft := float64(padL)
	plotRight := float64(size.X) - float64(padR)
	plotTop := float64(padT)
	plotBot := float64(size.Y) - float64(padB)
	if plotRight <= plotLeft+20 || plotBot <= plotTop+20 {
		return
	}

	c := plot.Canvas{Context: gtx, Bounds: image.Rectangle{Max: size}}
	n := len(pts)
	slots := max(n, 240)
	step := (plotRight - plotLeft) / float64(slots)

	if k.hovering && float64(k.hoverPos.X) >= plotLeft && float64(k.hoverPos.X) <= plotRight {
		idx := int((float64(k.hoverPos.X) - plotLeft) / step)
		if idx >= 0 && idx < n {
			k.hoverIdx = idx
		} else {
			k.hoverIdx = -1
		}
	} else {
		k.hoverIdx = -1
	}

	base := k.prevClose
	if base <= 0 {
		base = pts[0].Price
	}
	maxDev := 0.01 * base
	for _, p := range pts {
		if d := math.Abs(p.Price - base); d > maxDev {
			maxDev = d
		}
	}
	maxDev *= 1.15
	yScale := plot.ScaleLinear{Domain: [2]float64{base - maxDev, base + maxDev}, Range: [2]float64{plotBot, plotTop}}

	// PrevClose reference line
	if yBase, ok := yScale.Map(base); ok {
		plot.CrossLine{At: f32.Pt(0, float32(yBase)), Horizontal: true, Stroke: theme.Muted, Width: dp(1)}.Paint(c)
	}

	priceLine := make([]f32.Point, 0, n)
	avgLine := make([]f32.Point, 0, n)
	for i, p := range pts {
		cx := float32(plotLeft + float64(i)*step)
		if py, ok := yScale.Map(p.Price); ok {
			priceLine = append(priceLine, f32.Pt(cx, float32(py)))
		}
		if ay, ok := yScale.Map(p.Avg); ok {
			avgLine = append(avgLine, f32.Pt(cx, float32(ay)))
		}
	}
	plot.Line{Points: priceLine, Stroke: theme.Primary, Width: dp(1.6)}.Paint(c)
	plot.Line{Points: avgLine, Stroke: mc.VWAP, Width: dp(1.2)}.Paint(c)

	// Right axis
	yTicks := yScale.Ticks(5)
	axisTicks := make([]plot.AxisText, 0, len(yTicks))
	for _, tv := range yTicks {
		if py, ok := yScale.Map(tv); ok {
			axisTicks = append(axisTicks, plot.AxisText{Position: float32(py), Text: fmt.Sprintf("%.2f", tv)})
		}
	}
	plot.Axis{Side: plot.AxisRight, At: float32(plotRight), From: float32(plotTop), To: float32(plotBot), TickSize: dp(3), Width: dp(1), Ticks: axisTicks, Stroke: theme.Border, TextColor: theme.Muted, TextSize: unit.Sp(10)}.Paint(c)

	if k.hovering && k.hoverIdx >= 0 {
		cx := float32(plotLeft + float64(k.hoverIdx)*step)
		crossCol := color.NRGBA{R: theme.Primary.R, G: theme.Primary.G, B: theme.Primary.B, A: 0xAA}
		plot.CrossLine{At: f32.Pt(cx, 0), Vertical: true, Stroke: crossCol, Width: dp(1)}.Paint(c)
	}
}

func isFinite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}
