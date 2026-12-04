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

// RegisterThemes registers CortexGo's refined obsidian-charcoal dark & crisp-neutral light themes
// inspired by modern native macOS workspaces (Claude Desktop / Linear / Herdr):
// neutral surfaces, hairline dividers, and calm non-garish highlights.
func RegisterThemes() {
	dark := theme.Dark()
	dark.Bg = theme.RGB(0x141416)
	dark.Surface = theme.RGB(0x1B1B1E)
	dark.Subtle = theme.RGB(0x26262A)
	dark.SubtleHover = theme.RGB(0x303036)
	dark.Border = color.NRGBA{R: 0xFF, G: 0xFF, B: 0xFF, A: 0x12}
	dark.Outline = color.NRGBA{R: 0xFF, G: 0xFF, B: 0xFF, A: 0x16}
	dark.Frameless = false
	dark.Text = theme.RGB(0xECECEF)
	dark.Muted = theme.RGB(0x84848D)
	dark.Primary = theme.RGB(0x4F8EF7)
	dark.PrimaryHover = theme.RGB(0x3B7CE6)
	dark.PrimaryText = theme.RGB(0x7AB3FF)
	dark.Highlight = color.NRGBA{R: 0x4F, G: 0x8E, B: 0xF7, A: 0x38}
	theme.Register("cortex-dark", dark)

	light := theme.Light()
	light.Bg = theme.RGB(0xFAFAFB)
	light.Surface = theme.RGB(0xFFFFFF)
	light.Subtle = theme.RGB(0xF1F1F4)
	light.SubtleHover = theme.RGB(0xE7E7EC)
	light.Border = color.NRGBA{R: 0x00, G: 0x00, B: 0x00, A: 0x10}
	light.Outline = color.NRGBA{R: 0x00, G: 0x00, B: 0x00, A: 0x16}
	light.Frameless = false
	light.Text = theme.RGB(0x18181B)
	light.Muted = theme.RGB(0x71717A)
	light.Primary = theme.RGB(0x2563EB)
	light.PrimaryHover = theme.RGB(0x1D4ED8)
	light.PrimaryText = theme.RGB(0x1D4ED8)
	light.Highlight = color.NRGBA{R: 0x25, G: 0x63, B: 0xEB, A: 0x22}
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
