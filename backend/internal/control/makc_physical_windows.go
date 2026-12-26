//go:build windows

package control

import (
	"context"
	"github.com/VaalaCat/go-desktop/desktop"
)

// SendInput KEYEVENTF_SCANCODE, not a layout-dependent virtual key. HID
// usages map explicitly to PC/AT Set 1 and the E0 prefix.
func (d MAKCDriver) Physical(ctx context.Context, u desktop.KeyUsage, down bool) error {
	s, ok := pcScan(u)
	if !ok {
		return desktop.ErrUnsupportedInput
	}
	if down {
		return d.Client.Keyboard.ScanPress(ctx, s.code, s.extended)
	}
	return d.Client.Keyboard.ScanRelease(ctx, s.code, s.extended)
}
