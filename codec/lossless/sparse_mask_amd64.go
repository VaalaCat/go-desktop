//go:build amd64 && !purego

package lossless

import "golang.org/x/sys/cpu"

const sparseMaskFast = true

//go:noescape
func sparseRowMaskAMD64(dst, a, b []byte)

//go:noescape
func sparseRowMaskAVX2(dst, a, b []byte)

func sparseRowMask(dst, a, b []byte) {
	if cpu.X86.HasAVX2 && len(dst) >= 4 {
		sparseRowMaskAVX2(dst, a, b)
		return
	}
	sparseRowMaskAMD64(dst, a, b)
}
