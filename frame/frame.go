// Package frame contains protocol-neutral CPU frame buffers and decoded updates.
// Optional native GPU resources have an independent lease contract in surface.go.
package frame

import (
	"fmt"
	"image"
	"time"
)

const DefaultMaxPixels = 16 * 1024 * 1024

// Buffer stores opaque BGRA8, top-left origin, tightly packed pixels.
// A snapshot published by a Source is immutable for the life of its readers.
type Buffer struct {
	Pix           []byte
	Stride        int
	Width, Height int
}

func New(width, height, maxPixels int) (*Buffer, error) {
	if maxPixels <= 0 {
		maxPixels = DefaultMaxPixels
	}
	if width <= 0 || height <= 0 || width > 65535 || height > 65535 || int64(width)*int64(height) > int64(maxPixels) {
		return nil, fmt.Errorf("frame: invalid or over-limit size %dx%d", width, height)
	}
	n := int64(width) * int64(height) * 4
	if n > int64(int(^uint(0)>>1)) {
		return nil, fmt.Errorf("frame: buffer size overflow")
	}
	return &Buffer{Pix: make([]byte, int(n)), Stride: width * 4, Width: width, Height: height}, nil
}
func (b *Buffer) Bounds() image.Rectangle { return image.Rect(0, 0, b.Width, b.Height) }
func (b *Buffer) Validate(maxPixels int) error {
	if b == nil {
		return fmt.Errorf("frame: nil buffer")
	}
	if maxPixels <= 0 {
		maxPixels = DefaultMaxPixels
	}
	if b.Width <= 0 || b.Height <= 0 || b.Width > 65535 || b.Height > 65535 || int64(b.Width)*int64(b.Height) > int64(maxPixels) || b.Stride < b.Width*4 || b.Stride > len(b.Pix)/b.Height {
		return fmt.Errorf("frame: invalid buffer layout")
	}
	return nil
}
func (b *Buffer) Row(y, x, w int) []byte { i := y*b.Stride + x*4; return b.Pix[i : i+w*4] }
func (b *Buffer) Clone() *Buffer {
	if b.Stride == b.Width*4 {
		// Clone contiguous rows directly, avoiding zero-initializing then
		// overwriting the whole allocation.
		return &Buffer{Pix: append([]byte(nil), b.Pix[:b.Stride*b.Height]...), Stride: b.Stride, Width: b.Width, Height: b.Height}
	}
	out, _ := New(b.Width, b.Height, b.Width*b.Height)
	for y := 0; y < b.Height; y++ {
		copy(out.Row(y, 0, b.Width), b.Row(y, 0, b.Width))
	}
	return out
}

// Frame represents an immutable source snapshot. Sequence is source-specific.
type Frame struct {
	Buffer   *Buffer
	Sequence uint64
	Time     time.Time
	// Optional immutable damage hint. Every difference from DamageBase's
	// snapshot must be included. Nil means unknown; clients that skipped
	// a sequence or have only a partial baseline must ignore the hint.
	DamageBase uint64
	Damage     []image.Rectangle
	Motion     MotionHints
}

// Update points at the current decoded framebuffer. Buffer is borrowed until
// the next ReadUpdate; Clone it before asynchronous retention.
type Update struct {
	Buffer  *Buffer
	Damage  []image.Rectangle
	Resized bool
}

// ConcurrentRows reports immutable, independent byte-slice reads.
func (*Buffer) ConcurrentRows() bool { return true }
