//go:build linux && !android

package wayland

import (
	"fmt"
	"runtime"
	"unsafe"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

type keyMapping struct {
	code  uint32
	shift bool
}
type xkbNames struct{ rules, model, layout, variant, options *byte }
type keyboard struct {
	lib, libc, ctx, keymap, state     uintptr
	text                              []byte
	symbols                           map[uint32]keyMapping
	unrefCtx, unrefKeymap, unrefState func(uintptr)
	updateKey                         func(uintptr, uint32, uint32) uint32
	mods, layout                      func(uintptr, uint32) uint32
}

func keyboardAvailable() bool {
	k, e := newKeyboard()
	if e != nil {
		return false
	}
	k.close()
	return true
}

// We ask the compositor to install a dedicated US evdev keymap for our
// virtual keyboard. This is not a change to the user's physical keyboard.
// Raw USB usages remain layout-independent; RFB keysyms are mapped only
// when representable in this virtual layout (no clipboard text fallback).
func newKeyboard() (k *keyboard, err error) {
	k = &keyboard{symbols: make(map[uint32]keyMapping)}
	target := k
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("wayland: libxkbcommon binding: %v", p)
		}
		if err != nil {
			target.close()
			k = nil
		}
	}()
	if k.lib, err = purego.Dlopen("libxkbcommon.so.0", purego.RTLD_NOW|purego.RTLD_LOCAL); err != nil {
		return k, err
	}
	if k.libc, err = purego.Dlopen("libc.so.6", purego.RTLD_NOW|purego.RTLD_LOCAL); err != nil {
		return k, err
	}
	var newContext func(uint32) uintptr
	var newKeymap func(uintptr, *xkbNames, uint32) uintptr
	var newState func(uintptr) uintptr
	var keymapText func(uintptr, uint32) *byte
	var minKey, maxKey func(uintptr) uint32
	var syms func(uintptr, uint32, uint32, uint32, **uint32) int32
	var free func(*byte)
	purego.RegisterLibFunc(&newContext, k.lib, "xkb_context_new")
	purego.RegisterLibFunc(&k.unrefCtx, k.lib, "xkb_context_unref")
	purego.RegisterLibFunc(&newKeymap, k.lib, "xkb_keymap_new_from_names")
	purego.RegisterLibFunc(&k.unrefKeymap, k.lib, "xkb_keymap_unref")
	purego.RegisterLibFunc(&newState, k.lib, "xkb_state_new")
	purego.RegisterLibFunc(&k.unrefState, k.lib, "xkb_state_unref")
	purego.RegisterLibFunc(&keymapText, k.lib, "xkb_keymap_get_as_string")
	purego.RegisterLibFunc(&minKey, k.lib, "xkb_keymap_min_keycode")
	purego.RegisterLibFunc(&maxKey, k.lib, "xkb_keymap_max_keycode")
	purego.RegisterLibFunc(&syms, k.lib, "xkb_keymap_key_get_syms_by_level")
	purego.RegisterLibFunc(&k.updateKey, k.lib, "xkb_state_update_key")
	purego.RegisterLibFunc(&k.mods, k.lib, "xkb_state_serialize_mods")
	purego.RegisterLibFunc(&k.layout, k.lib, "xkb_state_serialize_layout")
	purego.RegisterLibFunc(&free, k.libc, "free")
	k.ctx = newContext(0)
	if k.ctx == 0 {
		return k, fmt.Errorf("wayland: cannot create XKB context")
	}
	rules, model, layout := []byte("evdev\x00"), []byte("pc105\x00"), []byte("us\x00")
	empty := []byte{0}
	names := xkbNames{rules: &rules[0], model: &model[0], layout: &layout[0], variant: &empty[0], options: &empty[0]}
	k.keymap = newKeymap(k.ctx, &names, 0)
	runtime.KeepAlive(names)
	if k.keymap == 0 {
		return k, fmt.Errorf("wayland: cannot build virtual XKB US keymap")
	}
	k.state = newState(k.keymap)
	if k.state == 0 {
		return k, fmt.Errorf("wayland: cannot create virtual XKB state")
	}
	p := keymapText(k.keymap, 1)
	if p == nil {
		return k, fmt.Errorf("wayland: cannot serialize virtual XKB keymap")
	}
	text := unix.BytePtrToString(p)
	free(p)
	if len(text) == 0 || len(text) > 1<<20 {
		return k, fmt.Errorf("wayland: invalid virtual XKB keymap size")
	}
	k.text = append([]byte(text), 0)
	lo, hi := minKey(k.keymap), maxKey(k.keymap)
	if lo < 8 || hi > 65535 || lo > hi {
		return k, fmt.Errorf("wayland: invalid XKB range")
	}
	for key := lo; key <= hi; key++ {
		for level := uint32(0); level < 2; level++ {
			var ptr *uint32
			n := syms(k.keymap, key, 0, level, &ptr)
			if ptr == nil || n <= 0 || n > 32 {
				continue
			}
			for _, s := range unsafe.Slice(ptr, int(n)) {
				if s == 0 {
					continue
				}
				if prev, ok := k.symbols[s]; !ok || (prev.shift && level == 0) {
					k.symbols[s] = keyMapping{code: key - 8, shift: level == 1}
				}
			}
		}
	}
	return k, nil
}
func (k *keyboard) close() {
	if k == nil {
		return
	}
	if k.state != 0 && k.unrefState != nil {
		k.unrefState(k.state)
		k.state = 0
	}
	if k.keymap != 0 && k.unrefKeymap != nil {
		k.unrefKeymap(k.keymap)
		k.keymap = 0
	}
	if k.ctx != 0 && k.unrefCtx != nil {
		k.unrefCtx(k.ctx)
		k.ctx = 0
	}
	if k.lib != 0 {
		_ = purego.Dlclose(k.lib)
		k.lib = 0
	}
	if k.libc != 0 {
		_ = purego.Dlclose(k.libc)
		k.libc = 0
	}
}
func (k *keyboard) publishKeymap(w *wire, id uint32) error { return publishKeymapBytes(w, id, k.text) }
func publishKeymapBytes(w *wire, id uint32, text []byte) error {
	fd, e := unix.MemfdCreate("go-desktop-virtual-keymap", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if e != nil {
		return e
	}
	defer unix.Close(fd)
	for i := 0; i < len(text); {
		n, e := unix.Write(fd, text[i:])
		if e != nil {
			return e
		}
		if n == 0 {
			return fmt.Errorf("wayland: short keymap write")
		}
		i += n
	}
	if _, e = unix.Seek(fd, 0, 0); e != nil {
		return e
	}
	if _, e = unix.FcntlInt(uintptr(fd), unix.F_ADD_SEALS, unix.F_SEAL_SHRINK|unix.F_SEAL_GROW|unix.F_SEAL_WRITE|unix.F_SEAL_SEAL); e != nil {
		return e
	}
	// keymap(format=WL_KEYBOARD_KEYMAP_FORMAT_XKB_V1, fd, size)
	return w.write(id, 0, words(1, uint32(len(text))), fd)
}
func (k *keyboard) modifiers() message {
	return words(k.mods(k.state, 1), k.mods(k.state, 2), k.mods(k.state, 4), k.layout(k.state, 128))
}
