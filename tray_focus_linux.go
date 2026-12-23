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
// via its native IPC to focus AND raise (bring_to_top) our process window.
func raiseWindow(w *window.Window) {
	if w == nil || w.Closed() {
		return
	}
	w.Raise()

	pid := os.Getpid()
	switch {
	case os.Getenv("HYPRLAND_INSTANCE_SIGNATURE") != "":
		go focusHyprlandWindow(pid)
	case os.Getenv("SWAYSOCK") != "":
		go runFocusCmd("swaymsg", fmt.Sprintf("[pid=%d] focus", pid))
	}
}

func focusHyprlandWindow(pid int) {
	// Hyprland 0.57+ uses Lua eval; floating windows require bring_to_top()
	// after focus() so they rise above other floating windows in z-order.
	luaCmd := fmt.Sprintf(
		`hl.dispatch(hl.dsp.focus({ window = "pid:%d" })); hl.dispatch(hl.dsp.window.bring_to_top())`,
		pid,
	)
	if runFocusCmd("hyprctl", "eval", luaCmd) == nil {
		return
	}
	// Fallback for legacy Hyprland (< 0.57) dispatcher syntax.
	if runFocusCmd("hyprctl", "dispatch", "focuswindow", fmt.Sprintf("pid:%d", pid)) == nil {
		_ = runFocusCmd("hyprctl", "dispatch", "bringactivetotop")
	}
}

func runFocusCmd(name string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	return exec.CommandContext(ctx, name, args...).Run()
}
