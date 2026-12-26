//go:build darwin && !ios

package control

import (
	"context"
	"github.com/VaalaCat/go-desktop/desktop"
)

// MAKC Darwin uses a fixed native CGEvent virtual key code table. HID usage
// -> named physical key -> Apple virtual key code, not typing text.
func (d MAKCDriver) Physical(ctx context.Context, u desktop.KeyUsage, down bool) error {
	k := usageKey(u)
	if k == 0 {
		return desktop.ErrUnsupportedInput
	}
	if down {
		return d.PressKey(ctx, k)
	}
	return d.ReleaseKey(ctx, k)
}
