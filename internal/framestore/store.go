// Package framestore owns immutable CPU snapshots shared by native capture
// providers and decoded protocol sources. It depends only on frame, never on
// a transport, desktop provider or protocol.
package framestore

import (
	"context"
	"errors"
	"fmt"
	"image"
	"sync"
	"time"

	"github.com/VaalaCat/go-desktop/frame"
)

var ErrClosed = errors.New("capture: closed")

type Store struct {
	mu        sync.Mutex
	publishMu sync.Mutex
	current   frame.PixelFrame
	changed   chan struct{}
	err       error
	maxPixels int
}

func NewStore(maxPixels int) *Store {
	if maxPixels <= 0 {
		maxPixels = frame.DefaultMaxPixels
	}
	return &Store{changed: make(chan struct{}), maxPixels: maxPixels}
}

// PublishBGRA copies borrowed native bytes into owned immutable row bands,
// ignoring row padding and normalizing alpha to opaque. Unchanged bands
// retain their previous allocations. Dense frames use one contiguous buffer.
// The caller MUST keep pix valid until PublishBGRA returns; no reader retains
// the native buffer. Native GPU surface leases use a separate API.
func (s *Store) PublishBGRA(pix []byte, stride, width, height int, at time.Time) error {
	return s.publishBGRA(pix, stride, width, height, at, false)
}

// PublishOwnedBGRA takes an exclusively owned, tightly packed CPU allocation.
// It normalizes alpha in place and may retain pix until all immutable readers
// release it. Caller must relinquish the slice on success. Never pass borrowed
// native, reusable, or shared-memory bytes to this method.
func (s *Store) PublishOwnedBGRA(pix []byte, width, height int, at time.Time) error {
	return s.publishBGRA(pix, width*4, width, height, at, true)
}

