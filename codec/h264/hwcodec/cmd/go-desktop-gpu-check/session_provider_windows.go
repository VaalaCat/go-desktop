//go:build windows && (amd64 || arm64)

package main

import (
	"errors"
	"github.com/VaalaCat/go-desktop/backend/windows/nativecapture"
	"github.com/VaalaCat/go-desktop/desktop"
)

func nativeSessionProvider(node string) (desktop.Provider, error) {
	if node != "" {
		return nil, errors.New("render node is Linux only")
	}
	return nativecapture.NewProvider(nativecapture.Options{}), nil
}
