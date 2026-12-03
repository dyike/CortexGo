package ui

import (
	"image/color"

	"github.com/dyike/keel/ui/theme"
)

// MarketColors holds semantic colors for price movements.
type MarketColors struct {
	Up      color.NRGBA
	Down    color.NRGBA
	Flat    color.NRGBA
	UpBg    color.NRGBA
	DownBg  color.NRGBA
	MA5     color.NRGBA
	MA10    color.NRGBA
	MA20    color.NRGBA
	MA60    color.NRGBA
	BollUp  color.NRGBA
	BollMid color.NRGBA
	BollLo  color.NRGBA
	VWAP    color.NRGBA
}

// GetMarketColors returns market movement colors for the given scheme ("cn" or "us").
func GetMarketColors(scheme string) MarketColors {
	red := theme.RGB(0xF05252)
	green := theme.RGB(0x22C55E)
	redBg := color.NRGBA{R: 0xF0, G: 0x52, B: 0x52, A: 0x1A}
	greenBg := color.NRGBA{R: 0x22, G: 0xC5, B: 0x5E, A: 0x1A}

	mc := MarketColors{
		Up:      red,
		Down:    green,
		Flat:    theme.RGB(0x8B949E),
		UpBg:    redBg,
		DownBg:  greenBg,
		MA5:     theme.RGB(0xF59E0B),
		MA10:    theme.RGB(0x38BDF8),
		MA20:    theme.RGB(0xC084FC),
		MA60:    theme.RGB(0x22C55E),
		BollUp:  theme.RGB(0xF59E0B),
		BollMid: theme.RGB(0xCBD5E1),
		BollLo:  theme.RGB(0x38BDF8),
		VWAP:    theme.RGB(0xF59E0B),
	}
	if scheme == "us" {
		mc.Up, mc.Down = green, red
		mc.UpBg, mc.DownBg = greenBg, redBg
	}
	return mc
}

// DeltaColor returns Up, Down, or Flat color based on delta.
func (m MarketColors) DeltaColor(delta float64) color.NRGBA {
	if delta > 0 {
		return m.Up
	}
	if delta < 0 {
		return m.Down
	}
	return m.Flat
}

// DeltaBg returns subtle badge background for delta.
func (m MarketColors) DeltaBg(delta float64) color.NRGBA {
	if delta > 0 {
		return m.UpBg
	}
	if delta < 0 {
		return m.DownBg
	}
	return color.NRGBA{R: 0x8B, G: 0x94, B: 0x9E, A: 0x16}
}

// RegisterThemes registers CortexGo's balanced tonal themes:
// subtle outlines on interactive controls, quiet hairlines on primary surfaces, zero inner-box clutter.
func RegisterThemes() {
	dark := theme.Dark()
	dark.Bg = theme.RGB(0x0E1117)
	dark.Surface = theme.RGB(0x141922)
	dark.Subtle = theme.RGB(0x1B222E)
	dark.SubtleHover = theme.RGB(0x232B3A)
	dark.Border = color.NRGBA{R: 0xFF, G: 0xFF, B: 0xFF, A: 0x16}
	dark.Outline = color.NRGBA{R: 0xFF, G: 0xFF, B: 0xFF, A: 0x1A}
	dark.Frameless = false
	dark.Text = theme.RGB(0xE6EDF3)
	dark.Muted = theme.RGB(0x7D8590)
	dark.Primary = theme.RGB(0x3B82F6)
	dark.PrimaryHover = theme.RGB(0x2563EB)
	dark.PrimaryText = theme.RGB(0x60A5FA)
	dark.Highlight = color.NRGBA{R: 0x3B, G: 0x82, B: 0xF6, A: 0x1F}
	theme.Register("cortex-dark", dark)

	light := theme.Light()
	light.Bg = theme.RGB(0xF6F7F9)
	light.Surface = theme.RGB(0xFFFFFF)
	light.Subtle = theme.RGB(0xEEF1F5)
	light.SubtleHover = theme.RGB(0xE4E8EE)
	light.Border = color.NRGBA{R: 0x0F, G: 0x17, B: 0x2A, A: 0x14}
	light.Outline = color.NRGBA{R: 0x0F, G: 0x17, B: 0x2A, A: 0x18}
	light.Frameless = false
	light.Text = theme.RGB(0x111827)
	light.Muted = theme.RGB(0x6B7280)
	light.Primary = theme.RGB(0x2563EB)
	light.PrimaryHover = theme.RGB(0x1D4ED8)
	light.PrimaryText = theme.RGB(0x1D4ED8)
	theme.Register("cortex-light", light)
}

// ApplyTheme activates either "dark" or "light" CortexGo theme.
func ApplyTheme(mode string) {
	if mode == "light" {
		theme.Use("cortex-light")
		return
	}
	theme.Use("cortex-dark")
}
