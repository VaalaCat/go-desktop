package frame

import (
	"errors"
	"image"
	"io"
)

// PixelDelta describes an atomic, packed BGRA update for a host renderer.
// Pixels are concatenated in Rectangles order, each rectangle tightly packed
// top-to-bottom with a stride of 4*Dx. Full updates cover the entire image;
// otherwise the consumer must already hold the exact Base sequence from the
// same source and geometry. Rectangles can overlap (every read is from the
// final immutable snapshot). Bytes is the number required, even on a short
// destination error.
type PixelDelta struct {
	Width, Height int
	Sequence      uint64
	Base          uint64
	Full          bool
	Rectangles    []image.Rectangle
	Bytes         int
}

// CopyDelta exports only the conservative damage since after when that exact
// history is available. Unknown, expired, oversized or dense changes fall
// back to a full update. after=0 requests a full image. A short destination
// is not modified, so a foreign host can retry without losing synchronization.
// The returned sequence and bytes always describe this same immutable snapshot.
func (f PixelFrame) CopyDelta(after uint64, dst []byte) (PixelDelta, error) {
	if f.Buffer == nil || f.Sequence == 0 {
		return PixelDelta{}, errors.New("frame: no pixel snapshot")
	}
	if err := f.Buffer.Validate(DefaultMaxPixels); err != nil {
		return PixelDelta{}, err
	}
	bounds := f.Buffer.Bounds()
	if bounds.Min != (image.Point{}) || bounds.Empty() || bounds.Dx() > 65535 || bounds.Dy() > 65535 || int64(bounds.Dx())*int64(bounds.Dy()) > DefaultMaxPixels {
		return PixelDelta{}, errors.New("frame: invalid delta geometry")
	}
	fullBytes := bounds.Dx() * bounds.Dy() * 4
	d := PixelDelta{Width: bounds.Dx(), Height: bounds.Dy(), Sequence: f.Sequence, Full: true, Bytes: fullBytes}
	if after != 0 && after < f.Sequence {
		if hints, ok := f.DamageSince(after); ok && len(hints) <= maxDamageRects {
			// Keep metadata and canvas submissions bounded. Merge adjacent
			// tiles only when their union is exactly rectangular (no holes),
			// so a fragmented codec update doesn't cause dozens of uploads.
			if rects, valid := compactDeltaRects(hints, bounds); valid {
				var area int64
				for _, r := range rects {
					area += deltaArea(r)
				}
				if area*4 < int64(fullBytes) {
					d.Full, d.Base, d.Bytes = false, after, int(area*4)
					d.Rectangles = rects
				}
			}
		}
	}
	if d.Full {
		d.Rectangles = []image.Rectangle{bounds}
	}
	if len(dst) < d.Bytes {
		return d, io.ErrShortBuffer
	}
	if b, ok := f.Buffer.(*Buffer); ok && d.Full && b.Stride == b.Width*4 {
		copy(dst[:d.Bytes], b.Pix[:d.Bytes])
		return d, nil
	}
	pos := 0
	for _, r := range d.Rectangles {
		n := r.Dx() * 4
		for y := r.Min.Y; y < r.Max.Y; y++ {
			// Use the destination row itself as scratch for split-row readers;
			// contiguous readers return their immutable bytes without allocation.
			row := dst[pos : pos+n]
			copy(row, scratchRow(f.Buffer, y, r.Min.X, r.Dx(), row))
			pos += n
		}
	}
	return d, nil
}

// compactDeltaRects reads no pixels and merges only provably contiguous
// rectangular areas. Every merge removes one entry, so searching again after
// an expansion still bounds the work quadratically by maxDamageRects.
func compactDeltaRects(hints []image.Rectangle, bounds image.Rectangle) ([]image.Rectangle, bool) {
	out := make([]image.Rectangle, 0, len(hints))
	for _, r := range hints {
		if r.Empty() || !r.In(bounds) {
			return nil, false
		}
		for i := 0; i < len(out); {
			q := out[i]
			u := r.Union(q)
			if deltaArea(u) != deltaArea(r)+deltaArea(q)-deltaArea(r.Intersect(q)) {
				i++
				continue
			}
			r = u
			out[i] = out[len(out)-1]
			out = out[:len(out)-1]
			i = 0
		}
		out = append(out, r)
	}
	return out, true
}

func deltaArea(r image.Rectangle) int64 {
	if r.Empty() {
		return 0
	}
	return int64(r.Dx()) * int64(r.Dy())
}
