//go:build windows

package control

import (
	"context"

	"github.com/VaalaCat/go-desktop/desktop"
)

func (d MAKCDriver) ScrollCapabilities() desktop.ScrollUnit { return desktop.ScrollWheel120 }

// SendInput's vertical wheel is positive up; native horizontal is positive
// right. Preserve every signed sub-detent, without synthesizing key pulses.
func (d MAKCDriver) PreciseScroll(ctx context.Context, e desktop.Event) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if e.ScrollUnit != desktop.ScrollWheel120 {
		return desktop.ErrUnsupportedInput
	}
	events := make([]textInput, 0, 2)
	if e.ScrollY != 0 {
		events = append(events, textInput{Union: textMouseInput{Data: uint32(-e.ScrollY), Flags: 0x0800}})
	}
	if e.ScrollX != 0 {
		events = append(events, textInput{Union: textMouseInput{Data: uint32(e.ScrollX), Flags: 0x1000}})
	}
	_, err := sendUnicodeInputs(events)
	return err
}
