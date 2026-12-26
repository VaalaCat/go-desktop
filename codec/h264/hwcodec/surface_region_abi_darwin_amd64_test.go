//go:build darwin && amd64

package hwcodec

import (
	"testing"

	"github.com/ebitengine/purego"
)

// Intel ABI has by-value MEMORY-class structs; keep that representation
// distinct from the ARM64 caller-copy pointer path.
func TestMetalBlitByValueABI(t *testing.T) {
	called := false
	cb := purego.NewCallback(func(receiver, sel, src, ss, sl uintptr, origin, size metalXYZ, dst, ds, dl uintptr, out metalXYZ) {
		called = true
		if receiver != 11 || sel != 22 || src != 33 || ss != 44 || sl != 55 || dst != 88 || ds != 99 || dl != 111 ||
			origin != (metalXYZ{X: 61, Y: 62, Z: 63}) || size != (metalXYZ{X: 71, Y: 72, Z: 73}) || out != (metalXYZ{X: 121, Y: 122, Z: 123}) {
			t.Errorf("wrong SysV arguments: %d %d %d %d %d %v %v %d %d %d %v", receiver, sel, src, ss, sl, origin, size, dst, ds, dl, out)
		}
	})
	registerMetalBlit(cb)(11, 22, 33, 44, 55, metalXYZ{X: 61, Y: 62, Z: 63}, metalXYZ{X: 71, Y: 72, Z: 73}, 88, 99, 111, metalXYZ{X: 121, Y: 122, Z: 123})
	if !called {
		t.Fatal("ABI callback not invoked")
	}
}
