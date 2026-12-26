//go:build linux && !android

package portal

import (
	"context"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/VaalaCat/go-desktop/backend/internal/inputcodes"
	"github.com/VaalaCat/go-desktop/desktop"
)

// TypeText asks the already consented RemoteDesktop session to inject
// printable Unicode keysyms. No clipboard, XKB remapping or IME shortcuts.
// The portal API delivers key events, not a transaction/IME commit guarantee.
func (d *controlled) TypeText(ctx context.Context, text string) error {
	d.inputMu.Lock()
	defer d.inputMu.Unlock()
	if e := ctx.Err(); e != nil {
		return e
	}
	if d.closed {
		return fmt.Errorf("portal: input closed")
	}
	if !utf8.ValidString(text) || len(text) > 65536 {
		return fmt.Errorf("portal: invalid or oversized UTF-8 text")
	}
	if text == "" {
		return nil
	}
	if len(d.keys) > 0 {
		return desktop.ErrControlBusy
	}
	plan := make([]int32, 0, len(text))
	for _, r := range text {
		sym, ok := inputcodes.UnicodeKeysym(r)
		if !ok {
			return desktop.ErrUnsupportedInput
		}
		plan = append(plan, int32(sym))
	}
	for _, sym := range plan {
		if e := ctx.Err(); e != nil {
			return e
		}
		k := keyEvent{code: sym}
		if e := d.key(ctx, k, true); e != nil {
			// A canceled D-Bus reply can be uncertain; a release of this
			// session's own synthetic key is safe and bounded.
			if ctx.Err() != nil {
				release, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
				e = errors.Join(e, d.notify(release, "NotifyKeyboardKeysym", sym, uint32(0)))
				cancel()
			}
			return e
		}
		if e := d.key(ctx, k, false); e != nil {
			release, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
			e = errors.Join(e, d.key(release, k, false))
			cancel()
			return e
		}
	}
	return nil
}

var _ desktop.TextSink = (*controlled)(nil)
