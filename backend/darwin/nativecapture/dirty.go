package nativecapture

import (
	"errors"
	"fmt"
	"image"
	"math"
	"time"

	"github.com/VaalaCat/go-desktop/frame"
	cpustore "github.com/VaalaCat/go-desktop/internal/framestore"
)

const (
	maxDirtyRects          = 128
	maxDirtySamples        = 120
	dirtyReconcileInterval = 2 * time.Second
)

type dirtyRect struct{ X, Y, W, H float64 }

// planDirtyRects validates the whole metadata batch. A single malformed or
// out-of-bounds entry forces full readback, not silent omission. Dense or
// excessive metadata also falls back to one bounded full-frame copy. Rounding
// expands coverage so fractional edges cannot omit affected integer pixels.
func planDirtyRects(size image.Point, rects []dirtyRect) ([]image.Rectangle, bool) {
	if size.X <= 0 || size.Y <= 0 || size.X > 65535 || size.Y > 65535 || int64(size.X)*int64(size.Y) > frame.DefaultMaxPixels || len(rects) == 0 || len(rects) > maxDirtyRects {
		return nil, false
	}
	out := make([]image.Rectangle, 0, len(rects))
	var area int64
	for _, r := range rects {
		x1, y1 := r.X+r.W, r.Y+r.H
		for _, v := range []float64{r.X, r.Y, r.W, r.H, x1, y1} {
			if math.IsNaN(v) || math.IsInf(v, 0) {
				return nil, false
			}
		}
		if r.W <= 0 || r.H <= 0 || r.X < 0 || r.Y < 0 || x1 > float64(size.X) || y1 > float64(size.Y) {
			return nil, false
		}
		bounds := image.Rect(int(math.Floor(r.X)), int(math.Floor(r.Y)), int(math.Ceil(x1)), int(math.Ceil(y1)))
		if bounds.Empty() {
			return nil, false
		}
		area += int64(bounds.Dx()) * int64(bounds.Dy())
		// Include overlaps in the budget; they cannot increase allocation
		// beyond half of a complete source frame.
		if area > int64(size.X)*int64(size.Y)/2 {
			return nil, false
		}
		out = append(out, bounds)
	}
	return out, true
}

// dirtyBaseline is callback-local (the capture queue is serial). A lost or
// unparseable sample must not leave a relative-damage chain in use.
type dirtyBaseline struct {
	lastFull time.Time
	samples  int
	invalid  bool
}

func (b *dirtyBaseline) needsFull(now time.Time) bool {
	return b.invalid || b.lastFull.IsZero() || b.samples >= maxDirtySamples || now.Sub(b.lastFull) >= dirtyReconcileInterval || now.Before(b.lastFull)
}
func (b *dirtyBaseline) full(now time.Time) { b.invalid = false; b.lastFull = now; b.samples = 0 }
func (b *dirtyBaseline) partial()           { b.samples++ }
func (b *dirtyBaseline) lost()              { b.invalid = true }

// copyMappedPatches creates independent tight patch buffers before mapping,
// then copies only the selected rows during the native read lock. Every
// published patch is owned; the OS mapping is released before it escapes.
func copyMappedPatches(size image.Point, rects []image.Rectangle, mapRead func() (mappedBGRA, error)) (out []cpustore.Patch, err error) {
	if len(rects) == 0 || len(rects) > maxDirtyRects {
		return nil, errors.New("nativecapture: invalid dirty patch count")
	}
	if e := (frame.SurfaceDesc{Kind: frame.SurfaceCVPixelBuffer, Format: frame.SurfaceBGRA, Size: size}).Validate(); e != nil {
		return nil, e
	}
	bounds := image.Rectangle{Max: size}
	out = make([]cpustore.Patch, len(rects))
	var area int64
	for i, r := range rects {
		if r.Empty() || !r.In(bounds) {
			return nil, errors.New("nativecapture: dirty patch outside buffer")
		}
		area += int64(r.Dx()) * int64(r.Dy())
		if area > int64(size.X)*int64(size.Y)/2 {
			return nil, errors.New("nativecapture: dirty patch budget exceeded")
		}
		b, e := frame.New(r.Dx(), r.Dy(), 0)
		if e != nil {
			return nil, e
		}
		out[i] = cpustore.Patch{Rect: r, Pix: b.Pix, Stride: b.Stride, Owned: true}
	}
	m, e := mapRead()
	if m.release != nil {
		defer func() {
			if x := m.release(); x != nil {
				out = nil
				err = errors.Join(err, x)
			}
		}()
	}
	if e != nil {
		return nil, e
	}
	if m.release == nil {
		return nil, errors.New("nativecapture: missing CPU patch unlock")
	}
	if m.stride < size.X*4 || m.stride > len(m.bytes)/size.Y {
		return nil, fmt.Errorf("nativecapture: invalid mapped patch layout")
	}
	for _, p := range out {
		for y := 0; y < p.Rect.Dy(); y++ {
			off := (p.Rect.Min.Y+y)*m.stride + p.Rect.Min.X*4
			copy(p.Pix[y*p.Stride:(y+1)*p.Stride], m.bytes[off:off+p.Stride])
		}
	}
	return out, nil
}

// surfaceReadbackPlan uses the exact previous CPU snapshot's raw surface
// sequence. A retained surface can supersede intermediate captures, so only
// SurfaceStore's complete conservative trail may authorize a partial map.
// Periodic full reconciliation remains mandatory for opted-in SCK metadata.
type surfaceReadbackPlan struct {
	rects                     []image.Rectangle
	full, fallback, reconcile bool
}

func planSurfaceReadback(size image.Point, previous uint64, f frame.SurfaceFrame, baseline dirtyBaseline, now time.Time) surfaceReadbackPlan {
	full := func(fallback, reconcile bool) surfaceReadbackPlan {
		return surfaceReadbackPlan{full: true, fallback: fallback, reconcile: reconcile}
	}
	if previous == 0 {
		return full(false, false)
	}
	if baseline.needsFull(now) {
		return full(baseline.invalid, !baseline.invalid)
	}
	rects, ok := f.DamageSince(previous)
	if !ok || len(rects) == 0 || len(rects) > maxDirtyRects {
		return full(true, false)
	}
	bounds := image.Rectangle{Max: size}
	var area int64
	for _, r := range rects {
		if r.Empty() || !r.In(bounds) {
			return full(true, false)
		}
		area += int64(r.Dx()) * int64(r.Dy())
		if area > int64(size.X)*int64(size.Y)/2 {
			return full(true, false)
		}
	}
	return surfaceReadbackPlan{rects: rects}
}
