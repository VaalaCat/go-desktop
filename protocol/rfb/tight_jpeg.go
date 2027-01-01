package rfb

import (
	"bufio"
	"bytes"
	"image"
	"image/jpeg"
	"io"
	"time"

	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/visual"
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

type jpegDamage struct {
	rect    image.Rectangle
	changed time.Time
}

// Track exact presentation by region, not a whole-screen union or global
// last-motion timestamp. A video elsewhere must not delay a quiet photograph.
type tightJPEGRepair struct {
	pending []jpegDamage
}

func (s *tightJPEGRepair) reset() { *s = tightJPEGRepair{} }
func (s *tightJPEGRepair) intersects(r image.Rectangle) bool {
	for _, v := range s.pending {
		if v.rect.Overlaps(r) {
			return true
		}
	}
	return false
}

func (s *tightJPEGRepair) deadline(r image.Rectangle) (deadline time.Time) {
	for _, v := range s.pending {
		if v.rect.Overlaps(r) {
			d := v.changed.Add(tightJPEGIdleRepair)
			if deadline.IsZero() || d.Before(deadline) {
				deadline = d
			}
		}
	}
	return
}

// Preserve only repair pixels not already covered by a newer update. Changed
// pixels are independently eligible for another JPEG; quiet pixels are exact.
func (s *tightJPEGRepair) due(r image.Rectangle, changed []image.Rectangle, now time.Time, force bool) []image.Rectangle {
	var out []image.Rectangle
	for _, v := range s.pending {
		q := v.rect.Intersect(r)
		if q.Empty() || !force && now.Before(v.changed.Add(tightJPEGIdleRepair)) {
			continue
		}
		parts := []image.Rectangle{q}
		for _, d := range changed {
			var next []image.Rectangle
			for _, part := range parts {
				next = append(next, subtractRect(part, d)...)
			}
			parts = next
			if len(parts) == 0 {
				break
			}
			if len(parts) > 256 {
				return []image.Rectangle{r}
			}
		}
		out = append(out, parts...)
		if len(out) > 256 {
			return []image.Rectangle{r}
		}
	}
	return out
}

// CopyRect only reads an exact client reference. An ordered sequence may
// depend on another copy, so reject the entire group if any source is lossy.
func (s *tightJPEGRepair) safeCopies(copies []copyOp) bool {
	for _, c := range copies {
		if s.intersects(c.rect.Add(c.offset)) {
			return false
		}
	}
	return true
}

func (s *tightJPEGRepair) commit(sent, lossy []image.Rectangle, now time.Time) {
	for _, r := range sent {
		if len(s.pending) == 0 {
			break
		}
		var next []jpegDamage
		for _, v := range s.pending {
			for _, part := range subtractRect(v.rect, r) {
				next = append(next, jpegDamage{part, v.changed})
			}
		}
		s.pending = next
		s.bound(now)
	}
	for _, r := range lossy {
		s.pending = append(s.pending, jpegDamage{r, now})
	}
	s.bound(now)
}

func (s *tightJPEGRepair) bound(now time.Time) {
	if len(s.pending) > 256 {
		// Bound state under arbitrary partial updates. Conservatively mark a
		// union using the earliest deadline; never delay quiet exact repairs.
		var union image.Rectangle
		earliest := now
		for _, v := range s.pending {
			union = union.Union(v.rect)
			if v.changed.Before(earliest) {
				earliest = v.changed
			}
		}
		s.pending = []jpegDamage{{union, earliest}}
	}
}

type tightJPEGWrite struct {
	quality int
	allowed []image.Rectangle
	sent    []image.Rectangle
}

func (s *tightJPEGWrite) permits(r image.Rectangle) bool {
	for _, a := range s.allowed {
		if r.In(a) {
			return true
		}
	}
	return false
}

// Bound the split by the client's existing rectangle limit. If the budget
// cannot express mixed regions, that rectangle remains exact.
func partitionTightJPEG(src frame.PixelReader, rects []image.Rectangle, limit int, quality int) ([]image.Rectangle, *tightJPEGWrite) {
	state := &tightJPEGWrite{quality: quality}
	var out []image.Rectangle
	for i, r := range rects {
		remaining := limit - len(out) - (len(rects) - i - 1)
		if r.Dx()*r.Dy() < 16*1024 || remaining <= 0 {
			out = append(out, r)
			continue
		}
		parts := visual.Partition(src, r, 128)
		if len(parts) == 0 || len(parts) > remaining {
			out = append(out, r)
			continue
		}
		for _, p := range parts {
			out = append(out, p.Rect)
			if p.Content == visual.Continuous {
				state.allowed = append(state.allowed, p.Rect)
			}
		}
	}
	return out, state
}

// Measure only time inside transport writes, not encoding CPU or RTT. RFB
// does not provide a presentation ACK; this is bounded best-effort pressure.
type jpegWriteMeter struct {
	io.Writer
	enabled bool
	bytes   int
	blocked time.Duration
}

func (m *jpegWriteMeter) begin(enabled bool) { m.enabled, m.bytes, m.blocked = enabled, 0, 0 }
func (m *jpegWriteMeter) Write(p []byte) (int, error) {
	if !m.enabled {
		return m.Writer.Write(p)
	}
	start := time.Now()
	n, err := m.Writer.Write(p)
	m.blocked += time.Since(start)
	m.bytes += n
	return n, err
}

type jpegPressure struct{ penalty, clear int }

func (p *jpegPressure) quality(ceiling int) int {
	return max(min(30, ceiling), ceiling-p.penalty)
}
func (p *jpegPressure) observe(m jpegWriteMeter) {
	if m.bytes < 16*1024 {
		return
	}
	if m.blocked > 100*time.Millisecond {
		p.penalty = min(60, p.penalty+10)
		p.clear = 0
	} else if m.blocked < 35*time.Millisecond {
		p.clear++
		if p.clear >= 3 {
			p.penalty = max(0, p.penalty-10)
			p.clear = 0
		}
	} else {
		p.clear = 0
	}
}

// Probe only substantial rich-color regions. Small UI
// rectangles and uniform/palette-friendly regions retain exact Tight/ZRLE.
// JPEG must be significantly smaller than a raw RGB rectangle. Encode before
// the rectangle header so a rejected candidate cannot corrupt stream state.
func tryTightJPEG(src frame.PixelReader, r image.Rectangle, p PixelFormat, quality int) ([]byte, bool) {
	area := r.Dx() * r.Dy()
	if quality <= 0 || p.Depth != 24 || p.BitsPerPixel != 32 || area < 16*1024 || area > 1<<19 || r.Dx() > 2048 ||
		visual.Classify(src, r) != visual.Continuous || !richColors(src, r) {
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
