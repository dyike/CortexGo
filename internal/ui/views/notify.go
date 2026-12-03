package views

import "github.com/dyike/keel/ui/kit"

// ToastFunc pushes a top-floating auto-dismissing notification via Keel's Notifier.
type ToastFunc func(tone kit.Tone, title, body string)

func emitToast(fn ToastFunc, tone kit.Tone, title, body string) {
	if fn != nil {
		fn(tone, title, body)
	}
}
