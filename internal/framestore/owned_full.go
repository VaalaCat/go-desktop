package framestore

import (
	"bytes"
	"image"
)

// ownedFull compares normalized exclusively owned native pixels against the
// immutable prior. An aligned translation is only a proposal: every adopted
// band's complete opaque BGRA bytes must match exactly. The original native
// allocation is never retained by a partial reused band, so scrolling cannot
// retain one full-screen allocation for every newly exposed strip.
func (r *rows) ownedFull(pix []byte) (hints []image.Rectangle, next *rows) {
	stride := r.width * 4
	// Reuse only on a sufficiently large same-size capture. Small captures or
	// sparse overlay layouts still benefit from the same-position exact check.
	reused := 0
	for i, b := range r.bands {
		top := i * bandHeight
		v := pix[top*stride : (top+b.height)*stride]
		same := false
		if b.base == nil {
			same = bytes.Equal(b.data, v)
		} else {
			same = true
			for y := 0; y < b.height; y++ {
				if !b.equal(y, 0, b.width, v[y*stride:(y+1)*stride]) {
					same = false
					break
				}
			}
		}
		if same {
			reused++
		} else {
			hints = append(hints, image.Rect(0, top, r.width, top+b.height))
		}
	}
	if len(hints) == 0 {
		return nil, nil
	}
	matched := append([]*band(nil), r.bands...)
	for _, rect := range hints {
		matched[rect.Min.Y/bandHeight] = nil
	}
	if reused*2 < len(r.bands) && r.width >= 256 && r.height >= 128 {
		if shift := r.sampleBandShift(pix, hints); shift != 0 {
			for _, rect := range hints {
				i := rect.Min.Y / bandHeight
				j := i + shift
				if j < 0 || j >= len(r.bands) {
					continue
				}
				b := r.bands[j]
				if b.base == nil && b.height == rect.Dy() && bytes.Equal(b.data, pix[rect.Min.Y*stride:rect.Max.Y*stride]) {
					matched[i] = b
					reused++
				}
			}
		}
	}
	// Dense/mixed/noisy content uses the already-owned full readback. For a
	// useful amount of exact reuse, copy unmatched bands to one tight slab.
	// This deliberately drops the huge native readback instead of keeping a
	// small slice which would pin its entire backing allocation.
	if reused*2 < len(r.bands) {
		return hints, nil
	}
	missing := 0
	for i, b := range matched {
		if b == nil {
			missing += r.bands[i].height * stride
		}
	}
	slab := make([]byte, missing)
	at := 0
	for i, b := range matched {
		if b == nil {
			h := r.bands[i].height
			n := h * stride
			top := i * bandHeight
			data := slab[at : at+n : at+n]
			copy(data, pix[top*stride:(top+h)*stride])
			matched[i] = flatBand(r.width, h, data)
			at += n
		}
	}
	return hints, &rows{width: r.width, height: r.height, bands: matched}
}

// Sample bounded aligned offsets, positive and negative, from changed bands.
// Samples only select one candidate; false matches never omit repair pixels
// because ownedFull checks all of every adopted band afterwards.
func (r *rows) sampleBandShift(pix []byte, hints []image.Rectangle) int {
	if len(hints) < 4 {
		return 0
	}
	stride := r.width * 4
	const span = 64
	x := (r.width / 2) * 4
	// Uniformly sample at most 8 changed bands. In each compare two short
	// spans at different rows; require a majority, not one coincidental pixel.
	best, bestScore := 0, 0
	for distance := 1; distance <= 8; distance++ {
		for _, shift := range []int{distance, -distance} {
			hits, samples := 0, 0
			for k := 0; k < min(8, len(hints)); k++ {
				i := hints[k*len(hints)/min(8, len(hints))].Min.Y / bandHeight
				j := i + shift
				if j < 0 || j >= len(r.bands) {
					continue
				}
				b := r.bands[j]
				if b.base != nil || b.height < 2 || b.height != r.bands[i].height {
					continue
				}
				samples++
				a := i*bandHeight*stride + x
				z := (b.height/2 - 1) * stride
				if bytes.Equal(pix[a:a+span], b.data[x:x+span]) && bytes.Equal(pix[a+z:a+z+span], b.data[x+z:x+z+span]) {
					hits++
				}
			}
			if samples >= 4 && hits*4 >= samples*3 && hits > bestScore {
				best, bestScore = shift, hits
			}
		}
	}
	return best
}
