package engine

import (
	"context"
	"image"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

// SnapshotModesCoherent indicates whether the current native backend
// guarantees one raw sequence domain across all representations.
func (s *Session) SnapshotModesCoherent() bool {
	s.mu.RLock()
	d, closed := s.source, s.closed
	s.mu.RUnlock()
	v, ok := d.(desktop.SnapshotSource)
	return !closed && ok && v.SnapshotModesCoherent()
}

// SnapshotFrame maps one immutable provider snapshot to an engine sequence.
// No GPU lease is kept by the engine. New-mode callers can use this sequence
// across the coherent native and CPU modes; legacy native-only sources use
// a fresh baseline on mode change rather than inventing correspondence.
func (s *Session) SnapshotFrame(ctx context.Context, mode frame.SnapshotMode) (frame.Snapshot, <-chan struct{}, error) {
	for {
		if e := ctx.Err(); e != nil {
			return frame.Snapshot{}, nil, e
		}
		d, g, err := s.awaitSource(ctx)
		if err != nil {
			return frame.Snapshot{}, nil, err
		}
		domain := uint8(0)
		if mode == frame.SnapshotNative {
			domain = 1
		}
		if v, ok := d.(desktop.SnapshotSource); ok && v.SnapshotModesCoherent() {
			domain = 0
		}
		snap, ch, e := desktop.ReadSnapshot(ctx, d, mode)
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			snap.Close()
			return frame.Snapshot{}, nil, ErrClosed
		}
		if g != s.generation || s.transition != nil {
			s.mu.Unlock()
			snap.Close()
			continue
		}
		if e != nil {
			s.mu.Unlock()
			snap.Close()
			return frame.Snapshot{}, ch, e
		}
		raw := snap.Sequence
		p := s.snapIdentity
		sameDomain := p.generation == g && p.sequence != 0 && domain == s.snapDomain
		if sameDomain && raw > 0 && raw < p.raw {
			// Another concurrent consumer observed a newer snapshot while
			// this one read back pixels. Never publish a regressed identity.
			s.mu.Unlock()
			snap.Close()
			continue
		}
		zero, zeroOK := snap.Pixels.(*frame.Buffer)
		same := sameDomain && raw == p.raw && (raw > 0 || zeroOK && zero == s.snapLastZero)
		if !same {
			next := p.sequence + 1
			hints, known := snap.DamageSince(p.raw)
			if sameDomain && raw > p.raw && known {
				s.snapDamageBase = p.sequence
				s.snapDamage = append([]image.Rectangle{}, hints...)
				s.snapTrail = frame.ExtendDamageTrail(s.snapTrail, p.sequence, next, s.snapDamage)
			} else {
				s.snapDamageBase = 0
				s.snapDamage = nil
				s.snapTrail = nil
			}
			if sameDomain {
				s.snapMotion = frame.NewMotionHints(p.sequence, snap.Motion.Since(p.raw))
			} else {
				s.snapMotion = frame.MotionHints{}
			}
			s.snapIdentity = sequenceState{generation: g, sequence: next, raw: raw}
			s.snapDomain = domain
			s.snapLastZero = nil
			if raw == 0 && zeroOK {
				s.snapLastZero = zero
			}
		}
		snap.Sequence = s.snapIdentity.sequence
		snap.Generation = g
		snap.DamageBase, snap.Damage, snap.DamageTrail, snap.Motion = s.snapDamageBase, s.snapDamage, s.snapTrail, s.snapMotion
		s.mu.Unlock()
		return snap, ch, nil
	}
}
func (v *view) SnapshotModesCoherent() bool {
	v.mu.Lock()
	closed := v.closed
	v.mu.Unlock()
	return !closed && v.s.SnapshotModesCoherent()
}
func (v *view) SnapshotFrame(ctx context.Context, mode frame.SnapshotMode) (frame.Snapshot, <-chan struct{}, error) {
	v.mu.Lock()
	closed := v.closed
	v.mu.Unlock()
	if closed {
		return frame.Snapshot{}, nil, ErrClosed
	}
	f, ch, e := v.s.SnapshotFrame(ctx, mode)
	if e == nil {
		v.observe(f.Generation)
	}
	return f, ch, e
}

var _ desktop.SnapshotSource = (*Session)(nil)
var _ desktop.SnapshotSource = (*view)(nil)
