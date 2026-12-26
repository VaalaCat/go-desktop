//go:build ios || android || (!darwin && !windows && !linux)

package main

import (
	"fmt"
	"github.com/VaalaCat/go-desktop/desktop"
)

func platform(input, virt, clipboard, cursor bool) (desktop.Provider, error) {
	return nil, fmt.Errorf("this test package requires macOS")
}
func supportsVirtual() bool { return false }
func osVersion() string     { return "" }
