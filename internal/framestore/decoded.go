package framestore

import (
	"bytes"
	"image"

	"github.com/VaalaCat/go-desktop/frame"
)

// DecodedSnapshot freezes a borrowed, already-decoded framebuffer. Damage must
// include every write since previous; nil or a geometry change means unknown.
// Copy hints are only proposals: final destination bytes must match a previous
// immutable band exactly, including alpha, before that band can be shared.
// The caller may reuse decoded as soon as this function returns.
func DecodedSnapshot(previous frame.PixelReader, decoded *frame.Buffer, damage []image.Rectangle, copies []frame.CopyRegion) frame.PixelReader {
	bounds := decoded.Bounds()
	// Dense and flat-only snapshots have exactly the old contiguous-copy
	// cost. Only create band metadata when an incremental snapshot needs it.
	if previous == nil || previous.Bounds() != bounds || damage == nil {
		return decoded.Clone()
	}
	if len(damage) == 0 {
		return previous
	}
	if len(damage) > 256 || (len(damage) == 1 && damage[0] == bounds && len(copies) == 0) {
		return decoded.Clone()
	}
	var prior *rows
	switch p := previous.(type) {
	case *rows:
		prior = p
	case *frame.Buffer:
		// Previous is an immutable dense publication, so making views of
		// its pixels neither copies nor adopts mutable decoder storage.
		if p.Stride != p.Width*4 {
			return decoded.Clone()
		}
		prior = rowsFromFlat(p)
	default:
		return decoded.Clone()
	}
	// Consolidate each band's final dirty area instead of applying possibly
	// overlapping wire rectangles repeatedly.
	dirty := make([]image.Rectangle, len(prior.bands))
	for _, r := range damage {
		if r.Empty() || !r.In(bounds) {
			return decoded.Clone()
		}
		for i := r.Min.Y / bandHeight; i <= (r.Max.Y-1)/bandHeight; i++ {
			part := r.Intersect(image.Rect(0, i*bandHeight, prior.width, (i+1)*bandHeight))
			dirty[i] = dirty[i].Union(part)
		}
	}

	// Share band-aligned vertical copies, including overlapping
	// scrolls. ReadUpdate has already completed all in-place wire operations.
	// Checking final bytes makes a stale, reordered or overwritten proposal
	// harmless; never trust a CopyRect to refer to the preceding snapshot.
	var shared []*band
	if len(copies) > 0 && len(copies) <= 256 {
		shared = make([]*band, len(prior.bands))
		for _, c := range copies {
			dst := c.Destination
			dy := c.Source.Y - dst.Min.Y
			if dst.Empty() || !dst.In(bounds) || c.Source.X != dst.Min.X || dy == 0 || dy%bandHeight != 0 ||
				!dst.Add(image.Pt(0, dy)).In(bounds) {
				continue
			}
			for i := (dst.Min.Y + bandHeight - 1) / bandHeight; i < len(dirty); i++ {
				top := i * bandHeight
				current := prior.bands[i]
				bottom := top + current.height
				if bottom > dst.Max.Y {
					break
				}
				j := i + dy/bandHeight
				if dirty[i].Empty() || shared[i] != nil || j < 0 || j >= len(prior.bands) {
					continue
				}
				candidate := prior.bands[j]
				if candidate.height != current.height || candidate.base != nil {
					continue
				}
				// A matching complete band proves equality of all final
				// bytes, even when a later rectangle overlaps it or the
				// CopyRect covers only part of the band.
				equal := true
				if decoded.Stride == prior.width*4 {
					equal = bytes.Equal(candidate.data, decoded.Pix[top*decoded.Stride:bottom*decoded.Stride])
				} else {
					for y := top; y < bottom; y++ {
						if !bytes.Equal(candidate.row(y-top, 0, prior.width), decoded.Row(y, 0, prior.width)) {
							equal = false
							break
						}
					}
				}
				if equal {
					shared[i] = candidate
				}
			}
		}
	}
	copyPixels := int64(0)
	for i, r := range dirty {
		if r.Empty() || shared != nil && shared[i] != nil {
			continue
		}
		b := prior.bands[i]
		area := r.Dx() * r.Dy()
		if area*2 >= prior.width*b.height || b.depth >= maxBandDepth {
			area = prior.width * b.height
		}
		copyPixels += int64(area)
	}
	// When most pixels must be allocated anyway, preserve the original
	// single-copy contiguous path rather than fragmenting a video frame.
	if copyPixels*4 >= int64(prior.width)*int64(prior.height)*3 {
		return decoded.Clone()
	}
	next := &rows{width: prior.width, height: prior.height, bands: append([]*band(nil), prior.bands...)}
	for i, r := range dirty {
		if r.Empty() {
			continue
		}
		if shared != nil && shared[i] != nil {
			next.bands[i] = shared[i]
			continue
		}
		// Decoded bytes are not native readback: preserve all four channels.
		next.bands[i] = prior.bands[i].withPatch(r, decoded.Pix, decoded.Stride, image.Point{}, i*bandHeight, false, false)
	}
	return next
}
