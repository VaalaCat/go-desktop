package nativecapture

import (
	"errors"
	"image"
	"sort"
	"time"

	"github.com/VaalaCat/go-desktop/frame"
	cpustore "github.com/VaalaCat/go-desktop/internal/framestore"
)

const (
	maxDXGIRegions        = 512
	dxgiReconcileInterval = 2 * time.Second
	dxgiReconcileFrames   = 120
)

// MoveRect is native Desktop Duplication metadata. Its source is relative to
// the previous acquired image for this duplication session; destination is
// in the new image. This CPU candidate copies current destination pixels from
// the acquired texture rather than replaying a move in a potentially stale
// viewer's framebuffer. Source remains validated; no unscoped CopyRect leak.
type MoveRect struct {
	Source      image.Point
	Destination image.Rectangle
}

// DXGIDamageStats records native readback work, not wire encoding. The fields
// are cumulative for one capture session. MoveRects counts successfully
// validated move metadata used for current-destination readback.
type DXGIDamageStats struct {
	AcquiredFrames, PointerOnly, Timeouts                    uint64
	PatchFrames, FullFrames, FallbackFrames, ReconcileFrames uint64
	MoveRects, DirtyRects, CopiedPixels                      uint64
	MapCalls, UnmapCalls                                     uint64
}

// planDXGIDamage validates the complete native batch against the current and
// previous geometry, then creates the union-as-list of move destinations and
// dirty rectangles. Reading final texture pixels makes overlaps harmless.
// Count and sum-area budgets bound both D3D calls and Go allocations.
func planDXGIDamage(size image.Point, moves []MoveRect, dirty []image.Rectangle) ([]image.Rectangle, bool) {
	if size.X <= 0 || size.Y <= 0 || size.X > 65535 || size.Y > 65535 || int64(size.X)*int64(size.Y) > frame.DefaultMaxPixels ||
		len(moves) > maxDXGIRegions || len(dirty) > maxDXGIRegions || len(moves)+len(dirty) == 0 || len(moves)+len(dirty) > maxDXGIRegions {
		return nil, false
	}
	bounds := image.Rectangle{Max: size}
	out := make([]image.Rectangle, 0, len(moves)+len(dirty))
	var area int64
	add := func(r image.Rectangle) bool {
		if r.Empty() || !r.In(bounds) {
			return false
		}
		area += int64(r.Dx()) * int64(r.Dy())
		if area > int64(size.X)*int64(size.Y)/2 {
			return false
		}
		out = append(out, r)
		return true
	}
	for _, m := range moves {
		r := m.Destination
		// Validate dimensions before adding to coordinates (malformed
		// source points must not overflow Go ints).
		if r.Empty() || !r.In(bounds) || m.Source.X < 0 || m.Source.Y < 0 || m.Source.X > size.X-r.Dx() || m.Source.Y > size.Y-r.Dy() {
			return nil, false
		}
		if !add(r) {
			return nil, false
		}
	}
	for _, r := range dirty {
		if !add(r) {
			return nil, false
		}
	}
	return out, true
}

type damageBaseline struct {
	lastFull time.Time
	partials int
}

func (b *damageBaseline) needsFull(now time.Time) bool {
	return b.lastFull.IsZero() || now.Before(b.lastFull) || now.Sub(b.lastFull) >= dxgiReconcileInterval || b.partials >= dxgiReconcileFrames
}
func (b *damageBaseline) full(now time.Time) { b.lastFull = now; b.partials = 0 }
func (b *damageBaseline) patch()             { b.partials++ }

// mappedReadback lives only inside one successful D3D Map/Unmap pair.
type mappedReadback struct {
	bytes  []byte
	stride int
	unmap  func()
}

