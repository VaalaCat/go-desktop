//go:build android || ios || (!linux && !darwin && !windows)

package godesktop

import (
	"context"
	"fmt"
	"github.com/VaalaCat/go-desktop/desktop"
	"runtime"
)

func nativeProvider(_ context.Context, o options) (desktop.Provider, error) {
	return nil, fmt.Errorf("go-desktop: native provider unavailable on %s; use WithProvider", runtime.GOOS)
}
