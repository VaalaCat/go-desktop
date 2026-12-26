//go:build linux && !android

package x11

import (
	"context"
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/VaalaCat/go-desktop/backend/internal/inputcodes"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/jezek/xgb/xproto"
)

type textPlan struct {
	keys        []mapped
	shift       byte
	numLockMask byte
	expected    map[byte][]xproto.Keysym
}

// Only printable Unicode keysyms that already exist in the server keyboard
// mapping, on group 1 level 1/2, unless the host explicitly permits a
// bounded lease of unused X11 keycodes. No IME shortcut or clipboard fallback.
// Reject unsupported strings before typing any prefix.
func (c *controller) planText(text string, focus xproto.Window) (textPlan, error) {
	var out textPlan
	setup := xproto.Setup(c.conn)
	n := int(setup.MaxKeycode) - int(setup.MinKeycode) + 1
	if n <= 0 || n > 255 {
		return out, desktop.ErrUnsupportedInput
	}
	m, e := xproto.GetKeyboardMapping(c.conn, setup.MinKeycode, byte(n)).Reply()
	if e != nil {
		return out, e
	}
	mods, e := xproto.GetModifierMapping(c.conn).Reply()
	if e != nil {
		return out, e
	}
	if m == nil || mods == nil || m.KeysymsPerKeycode == 0 || len(m.Keysyms) != n*int(m.KeysymsPerKeycode) || len(mods.Keycodes) != 8*int(mods.KeycodesPerModifier) {
		return out, desktop.ErrUnsupportedInput
	}
	stride := int(m.KeysymsPerKeycode)
	out.expected = make(map[byte][]xproto.Keysym)
	modKeys := make(map[byte]bool)
	for i := 0; i < 8; i++ {
		group := mods.Keycodes[i*int(mods.KeycodesPerModifier) : (i+1)*int(mods.KeycodesPerModifier)]
		numOnly := false
		for _, kc := range group {
			if kc == 0 {
				continue
			}
			key := byte(kc)
			modKeys[key] = true
			at := int(kc) - int(setup.MinKeycode)
			if at < 0 || at >= n {
				continue
			}
			sym := uint32(m.Keysyms[at*stride])
			if i == 0 && (sym == 0xffe1 || sym == 0xffe2) {
				out.shift = key
			}
			if sym == 0xff7f {
				numOnly = true
			}
		}
		// Permit the common Num Lock state only for a modifier group
		// consisting exclusively of Num Lock, never a general locked mod.
		if numOnly {
			for _, kc := range group {
				if kc == 0 {
					continue
				}
				at := int(kc) - int(setup.MinKeycode)
				if at < 0 || at >= n || uint32(m.Keysyms[at*stride]) != 0xff7f {
					numOnly = false
					break
				}
			}
			if numOnly {
				out.numLockMask |= 1 << i
			}
		}
	}
	codes := make(map[rune]mapped)
	for i := 0; i < n; i++ {
		key := byte(int(setup.MinKeycode) + i)
		if modKeys[key] {
			continue
		}
		for level := 0; level < min(2, stride); level++ {
			r, ok := keysymUnicode(uint32(m.Keysyms[i*stride+level]))
			if !ok {
				continue
			}
			if prior, ok := codes[r]; !ok || prior.shift && level == 0 {
				codes[r] = mapped{key: key, shift: level == 1}
			}
		}
	}
	missing := make(map[rune]bool)
	var order []rune
	for _, r := range text {
		if _, ok := inputcodes.UnicodeKeysym(r); !ok {
			return textPlan{}, desktop.ErrUnsupportedInput
		}
		key, ok := codes[r]
		if !ok || key.shift && out.shift == 0 {
			if !c.allowTemporaryTextKeymap {
				return textPlan{}, fmt.Errorf("%w: U+%04X is not mapped in active X11 keyboard", desktop.ErrUnsupportedInput, r)
			}
			if !missing[r] {
				missing[r] = true
				order = append(order, r)
			}
		}
	}
	if len(order) > 0 {
		added, e := c.reserveTextKeys(order, out.numLockMask, focus)
		if e != nil {
			return textPlan{}, e
		}
		for r, k := range added {
			codes[r] = mapped{key: k}
		}
	}
	for _, r := range text {
		k := codes[r]
		out.keys = append(out.keys, k)
		if _, ok := out.expected[k.key]; !ok {
			if lease, ok := c.textKeymap[k.key]; ok {
				out.expected[k.key] = lease.installed
			} else {
				at := (int(k.key) - int(setup.MinKeycode)) * stride
				out.expected[k.key] = append([]xproto.Keysym(nil), m.Keysyms[at:at+stride]...)
			}
		}
		if k.shift {
			at := (int(out.shift) - int(setup.MinKeycode)) * stride
			out.expected[out.shift] = append([]xproto.Keysym(nil), m.Keysyms[at:at+stride]...)
		}
	}

	return out, nil
}
func (c *controller) textState(allowed byte) error {
	if e := xkbNeutralState(c.conn, c.xkb, allowed); e != nil {
		return e
	}
	r, e := xproto.QueryKeymap(c.conn).Reply()
	if e != nil {
		return e
	}
	if r == nil || len(r.Keys) != 32 {
		return desktop.ErrUnsupportedInput
	}
	for _, k := range r.Keys {
		if k != 0 {
			return desktop.ErrControlBusy
		}
	}
	return nil
}
func (c *controller) text(ctx context.Context, text string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := ctx.Err(); e != nil {
		return e
	}
	if c.closed {
		return fmt.Errorf("x11: controller closed")
	}
	if !utf8.ValidString(text) || len(text) > 65536 {
		return fmt.Errorf("x11: invalid or oversized UTF-8 text")
	}
	if text == "" {
		return nil
	}
	if len(c.held) > 0 || len(c.physicalHeld) > 0 || len(c.transientHeld) > 0 {
		return desktop.ErrControlBusy
	}
	if c.xkb == 0 {
		return desktop.ErrUnsupportedInput
	}
	first, e := xproto.GetInputFocus(c.conn).Reply()
	if e != nil {
		return e
	}
	if first == nil || first.Focus == 0 || first.Focus == 1 {
		return desktop.ErrUnsupportedInput
	}
	plan, e := c.planText(text, first.Focus)
	if e != nil {
		return e
	}
	press := func(k byte) error {
		if e := c.fake(xproto.KeyPress, k, 0, 0); e != nil {
			return e
		}
		c.transientHeld[k] = true
		return nil
	}
	release := func(k byte) error {
		e := c.fake(xproto.KeyRelease, k, 0, 0)
		if e == nil {
			delete(c.transientHeld, k)
		}
		return e
	}
	// A short grab per rune serializes focus/map checks with X client
	// requests and injection. Never hold a grab across the entire string:
	// applications must process MappingNotify and key events between runes.
	// X server grabs do not stop hardware input or guarantee application
	// commits; cancellation/errors may leave a delivered prefix.
	deliver := func(k mapped) (err error) {
		if err = xproto.GrabServerChecked(c.conn).Check(); err != nil {
			return err
		}
		defer func() { err = errors.Join(err, xproto.UngrabServerChecked(c.conn).Check()) }()
		focus, err := xproto.GetInputFocus(c.conn).Reply()
		if err != nil {
			return err
		}
		if focus == nil || focus.Focus != first.Focus {
			return desktop.ErrControlBusy
		}
		if err = c.textState(plan.numLockMask); err != nil {
			return err
		}
		check := func(key byte) error {
			current, e := c.readKeycode(key)
			if e != nil {
				return e
			}
			if !equalKeysyms(current, plan.expected[key]) {
				return fmt.Errorf("%w: X11 key mapping changed during text delivery", desktop.ErrUnsupportedInput)
			}
			return nil
		}
		if err = check(k.key); err != nil {
			return err
		}
		if k.shift {
			if err = check(plan.shift); err != nil {
				return err
			}
			if err = press(plan.shift); err != nil {
				return err
			}
		}
		if err = press(k.key); err == nil {
			err = release(k.key)
		}
		if k.shift {
			err = errors.Join(err, release(plan.shift))
		}
		return err
	}
	for i, k := range plan.keys {
		if e = ctx.Err(); e == nil {
			e = deliver(k)
		}
		if e != nil {
			return fmt.Errorf("x11: text interrupted after %d completed key pairs (application commit unknown): %w", i, e)
		}
	}
	return nil
}
func (d *controlled) TypeText(ctx context.Context, text string) error { return d.input.text(ctx, text) }

var _ desktop.TextSink = (*controlled)(nil)
