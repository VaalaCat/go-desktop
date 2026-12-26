//go:build linux && !android

package x11

import (
	"fmt"
	"strings"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

// Minimal XKB 1.0 read-only protocol. XGB v1.3.1 has no generated XKB
// bindings. These replies use the core checked-cookie API; no event decoder or
// global extension registry is changed. See X.Org XKB protocol, opcodes 0/4/17.
const xkbCoreKeyboard = 0x100
const xkbKeyNames = 0x200

func xkbRequest(c *xgb.Conn, b []byte) ([]byte, error) {
	cookie := c.NewCookie(true, true)
	c.NewRequest(b, cookie)
	r, e := cookie.Reply()
	if e != nil {
		return nil, e
	}
	if len(r) < 32 {
		return nil, fmt.Errorf("x11: short XKB reply")
	}
	return r, nil
}
func xkbOpen(c *xgb.Conn) (byte, error) {
	q, e := xproto.QueryExtension(c, 9, "XKEYBOARD").Reply()
	if e != nil {
		return 0, e
	}
	if q == nil || !q.Present || q.MajorOpcode == 0 {
		return 0, desktop.ErrUnsupportedInput
	}
	r, e := xkbRequest(c, []byte{q.MajorOpcode, 0, 2, 0, 1, 0, 0, 0})
	if e != nil {
		return 0, e
	}
	if r[1] == 0 {
		return 0, desktop.ErrUnsupportedInput
	}
	return q.MajorOpcode, nil
}
func xkbNames(c *xgb.Conn, opcode byte) (map[desktop.KeyUsage]byte, error) {
	if opcode == 0 {
		return nil, desktop.ErrUnsupportedInput
	}
	b := make([]byte, 12)
	b[0], b[1] = opcode, 17
	xgb.Put16(b[2:], 3)
	xgb.Put16(b[4:], xkbCoreKeyboard)
	xgb.Put32(b[8:], xkbKeyNames)
	r, e := xkbRequest(c, b)
	if e != nil {
		return nil, e
	}
	return parseXKBNames(r)
}
func parseXKBNames(r []byte) (map[desktop.KeyUsage]byte, error) {
	if len(r) < 32 || xgb.Get32(r[8:]) != xkbKeyNames {
		return nil, desktop.ErrUnsupportedInput
	}
	lo, hi, first, n := int(r[12]), int(r[13]), int(r[18]), int(r[19])
	if n <= 0 || lo < 8 || first < lo || first+n-1 > hi || hi > 255 || len(r) != 32+n*4 || xgb.Get32(r[4:]) != uint32(n) {
		return nil, fmt.Errorf("x11: malformed XKB key names")
	}
	result := make(map[desktop.KeyUsage]byte)
	dupes := make(map[desktop.KeyUsage]bool)
	for i := 0; i < n; i++ {
		name := strings.TrimRight(string(r[32+i*4:36+i*4]), "\x00")
		usage, ok := xkbPhysicalNames[name]
		if !ok {
			continue
		}
		if _, exists := result[usage]; exists {
			dupes[usage] = true
		}
		result[usage] = byte(first + i)
	}
	for u := range dupes {
		delete(result, u)
	}
	if len(result) == 0 {
		return nil, desktop.ErrUnsupportedInput
	}
	return result, nil
}
func xkbNeutralState(c *xgb.Conn, opcode, allowed byte) error {
	if opcode == 0 {
		return desktop.ErrUnsupportedInput
	}
	b := make([]byte, 8)
	b[0], b[1] = opcode, 4
	xgb.Put16(b[2:], 2)
	xgb.Put16(b[4:], xkbCoreKeyboard)
	r, e := xkbRequest(c, b)
	if e != nil {
		return e
	}
	// Core map columns 0/1 below are safe only in group 0 with no active
	// modifiers (including Caps Lock/latches). Do not clear somebody's state.
	if r[8]&^allowed != 0 || r[9] != 0 || r[10] != 0 || r[11]&^allowed != 0 || r[12] != 0 {
		return desktop.ErrUnsupportedInput
	}
	return nil
}

// Names identify physical XKB positions, not the logical symbols printed by
// the active layout. Unrecognized or duplicate positions are unsupported.
var xkbPhysicalNames = func() map[string]desktop.KeyUsage {
	m := map[string]desktop.KeyUsage{
		"TLDE": 0x35, "BKSP": 0x2a, "TAB": 0x2b, "BKSL": 0x31, "CAPS": 0x39, "RTRN": 0x28,
		"LFSH": 0xe1, "RTSH": 0xe5, "LCTL": 0xe0, "RCTL": 0xe4, "LALT": 0xe2, "RALT": 0xe6,
		"LWIN": 0xe3, "RWIN": 0xe7, "SPCE": 0x2c, "ESC": 0x29, "LSGT": 0x64, "MENU": 0x65,
		"PRSC": 0x46, "SCLK": 0x47, "PAUS": 0x48, "INS": 0x49, "HOME": 0x4a, "PGUP": 0x4b,
		"DELE": 0x4c, "END": 0x4d, "PGDN": 0x4e, "RGHT": 0x4f, "LEFT": 0x50, "DOWN": 0x51, "UP": 0x52,
		"NMLK": 0x53, "KPDV": 0x54, "KPMU": 0x55, "KPSU": 0x56, "KPAD": 0x57, "KPEN": 0x58,
		"KP1": 0x59, "KP2": 0x5a, "KP3": 0x5b, "KP4": 0x5c, "KP5": 0x5d, "KP6": 0x5e,
		"KP7": 0x5f, "KP8": 0x60, "KP9": 0x61, "KP0": 0x62, "KPDL": 0x63,
	}
	for i, ch := range "1234567890-=" {
		u := desktop.KeyUsage(0x1e + i)
		switch ch {
		case '-':
			u = 0x2d
		case '=':
			u = 0x2e
		}
		m[fmt.Sprintf("AE%02d", i+1)] = u
	}
	rows := []struct{ prefix, letters string }{{"AD", "qwertyuiop[]"}, {"AC", "asdfghjkl;'"}, {"AB", "zxcvbnm,./"}}
	for _, row := range rows {
		for i, ch := range row.letters {
			var u desktop.KeyUsage
			switch ch {
			case '[':
				u = 0x2f
			case ']':
				u = 0x30
			case ';':
				u = 0x33
			case '\'':
				u = 0x34
			case ',':
				u = 0x36
			case '.':
				u = 0x37
			case '/':
				u = 0x38
			default:
				u = desktop.KeyUsage(0x04 + ch - 'a')
			}
			m[fmt.Sprintf("%s%02d", row.prefix, i+1)] = u
		}
	}
	for i := 1; i <= 12; i++ {
		m[fmt.Sprintf("FK%02d", i)] = desktop.KeyUsage(0x3a + i - 1)
	}
	return m
}()
