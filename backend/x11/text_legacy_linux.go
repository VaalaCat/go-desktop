//go:build linux && !android

package x11

import (
	"github.com/VaalaCat/go-desktop/backend/internal/inputcodes"
	"github.com/ebitengine/purego"
	"sync"
)

// KeysymUnicode maps the modern and Latin-1 encodings without a dependency;
// an optional native libxkbcommon additionally knows the historical X11
// Greek/Cyrillic/etc keysyms used by some existing layouts.
func keysymUnicode(sym uint32) (rune, bool) {
	if sym >= 0x20 && sym <= 0x7e || sym >= 0xa0 && sym <= 0xff {
		return rune(sym), true
	}
	if sym&0xff000000 == 0x01000000 {
		r := rune(sym & 0x00ffffff)
		_, ok := inputcodes.UnicodeKeysym(r)
		return r, ok
	}
	oldKeysymOnce.Do(func() {
		lib, e := purego.Dlopen("libxkbcommon.so.0", purego.RTLD_NOW|purego.RTLD_LOCAL)
		if e != nil {
			return
		}
		addr, e := purego.Dlsym(lib, "xkb_keysym_to_utf32")
		if e != nil {
			_ = purego.Dlclose(lib)
			return
		}
		purego.RegisterFunc(&oldKeysymToUTF32, addr)
		// Keep this process-wide helper (if present) loaded.
	})
	if oldKeysymToUTF32 != nil {
		r := rune(oldKeysymToUTF32(sym))
		_, ok := inputcodes.UnicodeKeysym(r)
		if ok {
			return r, true
		}
	}
	return 0, false
}

var oldKeysymOnce sync.Once
var oldKeysymToUTF32 func(uint32) uint32
