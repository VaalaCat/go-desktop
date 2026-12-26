//go:build linux && (amd64 || arm64)

package main

import (
	"errors"
	"github.com/VaalaCat/go-desktop/backend/wayland"
	"github.com/VaalaCat/go-desktop/desktop"
)

func nativeSessionProvider(node string) (desktop.Provider, error) {
	if node == "" {
		return nil, errors.New("native Wayland diagnostic requires explicit --dmabuf-render-node")
	}
	return wayland.NewProvider(wayland.Options{DMABufRenderNode: node}), nil
}
