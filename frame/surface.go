package frame

import (
	"context"
	"errors"
	"fmt"
	"image"
	"sync"
	"time"
)

// SurfaceKind names the native API a renderer or encoder must interoperate
// with. Native handles are local-process resources, never wire identifiers.
type SurfaceKind string

const (
	SurfaceCVPixelBuffer SurfaceKind = "cvpixelbuffer"
	SurfaceD3D11Texture  SurfaceKind = "d3d11-texture"
	SurfaceDMABuf        SurfaceKind = "dmabuf"
	SurfaceWebVideoFrame SurfaceKind = "web-video-frame"
)

type SurfaceFormat string

const (
	SurfaceBGRA SurfaceFormat = "bgra8"
	SurfaceNV12 SurfaceFormat = "nv12"
	// SurfaceOpaque leaves format discovery to the named native API.
	SurfaceOpaque SurfaceFormat = "opaque"
)

type SurfaceDesc struct {
	Kind   SurfaceKind
	Format SurfaceFormat
	Size   image.Point
	// Device identifies the producer's adapter/context when meaningful.
	// Consumers must not assume resources from different devices interoperate.
	Device string
}

func (d SurfaceDesc) Validate() error {
	switch d.Kind {
	case SurfaceCVPixelBuffer, SurfaceD3D11Texture, SurfaceDMABuf, SurfaceWebVideoFrame:
	default:
		return fmt.Errorf("frame: unknown native surface kind %q", d.Kind)
	}
	switch d.Format {
	case SurfaceBGRA, SurfaceNV12, SurfaceOpaque:
	default:
		return fmt.Errorf("frame: unknown native surface format %q", d.Format)
	}
	if d.Size.X <= 0 || d.Size.Y <= 0 || d.Size.X > 65535 || d.Size.Y > 65535 || int64(d.Size.X)*int64(d.Size.Y) > DefaultMaxPixels {
		return fmt.Errorf("frame: invalid native surface size %v", d.Size)
	}
	return nil
}

var (
	ErrSurfaceReleased    = errors.New("frame: native surface released")
	ErrSurfaceUnavailable = errors.New("frame: native surface unavailable")
)

// Surface owns one reference to a native immutable buffer. Retain returns a
// distinct reference; Close releases this one. Never copy Surface by value.
// The native resource is released exactly once, after the final lease closes.
// Neither the handle nor the native API is available to protocol codecs unless
// explicitly imported by an adapter. No implicit CPU readback is performed.
type Surface struct {
	mu    sync.Mutex
	state *surfaceState
}
type surfaceState struct {
	mu      sync.Mutex
	refs    int
	desc    SurfaceDesc
	handle  any
	wait    func(context.Context) error
	release func()
}

// NewSurface takes ownership only on success. handle must be an already
// retained native object. wait, if non-nil, waits for producer work/fence
// visibility and must be safe for concurrent calls. release must be safe on
// the calling thread; dispatch to the producer thread inside release if needed.
// A consumer scheduling asynchronous GPU work must keep a lease alive through
// completion of its own GPU fence, not merely until submission returns.
func NewSurface(desc SurfaceDesc, handle any, wait func(context.Context) error, release func()) (*Surface, error) {
	if err := desc.Validate(); err != nil {
		return nil, err
	}
	if handle == nil || release == nil {
		return nil, errors.New("frame: missing native handle or release callback")
	}
	return &Surface{state: &surfaceState{refs: 1, desc: desc, handle: handle, wait: wait, release: release}}, nil
}

