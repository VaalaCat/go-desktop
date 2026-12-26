package main

import (
	"github.com/VaalaCat/go-desktop/backend/windows"
	"github.com/VaalaCat/go-desktop/desktop"
	"os/exec"
	"strings"
)

func platform(input, virt, clipboard, cursor bool) (desktop.Provider, error) {
	return windows.NewProvider(windows.Options{AllowInput: input, AllowClipboard: clipboard, IndependentCursor: cursor, RequireDXGI: !cursor, TrustNativeDXGIDamage: cursor, FPS: 15}), nil
}
func supportsVirtual() bool { return false }
func osVersion() string {
	b, _ := exec.Command("cmd", "/c", "ver").Output()
	return strings.TrimSpace(string(b))
}
