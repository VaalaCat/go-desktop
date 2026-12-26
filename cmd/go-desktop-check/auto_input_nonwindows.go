//go:build !windows

package main

import (
	"bufio"
	"context"
	"github.com/VaalaCat/go-desktop/desktop"
)

func autoInput(ctx context.Context, in *bufio.Reader, d desktop.Desktop, r *report) error {
	return terminalAutoInput(ctx, in, d, r)
}
