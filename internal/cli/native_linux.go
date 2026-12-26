//go:build linux && !android

package cli

import (
	"context"
	"fmt"

	"github.com/VaalaCat/go-desktop/backend/wayland"
	"github.com/VaalaCat/go-desktop/backend/wayland/portal"
	"github.com/VaalaCat/go-desktop/backend/x11"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/internal/nativebackend"
)

func nativeProvider(ctx context.Context, o nativeOptions) (desktop.Provider, error) {
	if o.requireDXGI || o.showCursor {
		return nil, fmt.Errorf("DXGI/GDI options are Windows-specific")
	}
	if o.manageVirtual {
		return nil, desktop.ErrUnsupportedDisplayMode
	}
	if o.virtual && !o.managedVirtual {
		return nil, fmt.Errorf("Linux virtual displays are compositor-sized; use -managed-virtual with Portal")
	}
	discovery := nativebackend.Options{Backend: o.backend, Input: o.input, Clipboard: o.clipboard, SeparateCursor: o.independentCursor, NativeSurfaces: o.nativeSurfaces || o.dmabufNode != "", Resize: o.resize, ManagedVirtual: o.managedVirtual, DisplayID: o.displayID}
	if o.optionalRights {
		discovery.Clipboard, discovery.SeparateCursor, discovery.Resize = false, false, false
	}
	kind, err := nativebackend.Select(ctx, discovery)
	if err != nil {
		return nil, err
	}
	if o.managedVirtual && kind != "portal" {
		return nil, fmt.Errorf("managed virtual output requires -backend portal")
	}
	if o.optionalRights && kind != "x11" {
		o.temporaryTextKeymap = false
	}
	if (o.temporaryTextKeymap || o.trustDamage || o.coalesceDamage) && kind != "x11" {
		return nil, fmt.Errorf("temporary Unicode keymap and trust-damage/coalesce-damage are X11-specific")
	}
	switch kind {
	case "x11":
		if o.nativeSurfaces || o.dmabufNode != "" {
			return nil, fmt.Errorf("x11 native surface capture unsupported; select compatible Wayland DMA-BUF backend")
		}
		return prepareNativeProvider(ctx, o, func(o nativeOptions) desktop.Provider {
			return x11.NewProvider(x11.Options{AllowResize: o.resize, AllowInput: o.input, AllowTemporaryTextKeymap: o.temporaryTextKeymap, AllowClipboard: o.clipboard, FPS: o.fps, TrustDamage: o.trustDamage, CoalesceExpensiveDamage: o.coalesceDamage})
		})
	case "wayland":
		if o.nativeSurfaces && o.dmabufNode == "" {
			return nil, fmt.Errorf("native Wayland capture requires explicit -dmabuf-render-node")
		}
		if o.independentCursor && !o.optionalRights {
			return nil, fmt.Errorf("Wayland independent cursor metadata unavailable in direct screencopy; select Portal")
		}
		return prepareNativeProvider(ctx, o, func(o nativeOptions) desktop.Provider {
			return wayland.NewProvider(wayland.Options{AllowInput: o.input, AllowClipboard: o.clipboard, DMABufRenderNode: o.dmabufNode, AllowDisplayModeChange: o.resize})
		})
	case "portal":
		if o.nativeSurfaces || o.dmabufNode != "" {
			return nil, fmt.Errorf("Portal native GPU surfaces unavailable")
		}
		if o.resize && !o.optionalRights {
			return nil, desktop.ErrUnsupportedDisplayMode
		}
		if o.displayID != "" {
			return nil, portal.ErrSelectThroughPortal
		}
		return nativebackend.PortalProvider(o.input, o.clipboard, o.independentCursor, o.optionalRights, o.portalRestorePath), nil
	default:
		return nil, fmt.Errorf("unknown Linux backend %q", kind)
	}
}
