package framestore

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"sync"

	"github.com/VaalaCat/go-desktop/frame"
)

const bandHeight = 16
const maxBandDepth = 3

// A band is immutable. A dense band holds a flat pixel slab; a sparse band
// overlays a tight rectangle on an older immutable band. Fully superseded
// overlays are elided and chains are bounded; there is no unsafe pool.
type band struct {
	width, height int
	data          []byte
	base          *band
	patch         image.Rectangle // band-local rectangle; data is tight when base != nil
	depth         int
}

func flatBand(w, h int, pix []byte) *band { return &band{width: w, height: h, data: pix} }
func (b *band) row(y, x, w int) []byte    { return b.rowScratch(y, x, w, nil) }
func (b *band) rowScratch(y, x, w int, scratch []byte) []byte {
	if b.base == nil {
		off := (y*b.width + x) * 4
		return b.data[off : off+w*4 : off+w*4]
	}
	p := b.patch
	if y < p.Min.Y || y >= p.Max.Y || x+w <= p.Min.X || x >= p.Max.X {
		return b.base.rowScratch(y, x, w, scratch)
	}
	if x >= p.Min.X && x+w <= p.Max.X {
		off := ((y-p.Min.Y)*p.Dx() + x - p.Min.X) * 4
		return b.data[off : off+w*4 : off+w*4]
	}
	// Only callers requesting a span crossing an overlay boundary need a
	// contiguous temporary. Most RFB damage tiles are entirely inside or out.
	out := scratch
	if len(out) < w*4 {
		out = make([]byte, w*4)
	} else {
		out = out[:w*4]
	}
	b.copyRow(out, y, x, w)
	return out
}
func (b *band) copyRow(dst []byte, y, x, w int) {
	if b.base == nil {
		off := (y*b.width + x) * 4
		copy(dst, b.data[off:off+w*4])
		return
	}
	p := b.patch
	if y < p.Min.Y || y >= p.Max.Y || x+w <= p.Min.X || x >= p.Max.X {
		b.base.copyRow(dst, y, x, w)
		return
	}
	a, z := max(x, p.Min.X), min(x+w, p.Max.X)
	if a > x {
		b.base.copyRow(dst[:(a-x)*4], y, x, a-x)
	}
	off := ((y-p.Min.Y)*p.Dx() + a - p.Min.X) * 4
	copy(dst[(a-x)*4:(z-x)*4], b.data[off:off+(z-a)*4])
	if z < x+w {
		b.base.copyRow(dst[(z-x)*4:], y, z, x+w-z)
	}
}

// Compare across persistent patch boundaries without materializing a row.
func (b *band) equal(y, x, w int, pix []byte) bool {
	if b.base == nil {
		off := (y*b.width + x) * 4
		return equalRGB(b.data[off:off+w*4], pix)
	}
	p := b.patch
	if y < p.Min.Y || y >= p.Max.Y || x+w <= p.Min.X || x >= p.Max.X {
		return b.base.equal(y, x, w, pix)
	}
	a, z := max(x, p.Min.X), min(x+w, p.Max.X)
	if a > x && !b.base.equal(y, x, a-x, pix[:(a-x)*4]) {
		return false
	}
	off := ((y-p.Min.Y)*p.Dx() + a - p.Min.X) * 4
	if !equalRGB(b.data[off:off+(z-a)*4], pix[(a-x)*4:(z-x)*4]) {
		return false
	}
	return z == x+w || b.base.equal(y, z, x+w-z, pix[(z-x)*4:])
}
func (b *band) withPatch(part image.Rectangle, pix []byte, stride int, origin image.Point, bandTop int, owned, normalize bool) *band {
	local := part.Sub(image.Pt(0, bandTop))
	base := b
	for base.base != nil && base.patch.In(local) {
		base = base.base
	}
	area := local.Dx() * local.Dy()
	canAdopt := owned && stride == part.Dx()*4 && part.Min.X == origin.X
	// A checked XGB GetImage reply already owns the tight pixels. Even a
	// nearly full-width scroll damage region can retain them directly instead
	// of copying the old entire band and then copying the new patch again.
	// Full overwrite becomes a flat band; partial overwrite keeps bounded
	// overlays and drops fully superseded patches as above.
	if canAdopt && (area == b.width*b.height || base.depth < maxBandDepth) {
		a := (part.Min.Y - origin.Y) * stride
		out := pix[a : a+area*4 : a+area*4]
		if normalize {
			opaque(out)
		}
		if area == b.width*b.height {
			return flatBand(b.width, b.height, out)
		}
		return &band{width: b.width, height: b.height, data: out, base: base, patch: local, depth: base.depth + 1}
	}
	dense := area*2 >= b.width*b.height || base.depth >= maxBandDepth
	if dense {
		out := make([]byte, b.width*b.height*4)
		if area != b.width*b.height {
			for y := 0; y < b.height; y++ {
				b.copyRow(out[y*b.width*4:(y+1)*b.width*4], y, 0, b.width)
			}
		}
		for y := part.Min.Y; y < part.Max.Y; y++ {
			i := (y-origin.Y)*stride + (part.Min.X-origin.X)*4
			off := ((y-bandTop)*b.width + part.Min.X) * 4
			dst := out[off : off+part.Dx()*4]
			copy(dst, pix[i:i+len(dst)])
			if normalize {
				opaque(dst)
			}
		}
		return flatBand(b.width, b.height, out)
	}
	out := make([]byte, area*4)
	for y := part.Min.Y; y < part.Max.Y; y++ {
		i := (y-origin.Y)*stride + (part.Min.X-origin.X)*4
		off := (y - part.Min.Y) * part.Dx() * 4
		dst := out[off : off+part.Dx()*4]
		copy(dst, pix[i:i+len(dst)])
		if normalize {
			opaque(dst)
		}
	}
	return &band{width: b.width, height: b.height, data: out, base: base, patch: local, depth: base.depth + 1}
}

