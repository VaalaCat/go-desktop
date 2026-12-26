//go:build !linux || android

package main

import (
	"fmt"
	"github.com/VaalaCat/go-desktop/desktop"
)

func portalCheckProvider(bool) (desktop.Provider, error) {
	return nil, fmt.Errorf("Portal diagnostic requires Linux desktop Wayland")
}
