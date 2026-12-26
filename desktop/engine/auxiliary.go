package engine

import (
	"context"
	"image"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

// ClipboardSnapshot borrows the authorized native clipboard from the current
// source. Engine sequence numbers survive display replacement, so callers can
// deduplicate independently of whichever backend currently owns the state.
func (s *Session) ClipboardSnapshot(ctx context.Context) (desktop.ClipboardSnapshot, <-chan struct{}, error) {
	if s.CurrentSpec().Target.Valid() {
		return desktop.ClipboardSnapshot{}, nil, desktop.ErrUnsupportedClipboard
	}
	s.clipboardMu.Lock()
	defer s.clipboardMu.Unlock()
	for {
		if err := ctx.Err(); err != nil {
			return desktop.ClipboardSnapshot{}, nil, err
		}
		d, generation, sourceErr := s.awaitSource(ctx)
		if sourceErr != nil {
			return desktop.ClipboardSnapshot{}, nil, sourceErr
		}
		if _, target := d.(desktop.TargetSource); target {
			return desktop.ClipboardSnapshot{}, nil, desktop.ErrUnsupportedClipboard
		}
		var result desktop.ClipboardSnapshot
		var changed <-chan struct{}
		var err error
		if source, ok := d.(desktop.ClipboardSource); ok {
			result, changed, err = source.ClipboardSnapshot(ctx)
		} else {
			err = desktop.ErrUnsupportedClipboard
		}
		s.mu.RLock()
		if s.closed {
			s.mu.RUnlock()
			return desktop.ClipboardSnapshot{}, nil, ErrClosed
		}
		current := generation == s.generation && s.transition == nil
		s.mu.RUnlock()
		if !current {
			continue
		}
		if err != nil {
			return desktop.ClipboardSnapshot{}, nil, err
		}
		if result.Sequence != 0 {
			result.Sequence = s.clipboardSeq.mapSequence(generation, result.Sequence)
		}
		return result, changed, nil
	}
}

func (v *view) ClipboardSnapshot(ctx context.Context) (desktop.ClipboardSnapshot, <-chan struct{}, error) {
	v.mu.Lock()
	closed := v.closed
	v.mu.Unlock()
	if closed {
		return desktop.ClipboardSnapshot{}, nil, ErrClosed
	}
	return v.s.ClipboardSnapshot(ctx)
}

// SetClipboard is a controller operation, independent from keyboard injection.
// Backend permission remains opt-in; a read-only view has no clipboard setter.
func (v *controlledView) SetClipboard(ctx context.Context, value desktop.ClipboardContent) error {
	if err := value.Validate(); err != nil {
		return err
	}
	return v.control(ctx, func(d desktop.Desktop) error {
		if v.s.spec.Target.Valid() {
			return desktop.ErrUnsupportedClipboard
		}
		sink, ok := d.(desktop.ClipboardSink)
		if !ok {
			return desktop.ErrUnsupportedClipboard
		}
		return sink.SetClipboard(ctx, value)
	})
}

// CursorSnapshot returns independent cursor metadata without cloning the
// framebuffer. The shape identity is remapped across backend replacement.
func (s *Session) CursorSnapshot(ctx context.Context) (desktop.Cursor, <-chan struct{}, error) {
	if s.CurrentSpec().Target.Valid() {
		return desktop.Cursor{}, nil, desktop.ErrCursorUnavailable
	}
	s.cursorMu.Lock()
	defer s.cursorMu.Unlock()
	for {
		if err := ctx.Err(); err != nil {
			return desktop.Cursor{}, nil, err
		}
		d, generation, sourceErr := s.awaitSource(ctx)
		if sourceErr != nil {
			return desktop.Cursor{}, nil, sourceErr
		}
		if _, target := d.(desktop.TargetSource); target {
			return desktop.Cursor{}, nil, desktop.ErrCursorUnavailable
		}
		var result desktop.Cursor
		var changed <-chan struct{}
		var err error
		if source, ok := d.(desktop.CursorSource); ok {
			result, changed, err = source.CursorSnapshot(ctx)
		} else {
			err = desktop.ErrCursorUnavailable
		}
		s.mu.RLock()
		if s.closed {
			s.mu.RUnlock()
			return desktop.Cursor{}, nil, ErrClosed
		}
		current := generation == s.generation && s.transition == nil
		s.mu.RUnlock()
		if !current {
			continue
		}
		if err != nil {
			return desktop.Cursor{}, nil, err
		}
		if err := result.Validate(); err != nil {
			return desktop.Cursor{}, nil, err
		}
		result.ShapeID = s.cursorSeq.mapSequence(generation, result.ShapeID)
		return result, changed, nil
	}
}

func (v *view) CursorSnapshot(ctx context.Context) (desktop.Cursor, <-chan struct{}, error) {
	v.mu.Lock()
	closed := v.closed
	v.mu.Unlock()
	if closed {
		return desktop.Cursor{}, nil, ErrClosed
	}
	return v.s.CursorSnapshot(ctx)
}

// SnapshotSurface borrows a retained native GPU surface from a capable
// backend. The caller owns the returned lease; no CPU readback is performed.
// Switching the engine releases only its old source, not outstanding leases.
func (s *Session) SnapshotSurface(ctx context.Context) (frame.SurfaceFrame, <-chan struct{}, error) {
	return s.snapshotSurface(ctx, nil)
}
func (s *Session) snapshotSurface(ctx context.Context, observe func(uint64)) (frame.SurfaceFrame, <-chan struct{}, error) {
	s.surfaceMu.Lock()
	defer s.surfaceMu.Unlock()
	for {
		if err := ctx.Err(); err != nil {
			return frame.SurfaceFrame{}, nil, err
		}
		d, generation, sourceErr := s.awaitSource(ctx)
		if sourceErr != nil {
			return frame.SurfaceFrame{}, nil, sourceErr
		}
		var result frame.SurfaceFrame
		var changed <-chan struct{}
		var err error
		if source, ok := d.(frame.SurfaceSource); ok {
			result, changed, err = source.SnapshotSurface(ctx)
		} else {
			err = frame.ErrSurfaceUnavailable
		}
		s.mu.RLock()
		if s.closed {
			s.mu.RUnlock()
			_ = result.Close()
			return frame.SurfaceFrame{}, nil, ErrClosed
		}
		current := generation == s.generation && s.transition == nil
		s.mu.RUnlock()
		if !current {
			_ = result.Close()
			continue
		}
		if err != nil {
			_ = result.Close()
			return frame.SurfaceFrame{}, changed, err
		}
		if result.Surface == nil {
			return frame.SurfaceFrame{}, changed, frame.ErrSurfaceUnavailable
		}
		raw := result.Sequence
		if generation != s.surfaceSeq.generation || raw != s.surfaceSeq.raw {
			p := s.surfaceSeq
			next := s.surfaceSeq.mapSequence(generation, raw)
			hints, known := result.DamageSince(p.raw)
			if p.sequence != 0 && p.generation == generation && known {
				s.surfaceDamageBase = p.sequence
				s.surfaceDamage = append([]image.Rectangle{}, hints...)
				s.surfaceDamageTrail = frame.ExtendDamageTrail(s.surfaceDamageTrail, p.sequence, next, s.surfaceDamage)
			} else {
				s.surfaceDamageBase = 0
				s.surfaceDamage = nil
				s.surfaceDamageTrail = nil
			}
		}
		result.Sequence = s.surfaceSeq.sequence
		result.DamageBase, result.Damage, result.DamageTrail = s.surfaceDamageBase, s.surfaceDamage, s.surfaceDamageTrail
		if observe != nil {
			observe(generation)
		}
		return result, changed, nil
	}
}
func (v *view) SnapshotSurface(ctx context.Context) (frame.SurfaceFrame, <-chan struct{}, error) {
	v.mu.Lock()
	closed := v.closed
	v.mu.Unlock()
	if closed {
		return frame.SurfaceFrame{}, nil, ErrClosed
	}
	return v.s.snapshotSurface(ctx, v.observe)
}
