//go:build amd64 && !purego

package lossless

import (
	"image"

	"github.com/VaalaCat/go-desktop/frame"
	"golang.org/x/sys/cpu"
)

//go:noescape
func opaqueRowsAVX2(pixels []byte, stride, rowBytes, rows int) bool

func opaqueFlatNative(src frame.PixelReader, r image.Rectangle) (bool, bool) {
	b, ok := src.(*frame.Buffer)
	if !ok || !cpu.X86.HasAVX2 || r.Dx() < 32 || r.Dy() < 4 {
		return false, false
	}
	if b == nil || b.Validate(int(^uint(0)>>1)) != nil || !r.In(b.Bounds()) {
		return false, true
	}
	start := r.Min.Y*b.Stride + r.Min.X*4
	end := start + (r.Dy()-1)*b.Stride + r.Dx()*4
	return opaqueRowsAVX2(b.Pix[start:end], b.Stride, r.Dx()*4, r.Dy()), true
}
