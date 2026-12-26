package rfb

import (
	"bufio"
	"bytes"
	"image"
	"image/jpeg"
	"time"

	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/rfb/internal/wire"
)

// Standard Tight quality pseudo-encodings, not a private RFB extension.
// See RFB protocol specification §7.7.1.
func tightJPEGQuality(enc int32) int {
	if enc < EncodingJPEGQuality0 || enc > EncodingJPEGQuality9 {
		return 0
	}
	return int(enc-EncodingJPEGQuality0+1) * 10
}

const tightJPEGIdleRepair = 250 * time.Millisecond

type tightJPEGRepair struct {
	pending []image.Rectangle // conservative nonempty areas of lossy presentation
	last    time.Time
}

func (s *tightJPEGRepair) reset() { *s = tightJPEGRepair{} }
func (s *tightJPEGRepair) intersects(r image.Rectangle) bool {
	for _, v := range s.pending {
		if v.Overlaps(r) {
			return true
		}
	}
	return false
}
func (s *tightJPEGRepair) repair(r image.Rectangle) image.Rectangle {
	var union image.Rectangle
	for _, v := range s.pending {
		union = union.Union(v.Intersect(r))
	}
	return union
}

// The source baseline remains exact source pixels for damage detection, but
// pending lossy presentation must not be used as a CopyRect reference.
// Retire areas on successful exact writes, then add actually encoded JPEG
// rectangles. A conservative union bounds state under arbitrary partial requests.
func (s *tightJPEGRepair) commit(sent, lossy []image.Rectangle, now time.Time) {
	for _, r := range sent {
		if len(s.pending) == 0 {
			break
		}
		var next []image.Rectangle
		for _, v := range s.pending {
			next = append(next, subtractRect(v, r)...)
		}
		s.pending = next
		if len(s.pending) > 256 {
			var union image.Rectangle
			for _, v := range s.pending {
				union = union.Union(v)
			}
			s.pending = []image.Rectangle{union}
		}
	}
	if len(lossy) > 0 {
		var union image.Rectangle
		for _, v := range s.pending {
			union = union.Union(v)
		}
		for _, v := range lossy {
			union = union.Union(v)
		}
		s.pending = []image.Rectangle{union}
		s.last = now
	}
}

type tightJPEGWrite struct {
	quality int
	sent    []image.Rectangle
}

// Probe only substantial rich-color regions. Small UI
// rectangles and uniform/palette-friendly regions retain exact Tight/ZRLE.
// JPEG must be significantly smaller than a raw RGB rectangle. Encode before
// the rectangle header so a rejected candidate cannot corrupt stream state.
func tryTightJPEG(src frame.PixelReader, r image.Rectangle, p PixelFormat, quality int) ([]byte, bool) {
	area := r.Dx() * r.Dy()
	if quality <= 0 || p.Depth != 24 || p.BitsPerPixel != 32 || area < 16*1024 || area > 1<<19 || r.Dx() > 2048 ||
		!richColors(src, r) {
		return nil, false
	}
	im := image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	for y := 0; y < r.Dy(); y++ {
		row := src.Row(r.Min.Y+y, r.Min.X, r.Dx())
		dst := im.Pix[y*im.Stride:][:r.Dx()*4]
		frame.SwapRedBlue(dst, row, true)
	}
	var b bytes.Buffer
	if e := jpeg.Encode(&b, im, &jpeg.Options{Quality: quality}); e != nil || b.Len() > area || b.Len() > 0x3fffff {
		return nil, false
	}
	return b.Bytes(), true
}

func writeTightJPEG(w *bufio.Writer, r image.Rectangle, data []byte) error {
	h := rectHeader(r, EncodingTight)
	if e := wire.Write(w, h[:]); e != nil {
		return e
	}
	if e := w.WriteByte(0x90); e != nil {
		return e
	}
	if e := compactWrite(w, len(data)); e != nil {
		return e
	}
	return wire.Write(w, data)
}