func (s *Surface) Retain() (*Surface, error) {
	if s == nil {
		return nil, ErrSurfaceReleased
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.state
	if st == nil {
		return nil, ErrSurfaceReleased
	}
	st.mu.Lock()
	st.refs++
	st.mu.Unlock()
	return &Surface{state: st}, nil
}

func (s *Surface) Desc() (SurfaceDesc, error) {
	if s == nil {
		return SurfaceDesc{}, ErrSurfaceReleased
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state == nil {
		return SurfaceDesc{}, ErrSurfaceReleased
	}
	return s.state.desc, nil
}

// Use waits for producer completion, then lends the handle for fn. The
// reference remains alive during fn even if the caller concurrently closes s.
// The handle must not escape fn unless another reference is retained through
// its last use and all asynchronously submitted GPU work has completed.
func (s *Surface) Use(ctx context.Context, fn func(SurfaceDesc, any) error) error {
	if fn == nil {
		return errors.New("frame: missing native surface consumer")
	}
	lease, err := s.Retain()
	if err != nil {
		return err
	}
	defer lease.Close()
	if err := ctx.Err(); err != nil {
		return err
	}
	st := lease.state
	if st.wait != nil {
		if err := st.wait(ctx); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return fn(st.desc, st.handle)
}

func (s *Surface) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	st := s.state
	s.state = nil
	s.mu.Unlock()
	if st == nil {
		return nil
	}
	st.mu.Lock()
	st.refs--
	final := st.refs == 0
	st.mu.Unlock()
	if final {
		st.release()
	}
	return nil
}

// SurfaceFrame is independent of CPU Frame. Its receiver owns exactly one
// Surface lease and must close it, including on any aborted encode/render.
type SurfaceFrame struct {
	Surface  *Surface
	Sequence uint64
	Time     time.Time
	// Optional same-source native dirty metadata. Nil means unknown, not
	// unchanged; moves are represented by conservative final destinations.
	DamageBase  uint64
	Damage      []image.Rectangle
	DamageTrail []DamageSpan
	Motion      MotionHints
}

// DamageSince is conservative across skipped native snapshots and never
// assumes a baseline merely because the surface dimensions match.
func (f SurfaceFrame) DamageSince(after uint64) ([]image.Rectangle, bool) {
	return (PixelFrame{Sequence: f.Sequence, DamageBase: f.DamageBase, Damage: f.Damage, DamageTrail: f.DamageTrail}).DamageSince(after)
}
func (f SurfaceFrame) Close() error { return f.Surface.Close() }

// SurfaceSource is an optional native-source interface. Each successful
// SnapshotSurface call returns an independently retained lease, along with a
// notification channel closing when it becomes stale or the source closes.
// It does not perform readback and is separate from Source.Snapshot.
type SurfaceSource interface {
	SnapshotSurface(context.Context) (SurfaceFrame, <-chan struct{}, error)
}

// SurfaceStore is a bounded latest-native-frame mailbox. Publish retains one
// lease independently of the publisher. Replacing a frame only releases the
// mailbox's reference; existing consumers remain valid.
type SurfaceStore struct {
	mu     sync.Mutex
	latest SurfaceFrame
	fresh  chan struct{}
	closed bool
}

func (s *SurfaceStore) Publish(f SurfaceFrame) error {
	lease, err := f.Surface.Retain()
	if err != nil {
		return err
	}
	f.Surface = lease
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		f.Close()
		return ErrSurfaceUnavailable
	}
	old := s.latest
	if old.Surface != nil && f.Sequence <= old.Sequence {
		s.mu.Unlock()
		f.Close()
		return errors.New("frame: native surface sequence did not advance")
	}
	// The mailbox owns the bounded native damage history. A producer may
	// supply only its immediate transition; geometry or an unknown transition
	// breaks the trail. Copy metadata before retaining it.
	size, err := lease.Desc()
	if err != nil {
		s.mu.Unlock()
		f.Close()
		return err
	}
	known := old.Surface != nil && f.Damage != nil && f.DamageBase == old.Sequence && len(f.Damage) <= maxDamageRects
	if known {
		prior, e := old.Surface.Desc()
		known = e == nil && prior.Size == size.Size && prior.Kind == size.Kind && prior.Format == size.Format && prior.Device == size.Device
	}
	if known {
		bounds := image.Rectangle{Max: size.Size}
		for _, r := range f.Damage {
			if r.Empty() || !r.In(bounds) {
				known = false
				break
			}
		}
	}
	if known {
		f.Damage = append([]image.Rectangle{}, f.Damage...)
		f.DamageTrail = ExtendDamageTrail(old.DamageTrail, f.DamageBase, f.Sequence, f.Damage)
		f.Motion = NewMotionHints(old.Sequence, f.Motion.Since(old.Sequence))
	} else {
		f.DamageBase = 0
		f.Damage = nil
		f.DamageTrail = nil
		f.Motion = MotionHints{}
	}
	s.latest = f
	if s.fresh != nil {
		close(s.fresh)
	}
	s.fresh = make(chan struct{})
	s.mu.Unlock()
	return old.Close()
}

func (s *SurfaceStore) SnapshotSurface(ctx context.Context) (SurfaceFrame, <-chan struct{}, error) {
	if err := ctx.Err(); err != nil {
		return SurfaceFrame{}, nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return SurfaceFrame{}, nil, ErrSurfaceUnavailable
	}
	if s.fresh == nil {
		s.fresh = make(chan struct{})
	}
	if s.latest.Surface == nil {
		return SurfaceFrame{}, s.fresh, ErrSurfaceUnavailable
	}
	f := s.latest
	var err error
	f.Surface, err = f.Surface.Retain()
	return f, s.fresh, err
}

func (s *SurfaceStore) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	old := s.latest
	s.latest = SurfaceFrame{}
	if s.fresh != nil {
		close(s.fresh)
	}
	s.mu.Unlock()
	return old.Close()
}
