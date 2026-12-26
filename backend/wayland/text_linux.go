//go:build linux && !android

package wayland

import (
	"context"
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/VaalaCat/go-desktop/backend/internal/inputcodes"
	"github.com/VaalaCat/go-desktop/desktop"
)

func (c *controller) text(ctx context.Context, text string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := ctx.Err(); e != nil {
		return e
	}
	if c.closed {
		return fmt.Errorf("wayland: input closed")
	}
	if !utf8.ValidString(text) || len(text) > 65536 {
		return fmt.Errorf("wayland: invalid or oversized UTF-8 text")
	}
	if text == "" {
		return nil
	}
	if len(c.keys) != 0 || c.keyboard.mods(c.keyboard.state, 8) != 0 || c.keyboard.layout(c.keyboard.state, 128) != 0 {
		return desktop.ErrControlBusy
	}
	// Preflight all text. Ordinary layout characters keep the original
	// virtual keyboard. Other Unicode scalars use a second temporary
	// virtual keyboard with a validated, private one-level keymap.
	plan := make([]keyMapping, 0, len(text))
	var dynamic bool
	for _, r := range text {
		sym, ok := inputcodes.UnicodeKeysym(r)
		if !ok {
			return desktop.ErrUnsupportedInput
		}
		m, ok := c.keyboard.symbols[sym]
		if !ok && sym <= 0xff {
			m, ok = c.keyboard.symbols[0x01000000|sym]
		}
		if !ok {
			dynamic = true
		}
		plan = append(plan, m)
	}
	if dynamic {
		return c.unicodeText(ctx, text)
	}
	const shift = 42
	for _, m := range plan {
		if e := ctx.Err(); e != nil {
			return e
		}
		var e error
		if m.shift {
			e = c.key(shift, true)
			if e != nil {
				if c.keys[shift] {
					e = errors.Join(e, c.key(shift, false))
				}
				return e
			}
		}
		e = c.key(m.code, true)
		if c.keys[m.code] {
			e = errors.Join(e, c.key(m.code, false))
		}
		if m.shift && c.keys[shift] {
			e = errors.Join(e, c.key(shift, false))
		}
		if e != nil {
			return e
		}
	}
	return nil
}
func (d *controlled) TypeText(ctx context.Context, text string) error {
	return d.controller.text(ctx, text)
}

var _ desktop.TextSink = (*controlled)(nil)
