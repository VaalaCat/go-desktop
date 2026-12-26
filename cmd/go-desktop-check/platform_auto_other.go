//go:build android || !linux

package main

import "github.com/VaalaCat/go-desktop/desktop"

func autoInputProvider(input, clipboard, cursor bool) (desktop.Provider, error) {
	return platform(input, false, clipboard, cursor)
}
