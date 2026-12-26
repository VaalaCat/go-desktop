package main

import (
	"context"
	"errors"
	"runtime"

	"github.com/VaalaCat/go-desktop/desktop"
)

// Linux X11/wlroots support mapped text, not arbitrary Unicode on every
// keymap. Never interpret a truthful unsupported Chinese response as a failure
// of the mapped text implementation, nor silently fall back to clipboard.
func checkNativeText(ctx context.Context, sink desktop.TextSink) (bool, error) {
	if runtime.GOOS == "linux" {
		if err := sink.TypeText(ctx, " ABC"); err != nil {
			return false, err
		}
	}
	err := sink.TypeText(ctx, " 中文测试")
	if runtime.GOOS == "linux" && errors.Is(err, desktop.ErrUnsupportedInput) {
		return false, nil
	}
	return err == nil, err
}
