//go:build linux && !android

package wayland

import (
	"context"
	"fmt"
	"strings"

	"github.com/VaalaCat/go-desktop/backend/internal/inputcodes"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/ebitengine/purego"
)

// Text keycodes are private to the dedicated virtual keyboard. Keep the
// range compatible with XKB V1 and XWayland, and bucket by unique symbols.
const textKeyFirst = 16
const textKeyCount = 224

type unicodeBatch struct {
	keymap []byte
	keys   []uint32
}

func (k *keyboard) unicodeBatches(text string) ([]unicodeBatch, error) {
	var compile func(uintptr, string, uint32, uint32) uintptr
	var syms func(uintptr, uint32, uint32, uint32, **uint32) int32
	purego.RegisterLibFunc(&compile, k.lib, "xkb_keymap_new_from_string")
	purego.RegisterLibFunc(&syms, k.lib, "xkb_keymap_key_get_syms_by_level")
	var out []unicodeBatch
	var codes []uint32
	symbols := make([]uint32, 0, textKeyCount)
	index := make(map[uint32]uint32, textKeyCount)
	flush := func() error {
		if len(codes) == 0 {
			return nil
		}
		var b strings.Builder
		b.WriteString("xkb_keymap { xkb_keycodes { minimum=8; maximum=255;")
		for i := range symbols {
			fmt.Fprintf(&b, "<T%03d>=%d;", i, textKeyFirst+i)
		}
		b.WriteString("}; xkb_types { type \"ONE_LEVEL\" { modifiers=None; map[None]=Level1; level_name[Level1]=\"Any\"; }; }; xkb_compatibility {}; xkb_symbols {")
		for i, s := range symbols {
			fmt.Fprintf(&b, "key <T%03d> { type=\"ONE_LEVEL\", symbols[Group1]=[ 0x%08x ] };", i, s)
		}
		b.WriteString("}; };")
		raw := b.String()
		km := compile(k.ctx, raw, 1, 0)
		if km == 0 {
			return fmt.Errorf("%w: private Unicode XKB compile", desktop.ErrUnsupportedInput)
		}
		defer k.unrefKeymap(km)
		// Verify every mapping through libxkbcommon's real parser before
		// dispatching anything. No untrusted text is interpolated in syntax.
		for i, s := range symbols {
			var p *uint32
			if n := syms(km, uint32(textKeyFirst+i), 0, 0, &p); n != 1 || p == nil || *p != s {
				return fmt.Errorf("%w: Unicode XKB symbol mismatch", desktop.ErrUnsupportedInput)
			}
		}
		out = append(out, unicodeBatch{keymap: append([]byte(raw), 0), keys: codes})
		codes = nil
		symbols = symbols[:0]
		clear(index)
		return nil
	}
	for _, r := range text {
		s, ok := inputcodes.UnicodeKeysym(r)
		if !ok {
			return nil, desktop.ErrUnsupportedInput
		}
		v, ok := index[s]
		if !ok {
			if len(symbols) == textKeyCount {
				if e := flush(); e != nil {
					return nil, e
				}
			}
			v = uint32(textKeyFirst + len(symbols) - 8)
			index[s] = v
			symbols = append(symbols, s)
		}
		codes = append(codes, v)
	}
	if e := flush(); e != nil {
		return nil, e
	}
	return out, nil
}
func (c *controller) unicodeText(ctx context.Context, text string) error {
	// c.mu is held and all controller-owned physical keys are released.
	// Preflight every batch before injecting a prefix.
	batches, e := c.keyboard.unicodeBatches(text)
	if e != nil {
		return e
	}
	w := c.d.registry.wire
	id := c.textID
	if id == 0 {
		return desktop.ErrUnsupportedInput
	}
	// All key-downs are paired with key-up before checking cancellation.
	// Connection teardown owns the dedicated keyboard; no concurrent object
	// allocator access and no mutation of the physical-control keymap.

	for _, batch := range batches {
		if e = ctx.Err(); e != nil {
			return e
		}
		if e = publishKeymapBytes(w, id, batch.keymap); e != nil {
			return e
		}
		if e = c.send(id, 2, words(0, 0, 0, 0)); e != nil {
			return e
		}
		for _, key := range batch.keys {
			if e = ctx.Err(); e != nil {
				return e
			}
			if e = c.send(id, 1, words(c.time(), key, 1)); e != nil {
				return e
			}
			if e = c.send(id, 1, words(c.time(), key, 0)); e != nil {
				return e
			}
		}
	}
	return nil
}
