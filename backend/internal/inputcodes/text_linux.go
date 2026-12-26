//go:build linux

package inputcodes

import (
	"unicode"
	"unicode/utf8"
)

// UnicodeKeysym maps a printable Unicode scalar to its X11 keysym encoding.
// It does not imply that a particular keyboard keymap or compositor supports
// the symbol. Do not translate control characters into shortcuts/commands.
func UnicodeKeysym(r rune) (uint32, bool) {
	if !utf8.ValidRune(r) || unicode.IsControl(r) {
		return 0, false
	}
	if r >= 0x20 && r <= 0x7e || r >= 0xa0 && r <= 0xff {
		return uint32(r), true
	}
	return 0x01000000 | uint32(r), true
}
