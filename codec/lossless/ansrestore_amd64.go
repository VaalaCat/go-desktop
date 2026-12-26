//go:build amd64 && !purego

package lossless

import "golang.org/x/sys/cpu"

var residualMergeMasks = func() (table [3][3][16]byte) {
	for block := 0; block < 3; block++ {
		for plane := 0; plane < 3; plane++ {
			for i := 0; i < 16; i++ {
				j := block*16 + i
				table[block][plane][i] = 128
				if j%3 == plane {
					table[block][plane][i] = byte(j / 3)
				}
			}
		}
	}
	return
}()

//go:noescape
func restoreResidualSSSE3(dst, g, r, b []byte)

func restoreResidualNative(dst, g, r, b []byte) int {
	n := len(g) &^ 15
	if !cpu.X86.HasSSSE3 || n < 16 {
		return 0
	}
	restoreResidualSSSE3(dst[:3*n], g[:n], r[:n], b[:n])
	return n
}
