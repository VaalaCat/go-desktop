//go:build darwin && arm64

package hwcodec

import (
	"testing"
	"unsafe"

	"github.com/ebitengine/purego"
)

// No Metal or display needed. Exercise the real purego marshalling path with
// the ABI-level scalar pointer signature, including destinationOrigin spilled
// to the stack. Distinct values expose both register and stack misordering.
func TestMetalBlitIndirectABI(t *testing.T) {
	called := false
	cb := purego.NewCallback(func(receiver, sel, src, ss, sl uintptr, origin, size *metalXYZ, dst, ds, dl uintptr, out *metalXYZ) {
		called = true
		if receiver != 11 || sel != 22 || src != 33 || ss != 44 || sl != 55 || dst != 88 || ds != 99 || dl != 111 {
			t.Errorf("scalar arguments misplaced: %d %d %d %d %d %d %d %d", receiver, sel, src, ss, sl, dst, ds, dl)
		}
		// A raw by-value destinationOrigin begins with a small integer,
		// not a valid address. Do not dereference that regression.
		if uintptr(unsafe.Pointer(origin)) < 4096 || uintptr(unsafe.Pointer(size)) < 4096 || uintptr(unsafe.Pointer(out)) < 4096 {
			t.Error("missing indirect aggregate pointer")
			return
		}
		if *origin != (metalXYZ{X: 61, Y: 62, Z: 63}) || *size != (metalXYZ{X: 71, Y: 72, Z: 73}) ||
			*out != (metalXYZ{X: 121, Y: 122, Z: 123}) {
			t.Errorf("wrong indirect aggregate values: %v %v %v", *origin, *size, *out)
		}
	})
	call := registerMetalBlit(cb)
	call(11, 22, 33, 44, 55, metalXYZ{X: 61, Y: 62, Z: 63}, metalXYZ{X: 71, Y: 72, Z: 73}, 88, 99, 111, metalXYZ{X: 121, Y: 122, Z: 123})
	if !called {
		t.Fatal("ABI callback not invoked")
	}
}
