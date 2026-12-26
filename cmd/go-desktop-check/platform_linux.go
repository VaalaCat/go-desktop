//go:build linux && !android

package main

import (
	"context"
	"os/exec"
	"strings"
	"time"

	"github.com/VaalaCat/go-desktop/backend/wayland"
	"github.com/VaalaCat/go-desktop/backend/wayland/portal"
	"github.com/VaalaCat/go-desktop/backend/x11"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/internal/nativebackend"
)

// Choose the same read-only backend as --list. Do not switch from a direct
// wlroots inventory to a Portal session when testing cursor/input because
// the preflight's display IDs would no longer identify the selected output.
func diagnosticBackend() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	return nativebackend.Select(ctx, nativebackend.Options{})
}
func platform(input, virt, clipboard, cursor bool) (desktop.Provider, error) {
	backend, e := diagnosticBackend()
	if e != nil {
		return nil, e
	}
	switch backend {
	case "portal":
		return portal.NewProvider(portal.Options{AllowInput: input, AllowClipboard: clipboard, RequireIndependentCursor: cursor}), nil
	case "wayland":
		return wayland.NewProvider(wayland.Options{AllowInput: input, AllowClipboard: clipboard}), nil
	default:
		return x11.NewProvider(x11.Options{AllowInput: input, AllowClipboard: clipboard, FPS: 15}), nil
	}
}
func portalCheckProvider(input bool) (desktop.Provider, error) {
	// No clipboard request: the diagnostic cannot preserve the original
	// portal clipboard owner and arbitrary formats. Prefer cursor metadata
	// when advertised, allow embedded cursor if not available.
	return portal.NewProvider(portal.Options{AllowInput: input}), nil
}
func supportsVirtual() bool { return false }
func osVersion() string {
	b, _ := exec.Command("uname", "-r").Output()
	return strings.TrimSpace(string(b))
}
func autoInputProvider(input, clipboard, cursor bool) (desktop.Provider, error) {
	backend, e := diagnosticBackend()
	if e != nil {
		return nil, e
	}
	switch backend {
	case "portal":
		return portalCheckProvider(input)
	case "wayland":
		return wayland.NewProvider(wayland.Options{AllowInput: input, AllowClipboard: clipboard}), nil
	default:
		return x11.NewProvider(x11.Options{AllowInput: input, AllowClipboard: clipboard, AllowTemporaryTextKeymap: input, FPS: 15}), nil
	}
}
