package server

import (
	"errors"
	"unicode/utf16"

	"github.com/VaalaCat/go-desktop/desktop"
	yard "github.com/tailscale/yardparty/rdp"
)

// Unicode keyboard events carry UTF-16 code units, not physical keys. Only
// downs commit text; releases do not type a second character. Keep at most
// one pending high surrogate, cleared on any non-Unicode input or close.
// Malformed sequences never inject surrogate halves or replacement text.
func (a *adapter) inputUnicode(ev yard.KeyEvent) {
	if !ev.Down {
		return
	}
	u := ev.Unicode
	switch {
	case u >= 0xd800 && u <= 0xdbff:
		a.unicodeHigh = u
		return
	case u >= 0xdc00 && u <= 0xdfff:
		h := a.unicodeHigh
		a.unicodeHigh = 0
		if h == 0 {
			return
		}
		a.commitUnicode(utf16.DecodeRune(rune(h), rune(u)))
	default:
		a.unicodeHigh = 0
		a.commitUnicode(rune(u))
	}
}
func (a *adapter) commitUnicode(r rune) {
	if a.text != nil {
		if e := a.text.TypeText(a.ctx, string(r)); e != nil && !errors.Is(e, desktop.ErrUnsupportedInput) && !errors.Is(e, desktop.ErrControlBusy) {
			a.err = e
		}
		return
	}
	// Compatibility for older desktop providers exposing only InputSink.
	// Send a complete keysym tap rather than matching UTF-16 release halves.
	if a.sink == nil || r == 0 {
		return
	}
	sym := uint32(r)
	if r > 255 {
		sym |= 0x01000000
	}
	a.send(desktop.Event{Kind: desktop.Key, Keysym: sym, Down: true})
	a.send(desktop.Event{Kind: desktop.Key, Keysym: sym, Down: false})
}
