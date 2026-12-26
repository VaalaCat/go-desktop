//go:build (!amd64 && !arm64) || purego

package lossless

func PackRGB24(dst, src []byte)            { Pack24Portable(dst, src, true) }
func PackBGR24(dst, src []byte)            { Pack24Portable(dst, src, false) }
func GradientRGBRow(out, row, prev []byte) { GradientRowPortable(out, row, prev, 1) }

func DefaultDenseGradientLevel() int { return 1 }

func decodeGradientNative(row, prev, in []byte) int { return 1 }

func ExpandBGR24(dst, src []byte) { ExpandBGR24Portable(dst, src) }
