//go:build linux

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/dyike/keel/ui/window"
)

// raiseWindow brings an already-open window to the foreground and focuses it.
// On Linux Wayland, Gio's ActionRaise is a no-op because xdg-shell forbids
// unprompted focus stealing, so we also ask the active compositor (Hyprland/Sway)
// via its native IPC to focus our process window.
func raiseWindow(w *window.Window) {
	if w == nil || w.Closed() {
		return
	}
	w.Raise()

	pid := os.Getpid()
	switch {
	case os.Getenv("HYPRLAND_INSTANCE_SIGNATURE") != "":
		go runFocusCmd("hyprctl", "dispatch", "focuswindow", fmt.Sprintf("pid:%d", pid))
	case os.Getenv("SWAYSOCK") != "":
		go runFocusCmd("swaymsg", fmt.Sprintf("[pid=%d] focus", pid))
	}
}

func runFocusCmd(name string, args ...string) {
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	_ = exec.CommandContext(ctx, name, args...).Run()
}
