//go:build darwin

package main

import (
	"errors"
	"github.com/VaalaCat/go-desktop/backend/darwin/nativecapture"
	"github.com/VaalaCat/go-desktop/desktop"
)

func nativeSessionProvider(node string) (desktop.Provider, error) {
	if node != "" {
		return nil, errors.New("render node is Linux only")
	}
	return nativecapture.NewProvider(nativecapture.Options{FPS: 15, ShowsCursor: true}), nil
}
