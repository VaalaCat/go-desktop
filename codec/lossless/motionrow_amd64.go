//go:build amd64 && !purego

package lossless

// Each packed byte selects four BGRA pixels. Only lanes with selector 1
// are replaced by the second source; selector 2 is patched with literals.
var selectorSecondMask = func() (table [256][4]uint32) {
	for i := range table {
		for lane := 0; lane < 4; lane++ {
			if i>>uint(lane*2)&3 == 1 {
				table[i][lane] = ^uint32(0)
			}
		}
	}
	return
}()

//go:noescape
func applySelectorRowSSE2(dst, first, second, mask, values []byte, bpp int) (consumed int)

// Both complete reference rows and the selector/literal lengths were
// validated by the caller. Partial rows and short tails stay portable.
func applyFullSelectorRow(dst, first, second, mask, values []byte, bpp int) (int, bool) {
	if len(dst) < 128 || len(dst)&15 != 0 || len(first) != len(dst) || len(second) != len(dst) || len(mask) != len(dst)/16 {
		return 0, false
	}
	return applySelectorRowSSE2(dst, first, second, mask, values, bpp), true
}
