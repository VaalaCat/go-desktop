//go:build darwin && !ios

package cli

import (
	"context"
	"fmt"
	"github.com/VaalaCat/go-desktop/backend/darwin"
	"github.com/VaalaCat/go-desktop/desktop"
)

func nativeProvider(ctx context.Context, o nativeOptions) (desktop.Provider, error) {
	if o.managedVirtual {
		return nil, fmt.Errorf("macOS virtual display requires explicit dimensions; use -virtual")
	}
	if o.temporaryTextKeymap {
		return nil, fmt.Errorf("temporary Unicode keymap is X11-specific")
	}
	if o.trustDamage || o.coalesceDamage {
		return nil, fmt.Errorf("trust-damage/coalesce-damage are X11-specific")
	}
	if o.dmabufNode != "" {
		return nil, fmt.Errorf("dmabuf-render-node is Linux only")
	}
	if o.backend == "darwin-surface" {
		o.nativeSurfaces = true
		o.backend = "darwin"
	}
	if o.backend != "" && o.backend != "auto" && o.backend != "darwin" {
		return nil, fmt.Errorf("unknown native backend %q", o.backend)
	}
	if o.requireDXGI || o.showCursor {
		return nil, fmt.Errorf("DXGI/GDI options are Windows-specific")
	}
	return prepareNativeProvider(ctx, o, func(o nativeOptions) desktop.Provider {
		return darwin.NewProvider(darwin.Options{FPS: o.fps, AllowResize: o.resize, NativeSurfaces: o.nativeSurfaces, PreferNativeSurfaces: o.optionalRights && !o.cpuCapture, AllowInput: o.input, AllowClipboard: o.clipboard, IndependentCursor: o.independentCursor, AllowPrivateVirtual: o.virtual, VirtualName: o.name, VirtualSerial: o.serial})
	})
}
