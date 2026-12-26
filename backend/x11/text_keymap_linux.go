//go:build linux && !android

package x11

import (
	"errors"
	"fmt"

	"github.com/VaalaCat/go-desktop/backend/internal/inputcodes"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/jezek/xgb/xproto"
)

const maxTextKeyLeases = 32

type keyLease struct{ original, installed []xproto.Keysym }

func equalKeysyms(a, b []xproto.Keysym) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
func emptyKeysyms(a []xproto.Keysym) bool {
	if len(a) == 0 {
		return false
	}
	for _, x := range a {
		if x != 0 {
			return false
		}
	}
	return true
}
func (c *controller) readKeycode(k byte) ([]xproto.Keysym, error) {
	m, e := xproto.GetKeyboardMapping(c.conn, xproto.Keycode(k), 1).Reply()
	if e != nil {
		return nil, e
	}
	if m == nil || len(m.Keysyms) != int(m.KeysymsPerKeycode) || len(m.Keysyms) == 0 {
		return nil, desktop.ErrUnsupportedInput
	}
	return m.Keysyms, nil
}

// reserveTextKeys uses a short server grab only to reserve otherwise unused
// codes and verify what the server installed. It does not grab during key
// delivery. A lease stays live until ResetInput/Close so client event queues
// cannot observe a different Unicode mapping due to immediate code reuse.
func (c *controller) reserveTextKeys(chars []rune, allowed byte, focus xproto.Window) (result map[rune]byte, err error) {
	if len(chars) == 0 || len(chars) > maxTextKeyLeases-len(c.textKeymap) {
		return nil, fmt.Errorf("%w: bounded X11 text keycode capacity", desktop.ErrUnsupportedInput)
	}
	if err = xproto.GrabServerChecked(c.conn).Check(); err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, xproto.UngrabServerChecked(c.conn).Check()) }()
	f, e := xproto.GetInputFocus(c.conn).Reply()
	if e != nil {
		return nil, e
	}
	if f == nil || f.Focus != focus {
		return nil, desktop.ErrControlBusy
	}
	if e = c.textState(allowed); e != nil {
		return nil, e
	}
	setup := xproto.Setup(c.conn)
	n := int(setup.MaxKeycode) - int(setup.MinKeycode) + 1
	if n < 1 || n > 255 {
		return nil, desktop.ErrUnsupportedInput
	}
	m, e := xproto.GetKeyboardMapping(c.conn, setup.MinKeycode, byte(n)).Reply()
	if e != nil {
		return nil, e
	}
	mods, e := xproto.GetModifierMapping(c.conn).Reply()
	if e != nil {
		return nil, e
	}
	names, e := xkbNames(c.conn, c.xkb)
	if e != nil {
		return nil, e
	}
	if m == nil || mods == nil || m.KeysymsPerKeycode == 0 || len(m.Keysyms) != n*int(m.KeysymsPerKeycode) {
		return nil, desktop.ErrUnsupportedInput
	}
	stride := int(m.KeysymsPerKeycode)
	used := make(map[byte]bool)
	for _, k := range mods.Keycodes {
		used[byte(k)] = true
	}
	for _, k := range names {
		used[k] = true
	}
	for k := range c.textKeymap {
		used[k] = true
	}
	var spare []byte
	for i := n - 1; i >= 0 && len(spare) < len(chars); i-- {
		k := byte(int(setup.MinKeycode) + i)
		if !used[k] && emptyKeysyms(m.Keysyms[i*stride:(i+1)*stride]) {
			spare = append(spare, k)
		}
	}
	if len(spare) < len(chars) {
		return nil, fmt.Errorf("%w: not enough unused X11 keycodes (%d needed)", desktop.ErrUnsupportedInput, len(chars))
	}
	if c.textKeymap == nil {
		c.textKeymap = make(map[byte]keyLease)
	}
	result = make(map[rune]byte, len(chars))
	reserved := make([]byte, 0, len(chars))
	rollback := func() {
		for _, k := range reserved {
			err = errors.Join(err, c.restoreKeycodeLocked(k))
		}
	}
	defer func() {
		if err != nil {
			rollback()
			result = nil
		}
	}()
	for i, r := range chars {
		sym, ok := inputcodes.UnicodeKeysym(r)
		if !ok {
			return nil, desktop.ErrUnsupportedInput
		}
		k := spare[i]
		original, e := c.readKeycode(k)
		if e != nil {
			return nil, e
		}
		if !emptyKeysyms(original) {
			return nil, desktop.ErrControlBusy
		}
		requested := make([]xproto.Keysym, len(original))
		requested[0] = xproto.Keysym(sym)
		if e = xproto.ChangeKeyboardMappingChecked(c.conn, 1, xproto.Keycode(k), byte(len(requested)), requested).Check(); e != nil {
			return nil, e
		}
		c.textKeymap[k] = keyLease{original: append([]xproto.Keysym(nil), original...), installed: requested}
		reserved = append(reserved, k)
		installed, e := c.readKeycode(k)
		if e != nil {
			return nil, e
		}
		// The server may normalize the requested row. Record its actual
		// state before checking acceptance so rollback compares the correct
		// value while this server grab still excludes competing clients.
		c.textKeymap[k] = keyLease{original: append([]xproto.Keysym(nil), original...), installed: append([]xproto.Keysym(nil), installed...)}
		if len(installed) != len(original) || installed[0] != xproto.Keysym(sym) {
			return nil, fmt.Errorf("x11: server did not install Unicode keysym")
		}
		result[r] = k
	}
	return result, nil
}

// restoreKeycodeLocked is called under a short server grab. If another client
// changed the key, relinquish it without clobbering that other client's map.
func (c *controller) restoreKeycodeLocked(k byte) error {
	lease, ok := c.textKeymap[k]
	if !ok {
		return nil
	}
	if e := c.ensureReleased(k); e != nil {
		return e
	}
	current, e := c.readKeycode(k)
	if e != nil {
		return e
	}
	if !equalKeysyms(current, lease.installed) || len(current) != len(lease.original) {
		delete(c.textKeymap, k)
		return fmt.Errorf("x11: keycode %d changed externally; left unchanged", k)
	}
	if e = xproto.ChangeKeyboardMappingChecked(c.conn, 1, xproto.Keycode(k), byte(len(lease.original)), lease.original).Check(); e != nil {
		return e
	}
	delete(c.textKeymap, k)
	return nil
}
func (c *controller) restoreTextKeymap() (err error) {
	if len(c.textKeymap) == 0 {
		return nil
	}
	if err = xproto.GrabServerChecked(c.conn).Check(); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, xproto.UngrabServerChecked(c.conn).Check()) }()
	for k := range c.textKeymap {
		err = errors.Join(err, c.restoreKeycodeLocked(k))
	}
	return err
}
