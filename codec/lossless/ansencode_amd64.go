//go:build amd64 && !purego

package lossless

import "golang.org/x/sys/cpu"

//go:noescape
func encodeANSLanesBMI2(plane, scratch []byte, table *[256]ansEncoderSymbol, states *[4]uint32) int

func encodeANSLanesNative(plane, scratch []byte, table *[256]ansEncoderSymbol, states *[4]uint32) (int, bool) {
	if len(plane) < 1024 || len(scratch) < len(plane)*2 || !cpu.X86.HasBMI2 {
		return 0, false
	}
	pos := encodeANSLanesBMI2(plane, scratch, table, states)
	return pos, pos >= 0
}
