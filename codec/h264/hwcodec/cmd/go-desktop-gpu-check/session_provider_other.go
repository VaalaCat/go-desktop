//go:build !darwin && !(linux && (amd64 || arm64)) && !(windows && (amd64 || arm64))

package main

import (
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

func nativeSessionProvider(string) (desktop.Provider, error) { return nil, frame.ErrSurfaceUnavailable }
