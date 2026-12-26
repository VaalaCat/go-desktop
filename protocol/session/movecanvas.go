package session

import (
	"image"
	"slices"
	"sync"

	"github.com/VaalaCat/go-desktop/codec/lossless"
	"github.com/VaalaCat/go-desktop/frame"
)

// rectPixels is a compact private destination, addressed in canvas
// coordinates. Each rectangle owns a disjoint slice of the scratch arena.
type rectPixels struct {
	rect image.Rectangle
	pix  []byte
}

func (p *rectPixels) Bounds() image.Rectangle { return p.rect }
func (p *rectPixels) Row(y, x, width int) []byte {
	i := ((y-p.rect.Min.Y)*p.rect.Dx() + x - p.rect.Min.X) * 4
	return p.pix[i : i+width*4]
}

type moveScratch struct{ data []byte }

var moveScratchPool = sync.Pool{New: func() any { return new(moveScratch) }}

// commitBorrowedUpdate is a narrow transactional fast path for an exclusively
// owned canvas, optionally with verified moves sharing one vector, and
// small, disjoint repair rectangles.
// All reference-dependent and fallible repair decoding happens before the
// current canvas is touched. More complicated updates use the normal
// independent-candidate decoder.
func commitBorrowedUpdate(old *frame.Buffer, anchor frame.PixelReader, parts []frameRect) (bool, error) {
	if len(parts) == 0 || len(parts) > 32 {
		return false, nil
	}
	var moveStorage [32]frameRect
	moves := moveStorage[:0]
	var offset image.Point
	for _, p := range parts {
		if p.mode == frameCopy {
			v := p.source.Sub(p.r.Min)
			if len(moves) > 0 && v != offset {
				return false, nil
			}
			offset = v
			moves = append(moves, p)
		}
	}
	pixels := 0
	for i, p := range parts {
		for _, prev := range parts[:i] {
			if p.r.Overlaps(prev.r) {
				return false, nil
			}
		}
		switch p.mode {
		case frameCopy:
		case frameRaw, frameFill, frameBGR24:
		case frameAnchor:
			if len(p.data) != 0 {
				pixels += p.r.Dx() * p.r.Dy()
			}
		case frameAnchorSpans, frameMotionMask, frameMotionSelectors, frameSparse, frameZlib, frameBGR24Zlib, frameGradient, framePalette, frameRankPalette, frameResidualANS:
			pixels += p.r.Dx() * p.r.Dy()
		default:
			return false, nil
		}
	}
	if pixels > min(128*1024, old.Width*old.Height/8) {
		return false, nil
	}
	var staged [32]rectPixels
	var arena []byte
	if pixels != 0 {
		ws := moveScratchPool.Get().(*moveScratch)
		size := pixels * 4
		if cap(ws.data) < size {
			ws.data = make([]byte, size)
		} else {
			ws.data = ws.data[:size]
		}
		arena = ws.data
		defer func() { ws.data = ws.data[:0]; moveScratchPool.Put(ws) }()
	}
	for i, p := range parts {
		switch p.mode {
		case frameCopy, frameRaw, frameFill, frameBGR24:
			continue
		case frameAnchor:
			if len(p.data) == 0 {
				continue
			}
		}
		n := p.r.Dx() * p.r.Dy() * 4
		stage := &staged[i]
		*stage = rectPixels{p.r, arena[:n:n]}
		arena = arena[n:]
		var err error
		switch p.mode {
		case frameAnchor:
			err = lossless.DecodeSparseTo(stage, anchor, p.r, p.data)
		case frameMotionMask:
			err = lossless.DecodeMotionMaskTo(stage, old, p.r, p.source, p.data)
		case frameMotionSelectors:
			err = lossless.DecodeMotionSelectorsTo(stage, old, p.r, p.source, p.second, p.data)
		case frameAnchorSpans:
			err = lossless.DecodeAnchorSpansTo(stage, old, anchor, p.r, p.data)
		case frameSparse:
			err = lossless.DecodeSparseTo(stage, old, p.r, p.data)
		case frameResidualANS:
			err = lossless.DecodeResidualANSRect(stage, p.r, p.data)
		default:
			// Self-contained codecs can decode in local coordinates.
			b := &frame.Buffer{Pix: stage.pix, Stride: p.r.Dx() * 4, Width: p.r.Dx(), Height: p.r.Dy()}
			p.r = b.Bounds()
			switch p.mode {
			case framePalette:
				err = lossless.DecodePalette(b, p.r, p.data)
			case frameRankPalette:
				err = lossless.DecodeRankPalette(b, p.r, p.data)
			default:
				err = decodeFrameRect(b, p)
			}
		}
		if err != nil {
			return false, err
		}
	}
	// No fallible work remains. Copy from the old source before applying
	// disjoint repairs, even if any repair overlaps the old source.
	moveTranslationRects(old, moves, offset)
	for i, p := range parts {
		if p.mode == frameCopy {
			continue
		}
		switch {
		case staged[i].pix != nil:
			for y := p.r.Min.Y; y < p.r.Max.Y; y++ {
				copy(old.Row(y, p.r.Min.X, p.r.Dx()), staged[i].Row(y, p.r.Min.X, p.r.Dx()))
			}
		case p.mode == frameRaw:
			writeRawRect(old, p.r, p.data)
		case p.mode == frameBGR24:
			writeBGR24Rect(old, p.r, p.data)
		case p.mode == frameFill:
			fillCanvasRect(old, p.r, p.data)
		case p.mode == frameAnchor:
			for y := 0; y < p.r.Dy(); y++ {
				copy(old.Row(p.r.Min.Y+y, p.r.Min.X, p.r.Dx()), anchor.Row(p.source.Y+y, p.source.X, p.r.Dx()))
			}
		}
	}
	return true, nil
}

