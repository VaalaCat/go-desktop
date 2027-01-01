//go:build darwin && !ios

package godesktop

import (
	"context"
	"fmt"
	"github.com/VaalaCat/go-desktop/backend/darwin"
	"github.com/VaalaCat/go-desktop/desktop"
	"image"
	"strings"
)

func nativeProvider(ctx context.Context, o options) (desktop.Provider, error) {
	if o.spec.Virtual && o.spec.Size == (image.Point{}) {
		return nil, fmt.Errorf("go-desktop: macOS requires explicit virtual display dimensions")
	}
	if o.x11TemporaryTextKeymap {
		return nil, fmt.Errorf("go-desktop: X11 temporary text keymap is X11-specific")
	}
	if k := strings.ToLower(o.backend); k != "" && k != "auto" && k != "darwin" {
		return nil, fmt.Errorf("go-desktop: unsupported macOS backend %q", k)
	}
	if o.renderNode != "" {
		return nil, fmt.Errorf("go-desktop: DRM render nodes are Linux-only")
	}
	return openOptionalProvider(ctx, o, func(o options) desktop.Provider {
		return darwin.NewProvider(darwin.Options{FPS: o.fps, AllowInput: o.input, AllowClipboard: o.clipboard, AllowResize: o.resize, IndependentCursor: o.cursor, NativeSurfaces: o.native, PreferNativeSurfaces: (o.cursor || o.optionalCapabilities) && !o.cpuCapture, AllowPrivateVirtual: o.spec.Virtual})
	})
}
