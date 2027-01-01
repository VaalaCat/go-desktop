//go:build windows

package cli

import (
	"context"
	"fmt"
	backend "github.com/VaalaCat/go-desktop/backend/windows"
	"github.com/VaalaCat/go-desktop/desktop"
)

func nativeProvider(ctx context.Context, o nativeOptions) (desktop.Provider, error) {
	if o.temporaryTextKeymap {
		return nil, fmt.Errorf("temporary Unicode keymap is X11-specific")
	}
	if o.trustDamage || o.coalesceDamage {
		return nil, fmt.Errorf("trust-damage/coalesce-damage are X11-specific")
	}
	if o.dmabufNode != "" {
		return nil, fmt.Errorf("dmabuf-render-node is Linux only")
	}
	if o.backend == "windows-surface" {
		o.nativeSurfaces = true
		o.backend = "windows"
	}
	if o.backend != "" && o.backend != "auto" && o.backend != "windows" {
		return nil, fmt.Errorf("unknown native backend %q", o.backend)
	}
	if o.virtual {
		return nil, fmt.Errorf("windows: virtual display creation requires an externally configured signed IddCx driver; select its active display ID instead")
	}
	return prepareNativeProvider(ctx, o, func(o nativeOptions) desktop.Provider {
		return backend.NewProvider(backend.Options{FPS: o.fps, AllowResize: o.resize, AllowVirtualOutputManagement: o.manageVirtual, NativeSurfaces: o.nativeSurfaces, PreferNativeSurfaces: o.optionalRights && !o.cpuCapture, AllowInput: o.input, AllowClipboard: o.clipboard, IndependentCursor: o.independentCursor, RequireDXGI: o.requireDXGI, ShowsCursor: o.showCursor})
	})
}
