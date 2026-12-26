//go:build ios || android || (!darwin && !windows && !linux)

package main

import (
	"context"
	"github.com/VaalaCat/go-desktop/desktop"
)

func autoClipboard(ctx context.Context, d desktop.Desktop, r *report) error {
	// The full-file/opaque format backup needs the platform clipboard ABI;
	// never overwrite an arbitrary selection based on its text/PNG projection.
	r.Clipboard = "skipped: safe full-format temporary restoration unavailable on this backend"
	return nil
}
