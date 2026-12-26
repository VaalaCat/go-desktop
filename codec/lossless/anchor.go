package lossless

import (
	"bytes"
	"image"

	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/pixelmatch"
)

// MaxAnchorPixels caps the one retained immutable exact desktop image.
// 32 MiB BGRA is enough for a 3840x2160 source. Bigger sources simply use
// the ordinary previous-frame delta; reference storage is never unbounded.
const MaxAnchorPixels = 8 << 20

// EncodeAnchorRepair tests an exact same-position copy, then a sparse patch
// against the retained acknowledged full image. A miss is nil/false and not
// an encoding error. Keeping the original repair geometry allows the caller
// to select this candidate only if it beats the normal encoded rectangle;
// no extra rectangle headers or fragmentation can increase the wire size.
func EncodeAnchorRepair(anchor, current frame.PixelReader, r image.Rectangle) (same bool, patch []byte, err error) {
	if anchor == nil || current == nil || anchor.Bounds() != current.Bounds() || r.Empty() || !r.In(current.Bounds()) {
		return false, nil, nil
	}
	area := int64(r.Dx()) * int64(r.Dy())
	if area < 128 || area > MaxAnchorPixels {
		return false, nil, nil
	}
	if frame.SharesRegion(anchor, current, r) {
		return true, nil, nil
	}
	var aScratch, bScratch []byte
	as, _ := anchor.(frame.ScratchPixelReader)
	bs, _ := current.(frame.ScratchPixelReader)
	if as != nil {
		aScratch = make([]byte, r.Dx()*4)
	}
	if bs != nil {
		bScratch = make([]byte, r.Dx()*4)
	}
	equal := func(y int) bool {
		var a, b []byte
		if as != nil {
			a = as.RowWithScratch(y, r.Min.X, r.Dx(), aScratch)
		} else {
			a = anchor.Row(y, r.Min.X, r.Dx())
		}
		if bs != nil {
			b = bs.RowWithScratch(y, r.Min.X, r.Dx(), bScratch)
		} else {
			b = current.Row(y, r.Min.X, r.Dx())
		}
		return len(a) == r.Dx()*4 && len(b) == r.Dx()*4 && bytes.Equal(a, b)
	}
	mid := r.Min.Y + r.Dy()/2
	exact := equal(mid) && equal(r.Max.Y-1)
	if exact {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			if y != mid && y != r.Max.Y-1 && !equal(y) {
				exact = false
				break
			}
		}
	}
	if exact {
		return true, nil, nil
	}
	// The sparse codec has its own cheap density probe, full-byte matching,
	// exact mask/checksum validation and bounded literal expansion.
	patch, _, err = EncodeSparse(anchor, current, r)
	return false, patch, err
}

