package ui

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/dyike/keel/gio/font"
	"github.com/dyike/keel/gio/font/opentype"
	"github.com/dyike/keel/ui/theme"
)

var initFontsOnce sync.Once

// InitFonts resolves and prioritizes the OS-configured system fonts.
// macOS and Windows already match native system fonts via Keel's default Face/MonoFace;
// on Linux we query fontconfig (fc-match) so the app follows the user's system sans, CJK, and monospace fonts.
func InitFonts() {
	initFontsOnce.Do(func() {
		if runtime.GOOS != "linux" {
			return
		}

		// 1. Resolve system sans-serif + CJK fallback chain from fontconfig.
		var families []string
		seen := make(map[string]struct{})
		addFamily := func(name string) {
			name = strings.TrimSpace(name)
			if name == "" {
				return
			}
			// fc-match may return comma-separated localized aliases; take the first.
			if idx := strings.IndexByte(name, ','); idx > 0 {
				name = strings.TrimSpace(name[:idx])
			}
			if _, ok := seen[name]; ok {
				return
			}
			seen[name] = struct{}{}
			families = append(families, name)
		}

		addFamily(fcMatch("sans-serif", "%{family}"))
		for _, fam := range fcMatchList("sans-serif:lang=zh-cn", "%{family}", 6) {
			if strings.Contains(fam, "CJK") || strings.Contains(fam, "SC") || strings.Contains(fam, "Hei") || strings.Contains(fam, "PingFang") {
				addFamily(fam)
				break
			}
		}
		addFamily("Noto Sans CJK SC")
		addFamily("Noto Sans SC")
		addFamily("Go")

		theme.Material.Face = font.Typeface(strings.Join(families, ", ") + ", " + string(theme.EmojiFace))

		// 2. Resolve system monospace font (Regular + Bold) from fontconfig and bind it
		// to "SF Mono" (the highest-priority slot in theme.MonoFace) so .Mono() uses the system monospace font.
		regPath := fcMatch("monospace", "%{file}")
		boldPath := fcMatch("monospace:weight=bold", "%{file}")

		var extra []font.FontFace
		if regPath != "" {
			extra = append(extra, loadAliasedFont(regPath, "SF Mono", font.Normal)...)
		}
		if boldPath != "" && boldPath != regPath {
			extra = append(extra, loadAliasedFont(boldPath, "SF Mono", font.Bold)...)
		}
		if len(extra) > 0 {
			theme.Material.Shaper = theme.NewShaper(extra...)
		}
	})
}

func fcMatch(pattern, format string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(ctx, "fc-match", "-f", format+"\n", pattern).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func fcMatchList(pattern, format string, limit int) []string {
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(ctx, "fc-match", "-s", "-f", format+"\n", pattern).Output()
	if err != nil {
		return nil
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if limit > 0 && len(lines) > limit {
		lines = lines[:limit]
	}
	return lines
}

func loadAliasedFont(path string, alias font.Typeface, weight font.Weight) []font.FontFace {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	faces, err := opentype.ParseCollection(data)
	if err != nil || len(faces) == 0 {
		return nil
	}
	out := make([]font.FontFace, 0, len(faces))
	for _, f := range faces {
		f.Font.Typeface = alias
		f.Font.Weight = weight
		out = append(out, f)
	}
	return out
}