func (s *Store) publishBGRA(pix []byte, stride, width, height int, at time.Time, owned bool) error {
	if width <= 0 || height <= 0 || width > 65535 || height > 65535 || int64(width)*int64(height) > int64(s.maxPixels) || stride < width*4 || stride > len(pix)/height {
		return fmt.Errorf("capture: invalid/over-limit BGRA layout (%dx%d stride=%d bytes=%d)", width, height, stride, len(pix))
	}
	s.publishMu.Lock()
	defer s.publishMu.Unlock()
	s.mu.Lock()
	old, failed := s.current.Buffer, s.err
	s.mu.Unlock()
	if failed != nil {
		return failed
	}
	bounds := image.Rect(0, 0, width, height)
	var next *rows
	var hints []image.Rectangle
	// XGB full-image replies own tight bytes. Normalize once, then use
	// byte equality for same-position/aligned shifted bands. Borrowed native
	// buffers retain the original RGB-only comparison/copy behavior.
	if owned && stride == width*4 {
		n := width * 4 * height
		pix = pix[:n:n]
		opaque(pix)
		if old != nil && old.Bounds() == bounds {
			hints, next = old.(*rows).ownedFull(pix)
			if len(hints) == 0 {
				return nil
			}
		}
		if next == nil {
			next = rowsFromFlat(&frame.Buffer{Pix: pix, Stride: stride, Width: width, Height: height})
		}
	} else {
		if old != nil && old.Bounds() == bounds {
			prior := old.(*rows)
			hints = prior.plan(pix, stride, bounds)
			if len(hints) == 0 {
				return nil
			}
			if len(hints)*2 < len(prior.bands) {
				next = prior.patch(pix, stride, bounds, hints, false)
			}
		}
		if next == nil {
			b, e := frame.New(width, height, s.maxPixels)
			if e != nil {
				return e
			}
			for y := 0; y < height; y++ {
				row := b.Row(y, 0, width)
				copy(row, pix[y*stride:y*stride+width*4])
				opaque(row)
			}
			next = rowsFromFlat(b)
		}
	}
	if at.IsZero() {
		at = time.Now()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	hints = mergeBands(hints)
	s.current = frame.PixelFrame{Buffer: next, Sequence: s.current.Sequence + 1, Time: at, DamageBase: s.current.Sequence, Damage: hints, DamageTrail: frame.ExtendDamageTrail(s.current.DamageTrail, s.current.Sequence, s.current.Sequence+1, hints)}
	close(s.changed)
	s.changed = make(chan struct{})
	return nil
}

// Snapshot waits for the initial frame, then returns the latest immutable
// snapshot and its matching change notification, as required by desktop.Source.
func (s *Store) Snapshot(ctx context.Context) (frame.Frame, <-chan struct{}, error) {
	f, ch, err := s.PixelSnapshot(ctx)
	if err != nil {
		return frame.Frame{}, ch, err
	}
	return f.Materialize(), ch, nil
}

// PixelSnapshot avoids contiguous materialization for encoders that read rows.
func (s *Store) PixelSnapshot(ctx context.Context) (frame.PixelFrame, <-chan struct{}, error) {
	for {
		if e := ctx.Err(); e != nil {
			return frame.PixelFrame{}, nil, e
		}
		s.mu.Lock()
		f, ch, e := s.current, s.changed, s.err
		s.mu.Unlock()
		if e != nil {
			return frame.PixelFrame{}, nil, e
		}
		if f.Buffer != nil {
			return f, ch, nil
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return frame.PixelFrame{}, nil, ctx.Err()
		}
	}
}
func (s *Store) Fail(e error) {
	if e == nil {
		e = ErrClosed
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return
	}
	s.err = e
	close(s.changed)
}
func (s *Store) Close() error { s.Fail(ErrClosed); return nil }

// Merge adjacent bands of identical width. Hints are immutable, disjoint,
// and conservative; omitted bands were compared RGB-exactly.
func mergeBands(rects []image.Rectangle) []image.Rectangle {
	out := rects[:0]
	for _, r := range rects {
		n := len(out)
		if n > 0 && out[n-1].Min.X == r.Min.X && out[n-1].Max.X == r.Max.X && out[n-1].Max.Y == r.Min.Y {
			out[n-1].Max.Y = r.Max.Y
		} else {
			out = append(out, r)
		}
	}
	return out
}

// PublishPatch copies a native damage rectangle into a new immutable
// snapshot, sharing unaffected row bands. Previous frames remain unchanged. Exact
// source-relative hints permit a viewer with that baseline to avoid scanning
// unrelated pixels. Caller must still periodically reconcile the full screen.
func (s *Store) PublishPatch(pix []byte, stride int, r image.Rectangle, at time.Time) error {
	return s.publishPatch(pix, stride, r, at, false)
}

// PublishOwnedPatch transfers an exclusive tight allocation to the immutable
// capture store; it may be retained by any reader. Never pass borrowed SHM.
func (s *Store) PublishOwnedPatch(pix []byte, r image.Rectangle, at time.Time) error {
	return s.publishPatch(pix, r.Dx()*4, r, at, true)
}

// Patch is an owned or borrowed native readback for a rectangle. All patches
// in one batch are applied in order and published as one frame/notification.
type Patch struct {
	Rect   image.Rectangle
	Pix    []byte
	Stride int
	Owned  bool
}

func (s *Store) publishPatch(pix []byte, stride int, r image.Rectangle, at time.Time, owned bool) error {
	return s.PublishPatches([]Patch{{Rect: r, Pix: pix, Stride: stride, Owned: owned}}, at)
}
func (s *Store) PublishPatches(patches []Patch, at time.Time) error {
	return s.PublishPatchesWithMotion(patches, at, nil)
}

// PublishPatchesWithMotion associates bounded native motion nominations
// atomically with this new source sequence. They are not copy proofs.
func (s *Store) PublishPatchesWithMotion(patches []Patch, at time.Time, vectors []image.Point) error {
	s.publishMu.Lock()
	defer s.publishMu.Unlock()
	s.mu.Lock()
	old, failed := s.current, s.err
	s.mu.Unlock()
	if failed != nil {
		return failed
	}
	if old.Buffer == nil {
		return fmt.Errorf("capture: patch before initial frame")
	}
	for _, p := range patches {
		r := p.Rect
		if r.Empty() || !r.In(old.Buffer.Bounds()) || p.Stride < r.Dx()*4 || p.Stride > len(p.Pix)/r.Dy() {
			return fmt.Errorf("capture: invalid patch layout")
		}
	}
	next := old.Buffer.(*rows)
	var hints []image.Rectangle
	for _, p := range patches {
		parts := next.plan(p.Pix, p.Stride, p.Rect)
		if len(parts) == 0 {
			continue
		}
		next = next.patch(p.Pix, p.Stride, p.Rect, parts, p.Owned)
		hints = append(hints, mergeBands(parts)...)
	}
	if len(hints) == 0 {
		return nil
	}
	if at.IsZero() {
		at = time.Now()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	s.current = frame.PixelFrame{Buffer: next, Sequence: old.Sequence + 1, Time: at, DamageBase: old.Sequence, Damage: hints, DamageTrail: frame.ExtendDamageTrail(old.DamageTrail, old.Sequence, old.Sequence+1, hints), Motion: frame.NewMotionHints(old.Sequence, vectors)}
	close(s.changed)
	s.changed = make(chan struct{})
	return nil
}