type rows struct {
	width, height int
	bands         []*band
	once          sync.Once
	flat          *frame.Buffer
}

func rowsFromFlat(b *frame.Buffer) *rows {
	r := &rows{width: b.Width, height: b.Height, bands: make([]*band, (b.Height+bandHeight-1)/bandHeight), flat: b}
	// Keep band metadata in one allocation for the dense frame path. All
	// these byte views already share the same immutable pixel allocation.
	slabs := make([]band, len(r.bands))
	for i := range r.bands {
		top := i * bandHeight
		h := min(bandHeight, b.Height-top)
		a, z := top*b.Stride, (top+h)*b.Stride
		slabs[i] = band{width: b.Width, height: h, data: b.Pix[a:z:z]}
		r.bands[i] = &slabs[i]
	}
	r.once.Do(func() {})
	return r
}
func (r *rows) ReaderIdentity() frame.ReaderIdentity { return frame.IdentityOf(r) }
func (r *rows) Bounds() image.Rectangle              { return image.Rect(0, 0, r.width, r.height) }
func (r *rows) Row(y, x, w int) []byte               { return r.bands[y/bandHeight].row(y%bandHeight, x, w) }
func (r *rows) RowWithScratch(y, x, w int, scratch []byte) []byte {
	return r.bands[y/bandHeight].rowScratch(y%bandHeight, x, w, scratch)
}
func (r *rows) Validate(max int) error {
	if max <= 0 {
		max = frame.DefaultMaxPixels
	}
	if r == nil || r.width <= 0 || r.height <= 0 || r.width > 65535 || r.height > 65535 || int64(r.width)*int64(r.height) > int64(max) || len(r.bands) != (r.height+bandHeight-1)/bandHeight {
		return fmt.Errorf("capture: invalid banded buffer")
	}
	// Band layouts are validated at construction and never mutate. Each
	// published read view needs only dimensions and band count validation.
	return nil
}
func (r *rows) Materialize() *frame.Buffer {
	r.once.Do(func() {
		r.flat, _ = frame.New(r.width, r.height, r.width*r.height)
		for y := 0; y < r.height; y++ {
			r.bands[y/bandHeight].copyRow(r.flat.Row(y, 0, r.width), y%bandHeight, 0, r.width)
		}
	})
	return r.flat
}
func (r *rows) plan(pix []byte, stride int, damage image.Rectangle) []image.Rectangle {
	var changed []image.Rectangle
	for i := damage.Min.Y / bandHeight; i <= (damage.Max.Y-1)/bandHeight; i++ {
		part := damage.Intersect(image.Rect(0, i*bandHeight, r.width, (i+1)*bandHeight))
		for y := part.Min.Y; y < part.Max.Y; y++ {
			p := (y-damage.Min.Y)*stride + (part.Min.X-damage.Min.X)*4
			if !r.bands[i].equal(y%bandHeight, part.Min.X, part.Dx(), pix[p:p+part.Dx()*4]) {
				changed = append(changed, part)
				break
			}
		}
	}
	return changed
}
func equalRGB(a, b []byte) bool {
	if bytes.Equal(a, b) {
		return true
	}
	i := 0
	for ; i+8 <= len(a); i += 8 {
		if (binary.LittleEndian.Uint64(a[i:])^binary.LittleEndian.Uint64(b[i:]))&0x00ffffff00ffffff != 0 {
			return false
		}
	}
	return i == len(a) || (binary.LittleEndian.Uint32(a[i:])^binary.LittleEndian.Uint32(b[i:]))&0x00ffffff == 0
}
func (r *rows) patch(pix []byte, stride int, damage image.Rectangle, parts []image.Rectangle, owned bool) *rows {
	next := &rows{width: r.width, height: r.height, bands: append([]*band(nil), r.bands...)}
	for _, part := range parts {
		i := part.Min.Y / bandHeight
		next.bands[i] = r.bands[i].withPatch(part, pix, stride, damage.Min, i*bandHeight, owned, true)
	}
	return next
}