// FindAnchorCopy finds an exact rectangle at another location in the retained
// immutable image. First search the same columns (document scrolling), then
// a bounded short-needle search across rows. Every hit is fully verified.
// The caller should prefer ordinary encodings if their packet is smaller.
func FindAnchorCopy(anchor, current frame.PixelReader, r image.Rectangle) (image.Point, bool) {
	if anchor == nil || current == nil || anchor.Bounds() != current.Bounds() || r.Empty() || !r.In(current.Bounds()) || r.Dx() < 8 || int64(r.Dx())*int64(r.Dy()) < 128 {
		return image.Point{}, false
	}
	b := anchor.Bounds()
	if int64(b.Dx())*int64(b.Dy()) > MaxAnchorPixels {
		return image.Point{}, false
	}
	var aScratch, cScratch []byte
	as, _ := anchor.(frame.ScratchPixelReader)
	cs, _ := current.(frame.ScratchPixelReader)
	if as != nil {
		aScratch = make([]byte, b.Dx()*4)
	}
	if cs != nil {
		cScratch = make([]byte, r.Dx()*4)
	}
	arow := func(y, x, w int) []byte {
		if as != nil {
			return as.RowWithScratch(y, x, w, aScratch)
		}
		return anchor.Row(y, x, w)
	}
	crow := func(y, x, w int) []byte {
		if cs != nil {
			return cs.RowWithScratch(y, x, w, cScratch)
		}
		return current.Row(y, x, w)
	}
	// Pick a non-uniform 16-pixel seed, spread across the rectangle;
	// a flat background is not a useful search needle. Keep a copy so
	// scratch rows can safely be reused for verification.
	seedWidth := min(16, r.Dx())
	var needle [16 * 4]byte
	sx, sy := 0, 0
	found := false
	for _, dy := range []int{r.Dy() / 2, 0, r.Dy() - 1, r.Dy() / 4, r.Dy() * 3 / 4} {
		for _, dx := range []int{(r.Dx() - seedWidth) / 2, 0, r.Dx() - seedWidth, (r.Dx() - seedWidth) / 4} {
			row := crow(r.Min.Y+dy, r.Min.X+dx, seedWidth)
			if len(row) != seedWidth*4 {
				continue
			}
			for i := 4; i < len(row); i += 4 {
				if !bytes.Equal(row[:4], row[i:i+4]) {
					copy(needle[:], row)
					sx, sy = dx, dy
					found = true
					break
				}
			}
			if found {
				break
			}
		}
		if found {
			break
		}
	}
	if !found {
		return image.Point{}, false
	}
	n := needle[:seedWidth*4]
	checks := 0
	verify := func(src image.Point) bool {
		if !(image.Rectangle{Min: src, Max: src.Add(r.Size())}).In(b) {
			return false
		}
		if src == r.Min {
			return false
		}
		// Bound work on repeating backgrounds/text. Every true result
		// verifies all BGRA bytes, including alpha.
		if checks >= 32 {
			return false
		}
		checks++
		equal := func(dy int) bool {
			a := arow(src.Y+dy, src.X, r.Dx())
			z := crow(r.Min.Y+dy, r.Min.X, r.Dx())
			return len(a) == r.Dx()*4 && bytes.Equal(a, z)
		}
		if !equal(0) || !equal(r.Dy()-1) {
			return false
		}
		for dy := 1; dy < r.Dy()-1; dy++ {
			if !equal(dy) {
				return false
			}
		}
		return true
	}
	for y := b.Min.Y; y <= b.Max.Y-r.Dy() && checks < 32; y++ {
		if bytes.Equal(arow(y+sy, r.Min.X+sx, seedWidth), n) && verify(image.Pt(r.Min.X, y)) {
			return image.Pt(r.Min.X, y), true
		}
	}
	// Arbitrary columns: scan at most 2M candidate pixels per call. Larger
	// anchors retain the vertical search above and same-position fallback.
	if int64(b.Dx())*int64(b.Dy()) > 2<<20 || b.Dx() == r.Dx() {
		return image.Point{}, false
	}
	match := pixelmatch.New(n)
	for y := b.Min.Y; y <= b.Max.Y-r.Dy() && checks < 32; y++ {
		left, right := b.Min.X+sx, b.Max.X-r.Dx()+sx+seedWidth
		hay := arow(y+sy, left, right-left)
		start := 0
		var hits [4]int
		k := 0
		for k < len(hits) && start+len(n) <= len(hay) {
			j := match.Index(hay[start:])
			if j < 0 {
				break
			}
			j += start
			start = j + 4
			if j%4 == 0 {
				hits[k] = left + j/4 - sx
				k++
			}
		}
		for _, x := range hits[:k] {
			src := image.Pt(x, y)
			if x != r.Min.X && verify(src) {
				return src, true
			}
		}
	}
	return image.Point{}, false
}

// AnchorRegionEqual is a cheap first/last-row rejection followed by a full
// exact comparison. It does not encode or retain another image.
func AnchorRegionEqual(anchor, current frame.PixelReader, r image.Rectangle) bool {
	if anchor == nil || current == nil || anchor.Bounds() != current.Bounds() || r.Empty() || !r.In(current.Bounds()) {
		return false
	}
	if frame.SharesRegion(anchor, current, r) {
		return true
	}
	equal := func(y int) bool {
		a, c := anchor.Row(y, r.Min.X, r.Dx()), current.Row(y, r.Min.X, r.Dx())
		return len(a) == r.Dx()*4 && bytes.Equal(a, c)
	}
	if !equal(r.Min.Y) || !equal(r.Max.Y-1) {
		return false
	}
	for y := r.Min.Y + 1; y < r.Max.Y-1; y++ {
		if !equal(y) {
			return false
		}
	}
	return true
}
