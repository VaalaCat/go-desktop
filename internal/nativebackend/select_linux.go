//go:build linux && !android

// Package nativebackend contains shared Linux desktop backend discovery,
// used by both the simple SDK and CLI. Discovery is read-only: it does not
// request portal consent or open the capture stream.
package nativebackend

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/VaalaCat/go-desktop/backend/wayland"
	"github.com/VaalaCat/go-desktop/backend/wayland/portal"
)

type Options struct {
	Backend                                string
	Input, Clipboard, SeparateCursor       bool
	NativeSurfaces, Resize, ManagedVirtual bool
	// DisplayID means an existing output selected from native inventory, not
	// an identifier learned from the Portal consent dialog.
	DisplayID string
}
type env struct{ session, display, desktop, desktopSession string }
type directProbe func(context.Context, Options) (bool, error)

func Select(ctx context.Context, opt Options) (string, error) {
	e := env{os.Getenv("XDG_SESSION_TYPE"), os.Getenv("WAYLAND_DISPLAY"), os.Getenv("XDG_CURRENT_DESKTOP"), os.Getenv("DESKTOP_SESSION")}
	return selectBackend(ctx, opt, e, probeDirect)
}
func probeDirect(ctx context.Context, opt Options) (bool, error) {
	c, e := wayland.NewProvider(wayland.Options{AllowInput: opt.Input, AllowClipboard: opt.Clipboard, OpenTimeout: 3 * time.Second}).Capabilities(ctx)
	if e != nil {
		return false, e
	}
	return c.Capture && (!opt.Input || c.Input) && (!opt.Clipboard || c.Clipboard), nil
}
func selectBackend(ctx context.Context, opt Options, e env, probe directProbe) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	k := strings.ToLower(opt.Backend)
	switch k {
	case "x11", "wayland", "portal":
		return k, nil
	case "", "auto":
	default:
		return "", fmt.Errorf("unknown Linux backend %q", k)
	}
	waylandSession := strings.EqualFold(e.session, "wayland") || e.display != ""
	if !waylandSession {
		return "x11", nil
	}
	// An explicit Portal-only requirement decides the path before opening
	// any capture. Other incompatible options are rejected by the constructor.
	if opt.ManagedVirtual || opt.SeparateCursor {
		return "portal", nil
	}
	// GNOME/KDE use compositor-approved Portal capture, not wlroots-specific
	// protocols. No fallback is attempted after consent or capture failure.
	identity := strings.ToLower(e.desktop + ":" + e.desktopSession)
	for _, v := range strings.FieldsFunc(identity, func(r rune) bool { return r == ':' || r == ';' || r == ',' || r == ' ' || r == '-' || r == '_' }) {
		if v == "gnome" || v == "kde" || strings.HasPrefix(v, "plasma") {
			return "portal", nil
		}
	}
	// Known strict direct-only requirements must not silently select a CPU
	// Portal or change the requested display. The explicit direct provider
	// will validate native prerequisites.
	if opt.NativeSurfaces || opt.Resize || opt.DisplayID != "" {
		return "wayland", nil
	}
	if e.display == "" {
		return "portal", nil
	}
	ok, err := probe(ctx, opt)
	if err != nil {
		return "", fmt.Errorf("wayland discovery failed (no fallback; choose -backend/WithBackend portal explicitly): %w", err)
	}
	if ok {
		return "wayland", nil
	}
	// Protocol discovery succeeded, but native capture/control is unavailable.
	// Portal is an alternate authorized path, not a retry after denial.
	return "portal", nil
}

// PortalProvider configures consent, persistence and the optional clipboard and cursor permissions.
func PortalProvider(input, clipboard, cursor, optional bool, restorePath string) *portal.Provider {
	return portal.NewProvider(portal.Options{AllowInput: input, AllowClipboard: clipboard, RestoreTokenPath: restorePath, RequireIndependentCursor: cursor && !optional, OptionalClipboard: optional, AllowHiddenCursorFallback: optional})
}
