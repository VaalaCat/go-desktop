//go:build android || ios || (!linux && !darwin && !windows)

package cli

import (
	"context"
	"fmt"
	"github.com/VaalaCat/go-desktop/desktop"
	"runtime"
)

func nativeProvider(_ context.Context, o nativeOptions) (desktop.Provider, error) {
	return nil, fmt.Errorf("native desktop provider unavailable on %s; use serve for a synthetic or caller-provided source", runtime.GOOS)
}
