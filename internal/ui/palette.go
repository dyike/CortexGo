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
	InitFonts()
	dark := theme.Dark()
	dark.Bg = theme.RGB(0x111215)
	dark.Surface = theme.RGB(0x181A1F)
	dark.Subtle = theme.RGB(0x23262E)
	dark.SubtleHover = theme.RGB(0x2D313B)
	dark.Border = color.NRGBA{R: 0xFF, G: 0xFF, B: 0xFF, A: 0x14}
	dark.Outline = color.NRGBA{R: 0xFF, G: 0xFF, B: 0xFF, A: 0x1C}
	dark.Frameless = false
	dark.Text = theme.RGB(0xECEEF2)
	dark.Muted = theme.RGB(0x888E9A)
	dark.Primary = theme.RGB(0x4F8EF7)
	dark.PrimaryHover = theme.RGB(0x3B7CE6)
	dark.PrimaryText = theme.RGB(0x7AB3FF)
	dark.Highlight = color.NRGBA{R: 0x4F, G: 0x8E, B: 0xF7, A: 0x34}
	theme.Register("cortex-dark", dark)

	light := theme.Light()
	light.Bg = theme.RGB(0xF1F2F6)
	light.Surface = theme.RGB(0xFFFFFF)
	light.Subtle = theme.RGB(0xE6E8EE)
	light.SubtleHover = theme.RGB(0xDCDFE7)
	light.Border = color.NRGBA{R: 0x0F, G: 0x17, B: 0x2A, A: 0x1A}
	light.Outline = color.NRGBA{R: 0x0F, G: 0x17, B: 0x2A, A: 0x24}
	light.Frameless = false
	light.Text = theme.RGB(0x111827)
	light.Muted = theme.RGB(0x64748B)
	light.Primary = theme.RGB(0x2563EB)
	light.PrimaryHover = theme.RGB(0x1D4ED8)
	light.PrimaryText = theme.RGB(0x1D4ED8)
	light.Highlight = color.NRGBA{R: 0x25, G: 0x63, B: 0xEB, A: 0x1E}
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
