//go:build darwin && !ios

package main

import (
	"github.com/VaalaCat/go-desktop/backend/darwin"
	"github.com/VaalaCat/go-desktop/desktop"
	"os/exec"
	"strings"
)

func platform(input, virt, clipboard, cursor bool) (desktop.Provider, error) {
	return darwin.NewProvider(darwin.Options{AllowInput: input, AllowClipboard: clipboard, IndependentCursor: cursor, AllowPrivateVirtual: virt, FPS: 15}), nil
}
func supportsVirtual() bool { return true }
func osVersion() string {
	b, _ := exec.Command("/usr/bin/sw_vers", "-productVersion").Output()
	return strings.TrimSpace(string(b))
}
