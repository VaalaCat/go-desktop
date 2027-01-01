package frame

import (
	"errors"
	"image"
	"time"
)

// SnapshotMode selects what representation to acquire. CPU is the zero
// value. Native does not read back pixels. Paired requests a coherent CPU
// image with a native lease where the provider supports it.
type SnapshotMode uint8

const (
	SnapshotCPU SnapshotMode = iota
	SnapshotNative
	SnapshotPaired
)

var ErrIncoherentSnapshot = errors.New("frame: incoherent snapshot")

// Snapshot describes one immutable desktop image, with the representations
// requested by the consumer. Pixels is an immutable row view, Surface owns
// one native lease. Neither is mandatory individually, but at least one is
// present. A Snapshot has one source-relative sequence and damage history;
// do not compare sequences from distinct sources or legacy capture modes.
// Copying the value does not retain a native reference: use Retain.
type Snapshot struct {
	Sequence uint64
	// Generation changes when the engine replaces its source. Use it to
	// invalidate display transforms, semantic overlays and retained hints.
	Generation uint64
	// InputGeneration tracks source geometry for scaled views, independently
	// of the presentation generation.
	InputGeneration uint64
	Time            time.Time
	Size            image.Point
	DamageBase      uint64
	Damage          []image.Rectangle
	DamageTrail     []DamageSpan
	Motion          MotionHints
	Pixels          PixelReader
	Surface         *Surface
}

// NewSnapshot joins representations only when their source sequence, capture
// timestamp and geometry are identical. It takes ownership of native.Surface
// on success only. No readback, materialization or pixel copy occurs.
func NewSnapshot(p PixelFrame, native SurfaceFrame) (Snapshot, error) {
	if p.Buffer == nil && native.Surface == nil {
		return Snapshot{}, ErrIncoherentSnapshot
	}
	if p.Buffer != nil {
		bounds := p.Buffer.Bounds()
		if bounds.Min != (image.Point{}) || bounds.Empty() {
			return Snapshot{}, ErrIncoherentSnapshot
		}
		if native.Surface != nil {
			d, e := native.Surface.Desc()
			if e != nil || d.Size != bounds.Size() || p.Sequence != native.Sequence || p.Time.IsZero() || !p.Time.Equal(native.Time) {
				return Snapshot{}, ErrIncoherentSnapshot
			}
		}
		return Snapshot{Sequence: p.Sequence, Generation: p.Generation, InputGeneration: p.InputGeneration, Time: p.Time, Size: bounds.Size(), DamageBase: p.DamageBase, Damage: p.Damage, DamageTrail: p.DamageTrail, Motion: p.Motion, Pixels: p.Buffer, Surface: native.Surface}, nil
	}
	d, e := native.Surface.Desc()
	if e != nil {
		return Snapshot{}, e
	}
	return Snapshot{Sequence: native.Sequence, Time: native.Time, Size: d.Size, DamageBase: native.DamageBase, Damage: native.Damage, DamageTrail: native.DamageTrail, Motion: native.Motion, Surface: native.Surface}, nil
}
func (s Snapshot) PixelFrame() PixelFrame {
	return PixelFrame{Buffer: s.Pixels, Sequence: s.Sequence, Generation: s.Generation, InputGeneration: s.InputGeneration, Time: s.Time, DamageBase: s.DamageBase, Damage: s.Damage, DamageTrail: s.DamageTrail, Motion: s.Motion}
}

// BorrowSurfaceFrame is an adapter for synchronous encoders. It does not
// transfer ownership: don't Close the returned frame or retain it beyond
// the Snapshot. For asynchronous work, Retain the Snapshot first.
func (s Snapshot) BorrowSurfaceFrame() SurfaceFrame {
	return SurfaceFrame{Surface: s.Surface, Sequence: s.Sequence, Time: s.Time, DamageBase: s.DamageBase, Damage: s.Damage, DamageTrail: s.DamageTrail, Motion: s.Motion}
}

// TakeSurfaceFrame transfers the owned native lease into the legacy type.
// After this call Close on the Snapshot does not release the transferred lease.
func (s *Snapshot) TakeSurfaceFrame() SurfaceFrame {
	f := s.BorrowSurfaceFrame()
	s.Surface = nil
	return f
}
func (s Snapshot) DamageSince(seq uint64) ([]image.Rectangle, bool) {
	return s.PixelFrame().DamageSince(seq)
}
func (s Snapshot) Close() error { return s.Surface.Close() }
func (s Snapshot) Retain() (Snapshot, error) {
	if s.Surface != nil {
		v, e := s.Surface.Retain()
		if e != nil {
			return Snapshot{}, e
		}
		s.Surface = v
	}
	return s, nil
}
