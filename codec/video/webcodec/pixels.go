package webcodec

import "github.com/VaalaCat/go-desktop/frame"

// packedBGRA borrows tightly packed pixels from the input (which must
// remain alive through js.CopyBytesToJS). For custom/padded strides it
// packs only visible rows. Input.Validate checks geometry before this call.
func packedBGRA(src *frame.Buffer, scratch []byte) (pixels, nextScratch []byte) {
	row := src.Width * 4
	n := row * src.Height
	if src.Stride == row {
		return src.Pix[:n:n], scratch
	}
	if cap(scratch) < n {
		scratch = make([]byte, n)
	} else {
		scratch = scratch[:n]
	}
	for y := 0; y < src.Height; y++ {
		copy(scratch[y*row:], src.Row(y, 0, src.Width))
	}
	return scratch, scratch
}