// ConcurrentRows permits concurrent reads of the published immutable bands.
// Scratch spans belong to each individual caller.
func (*rows) ConcurrentRows() bool { return true }

// VerticalCopyHint proposes a shift from shared band identities, not from
// pixel samples or OS damage. The frame planner validates its own anchors;
// this method never declares changed output pixels exact.
func (r *rows) VerticalCopyHint(previous frame.PixelReader, region image.Rectangle) (int, bool) {
	q, ok := previous.(*rows)
	if !ok || r.width != q.width || r.height != q.height || region.Empty() || !region.In(r.Bounds()) {
		return 0, false
	}
	first, last := region.Min.Y/bandHeight, (region.Max.Y-1)/bandHeight
	count := min(8, last-first+1)
	if count < 4 {
		return 0, false
	}
	best, score := 0, 0
	for distance := 1; distance <= 256/bandHeight; distance++ {
		for _, shift := range [2]int{distance, -distance} {
			hits, sampled := 0, 0
			for k := 0; k < count; k++ {
				i := first + k*(last-first)/max(1, count-1)
				j := i + shift
				if j < 0 || j >= len(q.bands) {
					continue
				}
				sampled++
				if r.bands[i] == q.bands[j] {
					hits++
				}
			}
			if hits >= 4 && hits*4 >= sampled*3 && hits > score {
				best, score = shift, hits
			}
		}
	}
	return best * bandHeight, best != 0
}

// ProvenTranslatedRows proves same-column aligned vertical byte identity for
// a prefix. Stop at the first unknown band or overlapping patch; the caller
// then verifies the remaining rows normally. No pixel data is read.
func (r *rows) ProvenTranslatedRows(previous frame.PixelReader, dest image.Rectangle, source image.Point) int {
	q, banded := previous.(*rows)
	flat, contiguous := previous.(*frame.Buffer)
	if !banded && !contiguous || previous.Bounds() != r.Bounds() || dest.Empty() || !dest.In(r.Bounds()) ||
		source.X != dest.Min.X || (source.Y-dest.Min.Y)%bandHeight != 0 {
		return 0
	}
	if contiguous && (flat.Stride != flat.Width*4 || int64(flat.Stride)*int64(flat.Height) > int64(len(flat.Pix))) {
		return 0
	}
	delta := source.Sub(dest.Min)
	if !dest.Add(delta).In(r.Bounds()) {
		return 0
	}
	n := 0
	for y := dest.Min.Y; y < dest.Max.Y; {
		i, j := y/bandHeight, (y+delta.Y)/bandHeight
		top := i * bandHeight
		bottom := min(dest.Max.Y, top+bandHeight)
		local := image.Rect(dest.Min.X, y-top, dest.Max.X, bottom-top)
		a := r.bands[i]
		if a.height < local.Max.Y {
			return n
		}
		if contiguous {
			// A row band can be a zero-copy view of a formerly contiguous
			// snapshot. Prove identity by addresses and equal row strides;
			// overlays touching the rectangle remain unknown.
			for a.base != nil && !a.patch.Overlaps(local) {
				a = a.base
			}
			if a.base != nil {
				return n
			}
			off := (local.Min.Y*a.width + local.Min.X) * 4
			other := (y+delta.Y)*flat.Stride + local.Min.X*4
			if &a.data[off] != &flat.Pix[other] {
				return n
			}
		} else {
			b := q.bands[j]
			if b.height < local.Max.Y {
				return n
			}
			for a != b {
				if a.base != nil && !a.patch.Overlaps(local) {
					a = a.base
					continue
				}
				if b.base != nil && !b.patch.Overlaps(local) {
					b = b.base
					continue
				}
				return n
			}
		}
		n += bottom - y
		y = bottom
	}
	return n
}

var _ frame.VerticalCopyProposer = (*rows)(nil)
var _ frame.TranslatedRowsProver = (*rows)(nil)

// SharesRegion proves byte identity from immutable band references, including
// patches that overlap a band but not the requested rectangle. It allocates
// no scratch, does not compare hashes, and refuses unknown layouts.
func (r *rows) SharesRegion(other frame.PixelReader, rect image.Rectangle) bool {
	return !rect.Empty() && r.ProvenTranslatedRows(other, rect, rect.Min) == rect.Dy()
}

var _ frame.SharedPixelReader = (*rows)(nil)