// Each move has the same source-minus-destination vector and disjoint
// destination geometry. A global row order for vertical motion guarantees
// that no previously written row is ever read as an old source. For pure
// horizontal motion, global X order gives the analogous invariant.
func moveTranslationRects(b *frame.Buffer, moves []frameRect, offset image.Point) {
	if len(moves) == 0 {
		return
	}
	if len(moves) == 1 {
		moveCanvas(b, moves[0].r, moves[0].source)
		return
	}
	if offset.Y == 0 || offset.X == 0 {
		// A pure axis translation can use whole rectangles in source
		// dependency order. Disjoint destinations that overlap on the
		// moving axis cannot overlap on the other axis.
		slices.SortFunc(moves, func(a, z frameRect) int {
			if offset.Y == 0 {
				if offset.X >= 0 {
					return a.r.Min.X - z.r.Min.X
				}
				return z.r.Min.X - a.r.Min.X
			}
			if offset.Y > 0 {
				return a.r.Min.Y - z.r.Min.Y
			}
			return z.r.Min.Y - a.r.Min.Y
		})
		for _, m := range moves {
			moveCanvas(b, m.r, m.source)
		}
		return
	}
	top, bottom := moves[0].r.Min.Y, moves[0].r.Max.Y
	for _, m := range moves[1:] {
		top = min(top, m.r.Min.Y)
		bottom = max(bottom, m.r.Max.Y)
	}
	copyRow := func(y int) {
		for _, m := range moves {
			if y >= m.r.Min.Y && y < m.r.Max.Y {
				x, w := m.r.Min.X, m.r.Dx()
				copy(b.Row(y, x, w), b.Row(y+offset.Y, x+offset.X, w))
			}
		}
	}
	if offset.Y > 0 {
		for y := top; y < bottom; y++ {
			copyRow(y)
		}
	} else {
		for y := bottom - 1; y >= top; y-- {
			copyRow(y)
		}
	}
}

// moveCanvas provides memmove semantics with two-dimensional overlap,
// including horizontal-only and diagonal motion.
func moveCanvas(b *frame.Buffer, r image.Rectangle, src image.Point) {
	if r.Min.X == 0 && src.X == 0 && r.Dx() == b.Width && b.Stride == b.Width*4 {
		copy(b.Pix[r.Min.Y*b.Stride:r.Max.Y*b.Stride], b.Pix[src.Y*b.Stride:(src.Y+r.Dy())*b.Stride])
		return
	}
	if r.Min.Y > src.Y {
		for y := r.Dy() - 1; y >= 0; y-- {
			copy(b.Row(r.Min.Y+y, r.Min.X, r.Dx()), b.Row(src.Y+y, src.X, r.Dx()))
		}
	} else {
		for y := 0; y < r.Dy(); y++ {
			copy(b.Row(r.Min.Y+y, r.Min.X, r.Dx()), b.Row(src.Y+y, src.X, r.Dx()))
		}
	}
}

// Both helpers accept only structurally validated literals.
func writeRawRect(dst *frame.Buffer, r image.Rectangle, data []byte) {
	stride := r.Dx() * 4
	for y := r.Min.Y; y < r.Max.Y; y++ {
		i := (y - r.Min.Y) * stride
		copy(dst.Row(y, r.Min.X, r.Dx()), data[i:i+stride])
	}
}
func fillCanvasRect(dst *frame.Buffer, r image.Rectangle, pixel []byte) {
	first := dst.Row(r.Min.Y, r.Min.X, r.Dx())
	copy(first, pixel)
	for n := 4; n < len(first); n *= 2 {
		copy(first[n:], first[:n])
	}
	for y := r.Min.Y + 1; y < r.Max.Y; y++ {
		copy(dst.Row(y, r.Min.X, r.Dx()), first)
	}
}

func writeBGR24Rect(dst *frame.Buffer, r image.Rectangle, data []byte) {
	stride := r.Dx() * 3
	for y := r.Min.Y; y < r.Max.Y; y++ {
		i := (y - r.Min.Y) * stride
		lossless.ExpandBGR24(dst.Row(y, r.Min.X, r.Dx()), data[i:i+stride])
	}
}
