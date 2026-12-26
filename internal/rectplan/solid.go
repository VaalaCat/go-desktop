// Package rectplan contains bounded, byte-exact desktop geometry helpers.
// It knows neither the transport nor the selected wire codec.
package rectplan

import (
	"bytes"
	"encoding/binary"
	"image"
)

// Row returns width packed BGRA/XRGB pixels, as read-only bytes. A
// scratch-backed implementation may reuse storage within a lane (0 or 1),
// but must keep the two lanes independent.
type Row func(y, x, width, lane int) []byte

// Solid proves that every native pixel in r equals the same pixel. The
// corner checks cheaply reject photographic/gradient tiles; the final row
// comparison uses the runtime's optimized equality path. No sampling-only
// decision can produce a solid rectangle.
func Solid(row Row, r image.Rectangle) (uint32, bool) {
	if r.Empty() {
		return 0, false
	}
	a := row(r.Min.Y, r.Min.X, r.Dx(), 0)
	p := binary.LittleEndian.Uint32(a)
	last := row(r.Max.Y-1, r.Min.X, r.Dx(), 1)
	if binary.LittleEndian.Uint32(a[len(a)-4:]) != p ||
		binary.LittleEndian.Uint32(last) != p ||
		binary.LittleEndian.Uint32(last[len(last)-4:]) != p {
		return p, false
	}
	for i := 4; i < len(a); i += 4 {
		if binary.LittleEndian.Uint32(a[i:]) != p {
			return p, false
		}
	}
	for y := r.Min.Y + 1; y < r.Max.Y; y++ {
		if !bytes.Equal(a, row(y, r.Min.X, r.Dx(), 1)) {
			return p, false
		}
	}
	return p, true
}

type Rect struct {
	Bounds image.Rectangle
	Pixel  uint32
	Solid  bool
}

func area(r image.Rectangle) int { return r.Dx() * r.Dy() }

// likelyFlat bounds work on dense/photo and line-by-line scrolling scenes.
// At least one broad solid-looking patch must be present. These probes do
// not participate in the subsequent byte-exact proof.
func likelyFlat(row Row, r image.Rectangle) bool {
	matches := 0
	for yi := 0; yi < 4; yi++ {
		y := r.Min.Y + (2*yi+1)*r.Dy()/8
		y2 := min(y+12, r.Max.Y-1)
		for xi := 0; xi < 4; xi++ {
			x := r.Min.X + (2*xi+1)*r.Dx()/8
			n := min(16, r.Max.X-x)
			if n < 4 {
				continue
			}
			a, b := row(y, x, n, 0), row(y2, x, n, 1)
			v := binary.LittleEndian.Uint32(a)
			if binary.LittleEndian.Uint32(a[n*4-4:]) == v &&
				binary.LittleEndian.Uint32(b) == v &&
				binary.LittleEndian.Uint32(b[n*4-4:]) == v {
				matches++
				if matches >= 3 {
					return true
				}
			}
		}
	}
	return false
}

// expand grows a verified seed via disjoint strip proofs. Successful
// steps double in size; a failed step narrows until the exact edge. Never
// rescan already-admitted pixels. This avoids a full coarse-grid allocation
// and repeated large scans when the desktop contains broad flat areas.
func expand(row Row, seed Rect, within image.Rectangle) Rect {
	b := seed.Bounds
	search := func(maximum int, strip func(offset, n int) image.Rectangle) int {
		advanced, step := 0, 16
		for advanced < maximum {
			n := min(step, maximum-advanced)
			p, ok := Solid(row, strip(advanced, n))
			if ok && p == seed.Pixel {
				advanced += n
				step = min(step*2, maximum-advanced)
			} else if n > 1 {
				step = n / 2
			} else {
				break
			}
		}
		return advanced
	}
	b.Min.X -= search(b.Min.X-within.Min.X, func(off, n int) image.Rectangle {
		return image.Rect(b.Min.X-off-n, b.Min.Y, b.Min.X-off, b.Max.Y)
	})
	b.Max.X += search(within.Max.X-b.Max.X, func(off, n int) image.Rectangle {
		return image.Rect(b.Max.X+off, b.Min.Y, b.Max.X+off+n, b.Max.Y)
	})
	b.Min.Y -= search(b.Min.Y-within.Min.Y, func(off, n int) image.Rectangle {
		return image.Rect(b.Min.X, b.Min.Y-off-n, b.Max.X, b.Min.Y-off)
	})
	b.Max.Y += search(within.Max.Y-b.Max.Y, func(off, n int) image.Rectangle {
		return image.Rect(b.Min.X, b.Max.Y+off, b.Max.X, b.Max.Y+off+n)
	})
	seed.Bounds = b
	return seed
}

// Partition separates a few substantial flat areas from a larger dirty
// rectangle, using exact proofs and an explicit rectangle budget. The
// returned rectangles cover r exactly once. A nil result means retain the
// original encoding path (no allocation for dense or small controls).
//
// minCoverage is the required percentage of r occupied by proven flat
// rectangles. minArea and the budget are chosen by the calling encoder.
func Partition(row Row, r image.Rectangle, minArea, minCoverage, limit int) []Rect {
	if area(r) < minArea || limit < 1 {
		return nil
	}
	if p, ok := Solid(row, r); ok {
		return []Rect{{r, p, true}}
	}
	if limit < 2 || r.Dx() < 32 || r.Dy() < 32 || area(r) < 2*minArea || !likelyFlat(row, r) {
		return nil
	}
	out := []Rect{{Bounds: r}}
	covered := 0
	// A bounded grid supplies candidate points, not pixel proofs. A seed
	// only grows within one current remainder, ensuring disjoint geometry.
	// Limit failed/search work independently of display dimensions.
	const grid = 6
	const maxExtracted = 8
	extracted := 0
	for yi := 0; yi < grid && extracted < maxExtracted; yi++ {
		y := r.Min.Y + (2*yi+1)*r.Dy()/(2*grid)
		for xi := 0; xi < grid && extracted < maxExtracted; xi++ {
			x := r.Min.X + (2*xi+1)*r.Dx()/(2*grid)
			point := image.Pt(x, y)
			for i, rr := range out {
				if rr.Solid || !point.In(rr.Bounds) || area(rr.Bounds) < minArea {
					continue
				}
				seed := image.Rect(x-8, y-8, x+8, y+8).Intersect(rr.Bounds)
				if seed.Dx() < 8 || seed.Dy() < 8 {
					break
				}
				p, ok := Solid(row, seed)
				if !ok {
					break
				}
				s := expand(row, Rect{seed, p, true}, rr.Bounds)
				if area(s.Bounds) < minArea {
					break
				}
				b, sub := rr.Bounds, s.Bounds
				pieces := [4]image.Rectangle{
					image.Rect(b.Min.X, b.Min.Y, b.Max.X, sub.Min.Y),
					image.Rect(b.Min.X, sub.Max.Y, b.Max.X, b.Max.Y),
					image.Rect(b.Min.X, sub.Min.Y, sub.Min.X, sub.Max.Y),
					image.Rect(sub.Max.X, sub.Min.Y, b.Max.X, sub.Max.Y),
				}
				need := 0
				for _, p := range pieces {
					if !p.Empty() {
						need++
					}
				}
				if len(out)+need > limit {
					break
				}
				out[i] = s
				extracted++
				covered += area(sub)
				for _, p := range pieces {
					if !p.Empty() {
						out = append(out, Rect{Bounds: p})
					}
				}
				break
			}
		}
	}
	if int64(covered)*100 < int64(area(r))*int64(minCoverage) {
		return nil
	}
	return out
}
