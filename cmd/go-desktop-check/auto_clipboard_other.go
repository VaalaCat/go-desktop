//go:build ios || !darwin

package main

import (
	"bufio"
	"context"
	"github.com/VaalaCat/go-desktop/desktop"
)

func extendedClipboard(ctx context.Context, in *bufio.Reader, d desktop.Desktop, r *report) error {
	return checkClipboard(ctx, in, d, r)
}
