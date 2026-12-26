//go:build linux && !android

package godesktop

import (
	"context"
	"fmt"
	"image"

	"github.com/VaalaCat/go-desktop/backend/wayland"
	"github.com/VaalaCat/go-desktop/backend/wayland/portal"
	"github.com/VaalaCat/go-desktop/backend/x11"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/internal/nativebackend"
)

func nativeProvider(ctx context.Context, o options) (desktop.Provider, error) {
	managed := o.spec.Virtual && o.spec.Size == (image.Point{})
	if o.spec.Virtual && !managed {
		return nil, fmt.Errorf("go-desktop: Linux virtual output dimensions are controlled by the compositor; use WithManagedVirtualDisplay")
	}
	if o.manageVirtual {
		return nil, desktop.ErrUnsupportedDisplayMode
	}
	discovery := nativebackend.Options{Backend: o.backend, Input: o.input, Clipboard: o.clipboard, SeparateCursor: o.cursor, NativeSurfaces: o.native, Resize: o.resize, ManagedVirtual: managed, DisplayID: o.spec.DisplayID}
	if o.optionalCapabilities {
		discovery.Clipboard, discovery.SeparateCursor, discovery.Resize = false, false, false
	}
	k, err := nativebackend.Select(ctx, discovery)
	if err != nil {
		return nil, err
	}
	if managed && k != "portal" {
		return nil, fmt.Errorf("go-desktop: managed virtual output requires Portal; use WithBackend(\"portal\")")
	}
	if o.x11TemporaryTextKeymap && k != "x11" {
		return nil, fmt.Errorf("go-desktop: X11 temporary text keymap is X11-specific")
	}
	switch k {
	case "x11":
		if o.native {
			return nil, fmt.Errorf("go-desktop: X11 native GPU surfaces unavailable")
		}
		return openOptionalProvider(ctx, o, func(o options) desktop.Provider {
			return x11.NewProvider(x11.Options{FPS: o.fps, AllowInput: o.input, AllowClipboard: o.clipboard, AllowResize: o.resize, AllowTemporaryTextKeymap: o.x11TemporaryTextKeymap})
		})
	case "wayland":
		if o.native && o.renderNode == "" {
			return nil, fmt.Errorf("go-desktop: native Wayland GPU capture requires WithRenderNode")
		}
		if o.cursor && !o.optionalCapabilities {
			return nil, fmt.Errorf("go-desktop: selected direct Wayland backend does not provide separate cursor; select Portal")
		}
		return openOptionalProvider(ctx, o, func(o options) desktop.Provider {
			return wayland.NewProvider(wayland.Options{AllowInput: o.input, AllowClipboard: o.clipboard, DMABufRenderNode: o.renderNode, AllowDisplayModeChange: o.resize})
		})
	case "portal":
		if o.native || o.renderNode != "" {
			return nil, fmt.Errorf("go-desktop: Portal native GPU surfaces unavailable; select compatible Wayland DMA-BUF backend explicitly")
		}
		if o.resize && !o.optionalCapabilities {
			return nil, desktop.ErrUnsupportedDisplayMode
		}
		if o.spec.DisplayID != "" {
			return nil, portal.ErrSelectThroughPortal
		}
		return nativebackend.PortalProvider(o.input, o.clipboard, o.cursor, o.optionalCapabilities, o.portalRestorePath), nil
	default:
		return nil, fmt.Errorf("go-desktop: unknown Linux backend %q", k)
	}
}
