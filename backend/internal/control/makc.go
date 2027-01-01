//go:build !android && !ios

package control

import (
	"context"
	"fmt"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/aiwaki/makc"
	"image"
	"runtime"
)

// MAKCDriver is a thin no-CGO adapter. The native Provider is responsible
// for selecting an interactive OS session, verifying access, and closing Client.
type MAKCDriver struct{ Client *makc.Client }

func (d MAKCDriver) PressKey(ctx context.Context, k makc.Key) error {
	return d.Client.Keyboard.Press(ctx, k)
}
func (d MAKCDriver) ReleaseKey(ctx context.Context, k makc.Key) error {
	return d.Client.Keyboard.Release(ctx, k)
}
func (d MAKCDriver) Text(ctx context.Context, s string) error {
	// SendInput and CGEvent deliver text to the focused application, but
	// previously held local shortcut modifiers can alter its interpretation.
	// Never synthesize a release of a key the SDK does not own.
	for _, key := range []makc.Key{makc.KeyLeftControl, makc.KeyRightControl, makc.KeyLeftShift, makc.KeyRightShift, makc.KeyLeftAlt, makc.KeyRightAlt, makc.KeyLeftWindows, makc.KeyRightWindows} {
		down, err := d.Client.Keyboard.Down(ctx, key)
		if err != nil {
			return err
		}
		if down {
			return fmt.Errorf("%w: release local keyboard modifiers before text injection", desktop.ErrControlBusy)
		}
	}
	// Bounded batches preserve complete UTF-8 runes, therefore complete
	// UTF-16 surrogate pairs. Cancellation is observed between batches.
	for len(s) > 0 {
		n := len(s)
		if n > 256 {
			n = 256
			for n > 0 && s[n]&0xc0 == 0x80 {
				n--
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := d.injectText(ctx, s[:n]); err != nil {
			return err
		}
		s = s[n:]
	}
	return nil
}
func (d MAKCDriver) Move(ctx context.Context, p image.Point) error {
	return d.Client.Mouse.MoveTo(ctx, p.X, p.Y)
}
func (d MAKCDriver) PressButton(ctx context.Context, b makc.MouseButton) error {
	return d.Client.Mouse.Press(ctx, b)
}
func (d MAKCDriver) ReleaseButton(ctx context.Context, b makc.MouseButton) error {
	return d.Client.Mouse.Release(ctx, b)
}
func (d MAKCDriver) Wheel(ctx context.Context, n int) error { return d.Client.Mouse.Wheel(ctx, n) }
func (d MAKCDriver) HWheel(ctx context.Context, n int) error {
	if runtime.GOOS == "darwin" {
		// Quartz 的横轴正值朝左；控制器的横轴正值朝右。
		n = -n
	}
	return d.Client.Mouse.HWheel(ctx, n)
}

var _ Driver = MAKCDriver{}
