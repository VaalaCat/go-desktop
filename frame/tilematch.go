package frame

import (
	"bytes"
	"image"
)

// translationTileMatcher verifies BGRA identity in candidate tiles. The
// flat-buffer path probes widely separated rows before scanning the rest;
// a successful match still compares every byte. Generic readers preserve
// immutable-storage proofs and scratch-row operation.
type translationTileMatcher struct {
	previous, current PixelReader
	prevFlat, curFlat *Buffer
	bounds            image.Rectangle
	pair              rowPair
	shared            SharedPixelReader
	prover            TranslatedRowsProver
}

func newTranslationTileMatcher(prev, cur PixelReader, width int) translationTileMatcher {
	m := translationTileMatcher{previous: prev, current: cur, bounds: cur.Bounds(), pair: newRowPair(cur, prev, width)}
	m.prevFlat, _ = prev.(*Buffer)
	m.curFlat, _ = cur.(*Buffer)
	m.shared, _ = cur.(SharedPixelReader)
	m.prover, _ = cur.(TranslatedRowsProver)
	return m
}
func (m *translationTileMatcher) equal(r image.Rectangle, off image.Point) bool {
	if off == (image.Point{}) && m.shared != nil && m.shared.SharesRegion(m.previous, r) {
		return true
	}
	if !r.Add(off).In(m.bounds) {
		return false
	}
	if m.curFlat != nil && m.prevFlat != nil {
		return flatTileEqual(m.curFlat, m.prevFlat, r, off)
	}
	for y := r.Min.Y; y < r.Max.Y; {
		if m.prover != nil && off != (image.Point{}) {
			remaining := image.Rect(r.Min.X, y, r.Max.X, r.Max.Y)
			n := m.prover.ProvenTranslatedRows(m.previous, remaining, remaining.Min.Add(off))
			if n > 0 && n <= remaining.Dy() {
				y += n
				continue
			}
		}
		a := scratchRow(m.current, y, r.Min.X, r.Dx(), m.pair.aScratch)
		b := scratchRow(m.previous, y+off.Y, r.Min.X+off.X, r.Dx(), m.pair.bScratch)
		if len(a) != r.Dx()*4 || !bytes.Equal(a, b) {
			return false
		}
		y++
	}
	return true
}
func flatTileEqual(current, previous *Buffer, r image.Rectangle, off image.Point) bool {
	w, h := r.Dx()*4, r.Dy()
	a := r.Min.Y*current.Stride + r.Min.X*4
	b := (r.Min.Y+off.Y)*previous.Stride + (r.Min.X+off.X)*4
	mid, last := h/2, h-1
	check := func(y int) bool {
		i, j := a+y*current.Stride, b+y*previous.Stride
		return bytes.Equal(current.Pix[i:i+w], previous.Pix[j:j+w])
	}
	if !check(0) {
		return false
	}
	if h == 1 {
		return true
	}
	if !check(last) {
		return false
	}
	if mid != last && !check(mid) {
		return false
	}
	if same, ok := flatTileNative(current.Pix[a:a+last*current.Stride+w], previous.Pix[b:b+last*previous.Stride+w], current.Stride, previous.Stride, w, h); ok {
		return same
	}
	for y := 1; y < last; y++ {
		if y != mid && !check(y) {
			return false
		}
	}
	return true
}