// copyReadback copies only requested rectangles from staging memory into
// immutable CPU-owned patches. No producer mapping escapes this function.
// A full extent is also represented as one patch for the initial/full path.
func copyReadback(size image.Point, rects []image.Rectangle, mapRead func() (mappedReadback, error)) (out []cpustore.Patch, err error) {
	if size.X <= 0 || size.Y <= 0 || len(rects) == 0 || len(rects) > maxDXGIRegions {
		return nil, errors.New("nativecapture: invalid readback plan")
	}
	bounds := image.Rectangle{Max: size}
	out = make([]cpustore.Patch, len(rects))
	var copied int64
	for i, r := range rects {
		if r.Empty() || !r.In(bounds) {
			return nil, errors.New("nativecapture: readback region outside desktop")
		}
		copied += int64(r.Dx()) * int64(r.Dy())
		if copied > int64(size.X)*int64(size.Y) {
			return nil, errors.New("nativecapture: excessive readback allocation")
		}
		b, e := frame.New(r.Dx(), r.Dy(), 0)
		if e != nil {
			return nil, e
		}
		out[i] = cpustore.Patch{Rect: r, Pix: b.Pix, Stride: b.Stride, Owned: true}
	}
	m, e := mapRead()
	if m.unmap != nil {
		defer m.unmap()
	}
	if e != nil {
		return nil, e
	}
	if m.unmap == nil || m.stride < size.X*4 || m.stride > len(m.bytes)/size.Y {
		return nil, errors.New("nativecapture: invalid staging mapping")
	}
	for _, p := range out {
		for y := 0; y < p.Rect.Dy(); y++ {
			off := (p.Rect.Min.Y+y)*m.stride + p.Rect.Min.X*4
			copy(p.Pix[y*p.Stride:(y+1)*p.Stride], m.bytes[off:off+p.Stride])
		}
	}
	return out, nil
}

// lazyPlan bounds a CPU repair from the latest immutable GPU snapshot. A
// changed/expired baseline or unverified native metadata forces a complete
// readback; a valid empty transition can reuse the prior CPU storage.
type lazyPlan struct {
	rects                     []image.Rectangle
	full, fallback, reconcile bool
}

func fullLazyPlan(size image.Point, fallback, reconcile bool) lazyPlan {
	return lazyPlan{rects: []image.Rectangle{{Max: size}}, full: true, fallback: fallback, reconcile: reconcile}
}
func lazyReadbackPlan(size image.Point, previous uint64, f frame.SurfaceFrame, baseline damageBaseline, now time.Time) lazyPlan {
	if previous == 0 || baseline.lastFull.IsZero() {
		return fullLazyPlan(size, false, false)
	}
	if baseline.needsFull(now) {
		return fullLazyPlan(size, false, true)
	}
	rects, known := f.DamageSince(previous)
	if !known || len(rects) > maxDXGIRegions {
		return fullLazyPlan(size, true, false)
	}
	var area int64
	bounds := image.Rectangle{Max: size}
	for _, r := range rects {
		if r.Empty() || !r.In(bounds) {
			return fullLazyPlan(size, true, false)
		}
		area += int64(r.Dx()) * int64(r.Dy())
		if area > int64(size.X)*int64(size.Y)/2 {
			return fullLazyPlan(size, true, false)
		}
	}
	return lazyPlan{rects: rects}
}

// denseDirtyCoverage is deliberately independent of the half-frame CPU
// patch planner. Validate a single move-free dirty list without counting
// overlapping rectangles twice (overlaps are rejected conservatively).
func denseDirtyCoverage(size image.Point, moves []MoveRect, dirty []image.Rectangle) (uint64, bool) {
	if len(moves) != 0 || len(dirty) == 0 || len(dirty) > 64 || size.X <= 0 || size.Y <= 0 || size.X > 65535 || size.Y > 65535 || int64(size.X)*int64(size.Y) > frame.DefaultMaxPixels {
		return 0, false
	}
	bounds := image.Rectangle{Max: size}
	var area uint64
	for i, r := range dirty {
		if r.Empty() || !r.In(bounds) {
			return 0, false
		}
		for _, prior := range dirty[:i] {
			if r.Overlaps(prior) {
				return 0, false
			}
		}
		area += uint64(r.Dx()) * uint64(r.Dy())
	}
	return area, true
}

// dxgiMotionHints only nominates vectors; wire planning still checks the
// actual pixel reference. Native metadata has already passed damage bounds
// validation when this is called.
func dxgiMotionHints(base uint64, moves []MoveRect) frame.MotionHints {
	type candidate struct {
		off  image.Point
		area int64
	}
	var cands []candidate
	index := make(map[image.Point]int)
	for _, m := range moves {
		off := m.Source.Sub(m.Destination.Min)
		if off == (image.Point{}) {
			continue
		}
		area := int64(m.Destination.Dx()) * int64(m.Destination.Dy())
		if area <= 0 {
			continue
		}
		if i, ok := index[off]; ok {
			cands[i].area += area
		} else {
			index[off] = len(cands)
			cands = append(cands, candidate{off, area})
		}
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].area > cands[j].area })
	var v []image.Point
	for _, c := range cands[:min(4, len(cands))] {
		v = append(v, c.off)
	}
	return frame.NewMotionHints(base, v)
}
