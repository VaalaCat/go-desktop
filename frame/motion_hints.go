package frame

import "image"

// MotionHints are bounded producer nominations, not copy proofs. Each vector
// is a previous-image source offset relative to the current destination.
// Base identifies the exact source sequence these hints refer to. They must
// only accelerate ordinary byte-for-byte verified copy planning.
type MotionHints struct {
	Base    uint64
	Vectors []image.Point
}

func NewMotionHints(base uint64, vectors []image.Point) MotionHints {
	if base == 0 {
		return MotionHints{}
	}
	var out []image.Point
	for _, v := range vectors {
		if v == (image.Point{}) {
			continue
		}
		seen := false
		for _, p := range out {
			if v == p {
				seen = true
				break
			}
		}
		if seen {
			continue
		}
		out = append(out, v)
		if len(out) == 4 {
			break
		}
	}
	if len(out) == 0 {
		return MotionHints{}
	}
	return MotionHints{Base: base, Vectors: out}
}

func (m MotionHints) Since(base uint64) []image.Point {
	if base == 0 || m.Base != base {
		return nil
	}
	return m.Vectors
}

// ProjectMotion maps source offsets into view coordinates only when the
// entire displacement is exactly representable in destination pixels.
// Non-integral offsets never become rounded CopyRect guesses. Even the
// aligned candidates still need verification against the actual output.
func (v *Viewport) ProjectMotion(m MotionHints, base uint64) MotionHints {
	if v == nil || v.Source.X <= 0 || v.Source.Y <= 0 {
		return MotionHints{}
	}
	out := make([]image.Point, 0, min(4, len(m.Vectors)))
	for _, p := range m.Vectors {
		if p.X <= -v.Source.X || p.X >= v.Source.X || p.Y <= -v.Source.Y || p.Y >= v.Source.Y {
			continue
		}
		x, y := int64(p.X)*int64(v.Content.Dx()), int64(p.Y)*int64(v.Content.Dy())
		if x%int64(v.Source.X) != 0 || y%int64(v.Source.Y) != 0 {
			continue
		}
		out = append(out, image.Pt(int(x/int64(v.Source.X)), int(y/int64(v.Source.Y))))
	}
	return NewMotionHints(base, out)
}
