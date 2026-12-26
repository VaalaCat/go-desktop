//go:build linux

package inputcodes

import "testing"

func TestUnicodeKeysyms(t *testing.T) {
	for r, want := range map[rune]uint32{'A': 0x41, 'é': 0xe9, '中': 0x01004e2d, '😀': 0x0101f600, '\u00a0': 0xa0, '\u200d': 0x0100200d} {
		got, ok := UnicodeKeysym(r)
		if !ok || got != want {
			t.Fatal(r, got, want)
		}
	}
	for _, r := range []rune{0, '\n', '\t', 0x7f, 0xd800, 0x110000} {
		if _, ok := UnicodeKeysym(r); ok {
			t.Fatal("invalid/control accepted", r)
		}
	}
}
