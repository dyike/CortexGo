//go:build !linux

package main

import "github.com/dyike/keel/ui/window"

// raiseWindow brings an already-open window to the foreground and focuses it.
func raiseWindow(w *window.Window) {
	if w == nil || w.Closed() {
		return
	}
	w.Raise()
}
