//go:build windows

package godesktop

import (
	"context"
	"fmt"
	"github.com/VaalaCat/go-desktop/backend/windows"
	"github.com/VaalaCat/go-desktop/desktop"
	"strings"
)

func nativeProvider(ctx context.Context, o options) (desktop.Provider, error) {
	if o.x11TemporaryTextKeymap {
		return nil, fmt.Errorf("go-desktop: X11 temporary text keymap is X11-specific")
	}
	if k := strings.ToLower(o.backend); k != "" && k != "auto" && k != "windows" {
		return nil, fmt.Errorf("go-desktop: unsupported Windows backend %q", k)
	}
	if o.spec.Virtual {
		return nil, fmt.Errorf("go-desktop: Windows requires an already enabled signed virtual display driver; use WithDisplay")
	}
	if o.renderNode != "" {
		return nil, fmt.Errorf("go-desktop: DRM render nodes are Linux-only")
	}
	return openOptionalProvider(ctx, o, func(o options) desktop.Provider {
		return windows.NewProvider(windows.Options{FPS: o.fps, AllowInput: o.input, AllowClipboard: o.clipboard, AllowResize: o.resize, AllowVirtualOutputManagement: o.manageVirtual, IndependentCursor: o.cursor, NativeSurfaces: o.native, PreferNativeSurfaces: (o.cursor || o.optionalCapabilities) && !o.cpuCapture})
	})
}
