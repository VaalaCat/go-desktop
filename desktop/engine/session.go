// Package engine owns a long-lived native desktop independently of any wire
// protocol. A surface can serve a panel and an Agent simultaneously, while
// only one attached view owns input at a time. Views never close the engine.
package engine

import (
	"context"
	"errors"
	"image"
	"sync"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

var ErrClosed = errors.New("desktop engine: closed")
var ErrControlBusy = desktop.ErrControlBusy

type sequenceState struct {
	generation, sequence, raw uint64
}

func (s *sequenceState) mapSequence(generation, raw uint64) uint64 {
	if s.generation != generation || s.raw != raw {
		s.sequence++
		s.generation, s.raw = generation, raw
	}
	return s.sequence
}

type Session struct {
	provider                            desktop.Provider
	mu                                  sync.RWMutex
	switchMu                            sync.Mutex
	snapshotMu                          sync.Mutex
	viewportCache                       viewportCache
	clipboardMu, cursorMu, surfaceMu    sync.Mutex
	clipboardSeq, cursorSeq, surfaceSeq sequenceState
	surfaceDamageBase                   uint64
	surfaceDamage                       []image.Rectangle
	surfaceDamageTrail                  []frame.DamageSpan
	// Independent unified Snapshot sequence domain. Legacy API IDs are
	// unchanged; opting into SnapshotFrame permits mode-aware remapping.
	snapIdentity   sequenceState
	snapDomain     uint8
	snapDamageBase uint64
	snapDamage     []image.Rectangle
	snapTrail      []frame.DamageSpan
	snapMotion     frame.MotionHints
	snapLastZero   *frame.Buffer

	control              sync.Mutex
	source               desktop.Desktop
	spec                 desktop.Spec
	displayIdentity      string
	transition           chan struct{}
	sourceErr            error
	modeReopenGeneration uint64
	generation           uint64
	sequence             uint64
	rawSequence          uint64
	lastGeneration       uint64
	last                 frame.PixelFrame
	closed               bool
}

func Open(ctx context.Context, p desktop.Provider, spec desktop.Spec) (*Session, error) {
	if p == nil {
		return nil, errors.New("desktop engine: nil provider")
	}
	spec, identity := resolveCaptureSpec(ctx, p, spec)
	d, e := desktop.OpenSelection(ctx, p, spec)
	if e != nil {
		return nil, e
	}
	if d == nil {
		return nil, errors.New("desktop engine: nil desktop")
	}
	return newSession(p, d, spec, identity), nil
}

func newSession(p desktop.Provider, d desktop.Desktop, spec desktop.Spec, identity string) *Session {
	return &Session{provider: p, source: d, spec: spec, displayIdentity: identity, generation: 1}
}

// Snapshot returns the existing immutable source frame, materialized only when
// a consumer needs a contiguous CPU framebuffer. The fast path uses row views.
func (s *Session) Snapshot(ctx context.Context) (frame.Frame, <-chan struct{}, error) {
	f, ch, e := s.PixelSnapshot(ctx)
	if e != nil {
		return frame.Frame{}, nil, e
	}
	return f.Materialize(), ch, nil
}

// PixelSnapshot is the shared sequence authority for both row views and
// contiguous snapshots. Neither pending RFB requests nor a native lifecycle
// watcher has to materialize unchanged or partly updated full frames.
func (s *Session) PixelSnapshot(ctx context.Context) (frame.PixelFrame, <-chan struct{}, error) {
	f, lease, ch, err := s.readSnapshot(ctx, false)
	lease.Close()
	return f, ch, err
}
func (s *Session) VisualSnapshot(ctx context.Context) (frame.PixelFrame, frame.SurfaceFrame, <-chan struct{}, error) {
	return s.readSnapshot(ctx, true)
}
func (s *Session) readSnapshot(ctx context.Context, paired bool) (frame.PixelFrame, frame.SurfaceFrame, <-chan struct{}, error) {
	s.snapshotMu.Lock()
	defer s.snapshotMu.Unlock()
	for {
		if e := ctx.Err(); e != nil {
			return frame.PixelFrame{}, frame.SurfaceFrame{}, nil, e
		}
		d, g, err := s.awaitSource(ctx)
		if err != nil {
			return frame.PixelFrame{}, frame.SurfaceFrame{}, nil, err
		}
		var f frame.PixelFrame
		var sf frame.SurfaceFrame
		var ch <-chan struct{}
		var e error
		if paired {
			f, sf, ch, e = desktop.ReadVisual(ctx, d)
		} else {
			f, ch, e = desktop.ReadPixels(ctx, d)
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			sf.Close()
			return frame.PixelFrame{}, frame.SurfaceFrame{}, nil, ErrClosed
		}
		if g != s.generation || s.transition != nil {
			s.mu.Unlock()
			sf.Close()
			continue
		}
		if e != nil {
			s.mu.Unlock()
			sf.Close()
			return frame.PixelFrame{}, frame.SurfaceFrame{}, nil, e
		}
		if f.Buffer == nil {
			s.mu.Unlock()
			sf.Close()
			return frame.PixelFrame{}, frame.SurfaceFrame{}, nil, errors.New("desktop engine: nil pixel source")
		}
		if e = f.Buffer.Validate(0); e != nil {
			s.mu.Unlock()
			sf.Close()
			return frame.PixelFrame{}, frame.SurfaceFrame{}, nil, e
		}
		f.Generation = g
		// A sequence identifies the visual snapshot. Preserve legacy sequence-zero
		// providers by identifying the actual immutable flat Buffer when possible.
		same := s.lastGeneration == g && s.rawSequence == f.Sequence
		if same && f.Sequence == 0 {
			old, oldOK := s.last.Buffer.(*frame.Buffer)
			next, nextOK := f.Buffer.(*frame.Buffer)
			same = oldOK && nextOK && old == next
		}
		if same {
			last := s.last
			s.mu.Unlock()
			if sf.Surface != nil {
				sf.Sequence = last.Sequence
				sf.DamageBase, sf.Damage, sf.DamageTrail, sf.Motion = last.DamageBase, last.Damage, last.DamageTrail, last.Motion
			}
			return last, sf, ch, nil
		}
		s.sequence++
		// Merge a bounded source trail across captures the engine itself
		// may have skipped, then remap to the one engine-sequence authority.
		// A source switch or size change must never reuse old damage metadata.
		hints, known := f.DamageSince(s.rawSequence)
		if s.lastGeneration == g && s.last.Buffer != nil && s.last.Buffer.Bounds() == f.Buffer.Bounds() && known {
			f.DamageBase = s.sequence - 1
			f.Damage = hints
			f.DamageTrail = frame.ExtendDamageTrail(s.last.DamageTrail, f.DamageBase, s.sequence, hints)
		} else {
			f.Damage = nil
			f.DamageBase = 0
			f.DamageTrail = nil
		}
		if s.lastGeneration == g {
			f.Motion = frame.NewMotionHints(s.sequence-1, f.Motion.Since(s.rawSequence))
		} else {
			f.Motion = frame.MotionHints{}
		}
		s.rawSequence = f.Sequence
		f.Sequence = s.sequence
		s.last = f
		s.lastGeneration = g
		s.mu.Unlock()
		if sf.Surface != nil {
			sf.Sequence = f.Sequence
			sf.DamageBase, sf.Damage, sf.DamageTrail, sf.Motion = f.DamageBase, f.Damage, f.DamageTrail, f.Motion
		}
		return f, sf, ch, nil
	}
}
func (s *Session) ListDisplays(ctx context.Context) ([]desktop.Display, error) {
	return s.provider.ListDisplays(ctx)
}
func (s *Session) Capabilities(ctx context.Context) (desktop.Capabilities, error) {
	s.mu.RLock()
	d, selected, closed := s.source, s.spec.Target, s.closed
	s.mu.RUnlock()
	if closed {
		return desktop.Capabilities{}, ErrClosed
	}
	if selected.Valid() {
		t, ok := d.(desktop.TargetSource)
		if !ok {
			return desktop.Capabilities{}, desktop.ErrTargetUnavailable
		}
		meta, e := t.CurrentTarget(ctx)
		if e != nil {
			return desktop.Capabilities{}, e
		}
		if meta.Ref != selected {
			return desktop.Capabilities{}, desktop.ErrTargetUnavailable
		}
		return desktop.Capabilities{Capture: true, Input: meta.Input.Pointer || meta.Input.Keys, PhysicalKeys: meta.Input.PhysicalKeys, TextInput: meta.Input.Text}, nil
	}
	return s.provider.Capabilities(ctx)
}

// Generation identifies the current provider source; it changes even when
// switching succeeds but cleanup of the previous desktop returns an error.
func (s *Session) Generation() uint64 { s.mu.RLock(); defer s.mu.RUnlock(); return s.generation }

// Switch is make-before-break: failed provider.Open preserves the old source.
// Providers that cannot open two private virtual monitors may reject a switch;
// do not tear down a working screen implicitly. Source.Close wakes its readers.
func (s *Session) Switch(ctx context.Context, spec desktop.Spec) error {
	s.switchMu.Lock()
	defer s.switchMu.Unlock()
	s.mu.RLock()
	closed := s.closed
	s.mu.RUnlock()
	if closed {
		return ErrClosed
	}
	spec, identity := resolveCaptureSpec(ctx, s.provider, spec)
	next, e := desktop.OpenSelection(ctx, s.provider, spec)
	if e != nil {
		return e
	}
	if next == nil {
		return errors.New("desktop engine: nil replacement source")
	}
	s.mu.Lock()
	old := s.source
	s.source = next
	s.spec = spec
	s.displayIdentity = identity
	s.sourceErr = nil
	s.generation++
	s.mu.Unlock()
	if old != nil {
		if err := old.Close(); err != nil {
			return errors.Join(errors.New("desktop engine: switched, but prior desktop close failed"), err)
		}
	}
	return nil
}
func (s *Session) Close() error {
	s.switchMu.Lock()
	defer s.switchMu.Unlock()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	d := s.source
	s.source = nil
	s.last = frame.PixelFrame{}
	s.snapLastZero = nil
	s.snapTrail = nil
	s.snapDamage = nil
	s.mu.Unlock()
	s.viewportCache.clear()
	if d != nil {
		return d.Close()
	}
	return nil
}

// Attach makes a view of the existing source. A writable view must acquire
// the single control token before it can inject; its Close releases only
// the view/control token, never the shared capture source.
func (s *Session) Attach(allowInput bool) desktop.Desktop {
	v := &view{s: s}
	if !allowInput {
		return v
	}
	return &controlledView{view: v, held: make(map[uint32]bool), physicalHeld: make(map[desktop.KeyUsage]bool)}
}

type view struct {
	s        *Session
	mu       sync.Mutex
	closed   bool
	observed uint64
}

func (v *view) observe(g uint64) {
	v.mu.Lock()
	if g > v.observed {
		v.observed = g
	}
	v.mu.Unlock()
}
func (v *view) Snapshot(ctx context.Context) (frame.Frame, <-chan struct{}, error) {
	f, ch, e := v.PixelSnapshot(ctx)
	if e != nil {
		return frame.Frame{}, nil, e
	}
	return f.Materialize(), ch, nil
}
func (v *view) PixelSnapshot(ctx context.Context) (frame.PixelFrame, <-chan struct{}, error) {
	v.mu.Lock()
	closed := v.closed
	v.mu.Unlock()
	if closed {
		return frame.PixelFrame{}, nil, ErrClosed
	}
	f, ch, e := v.s.PixelSnapshot(ctx)
	if e == nil {
		v.observe(f.Generation)
	}
	return f, ch, e
}
func (v *view) Close() error { v.mu.Lock(); v.closed = true; v.mu.Unlock(); return nil }

type controlledView struct {
	*view
	inputMu      sync.Mutex
	owner        bool
	held         map[uint32]bool
	physicalHeld map[desktop.KeyUsage]bool
	buttons      uint8
	pos          image.Point
	generation   uint64
}

// control serializes input operations and holds the shared engine token.
// Acquiring the token and invoking an optional capability are one action;
// an unsupported first event cannot monopolize the engine.
func (v *controlledView) control(ctx context.Context, run func(desktop.Desktop) error) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	v.inputMu.Lock()
	defer v.inputMu.Unlock()
	v.view.mu.Lock()
	closed := v.view.closed
	v.view.mu.Unlock()
	if closed {
		return ErrClosed
	}
	v.s.mu.RLock()
	defer v.s.mu.RUnlock()
	if v.s.closed {
		return ErrClosed
	}
	if v.s.transition != nil {
		return ErrControlBusy
	}
	d := v.s.source
	if d == nil {
		return desktop.ErrUnsupportedInput
	}
	if v.generation != v.s.generation {
		clear(v.held)
		clear(v.physicalHeld)
		v.buttons = 0
		v.generation = v.s.generation
	}
	acquired := false
	if !v.owner {
		if !v.s.control.TryLock() {
			return ErrControlBusy
		}
		v.owner = true
		acquired = true
	}
	e := run(d)
	if e != nil && acquired {
		if r, ok := d.(desktop.InputResetter); ok {
			c, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
			e = errors.Join(e, r.ResetInput(c))
			cancel()
		}
		v.owner = false
		v.s.control.Unlock()
	}
	return e
}
func (v *controlledView) inputObserved() bool {
	v.view.mu.Lock()
	seen := v.view.observed
	v.view.mu.Unlock()
	return v.s.modeReopenGeneration == 0 || seen == v.s.generation
}
func (v *controlledView) Input(ctx context.Context, e desktop.Event) error {
	return v.inputMapped(ctx, e, nil)
}

// mapEvent runs under the engine's current-source lock, before injection.
func (v *controlledView) inputMapped(ctx context.Context, e desktop.Event, mapEvent func(desktop.Event) (desktop.Event, error)) error {
	if e.Kind == desktop.Scroll {
		if err := e.ValidateScroll(); err != nil {
			return err
		}
	}
	return v.control(ctx, func(d desktop.Desktop) error {
		if mapEvent != nil {
			mapped, err := mapEvent(e)
			if err != nil {
				return err
			}
			e = mapped
		}
		if v.s.spec.Target.Valid() && e.Kind == desktop.Clipboard {
			return desktop.ErrUnsupportedClipboard
		}
		if (e.Kind == desktop.Key || e.Kind == desktop.Pointer || e.Kind == desktop.Scroll) && !v.inputObserved() {
			return desktop.ErrUnsupportedInput
		}
		sink, ok := d.(desktop.InputSink)
		if !ok {
			return desktop.ErrUnsupportedInput
		}
		if (e.Kind == desktop.Pointer || e.Kind == desktop.Scroll) && v.s.lastGeneration == v.s.generation && v.s.last.Buffer != nil && !e.Position.In(v.s.last.Buffer.Bounds()) {
			return desktop.ErrUnsupportedInput
		}
		if e.Kind == desktop.Scroll {
			if err := e.ValidateScroll(); err != nil {
				return err
			}
			if !desktop.ScrollCapabilities(d).Has(e.ScrollUnit) {
				return desktop.ErrUnsupportedInput
			}
		}
		if err := sink.Input(ctx, e); err != nil {
			return err
		}
		switch e.Kind {
		case desktop.Key:
			if e.Down {
				v.held[e.Keysym] = true
			} else {
				delete(v.held, e.Keysym)
			}
		case desktop.Scroll:
			if e.ScrollX != 0 || e.ScrollY != 0 {
				v.pos = e.Position
			}
		case desktop.Pointer:
			v.buttons = e.Buttons
			v.pos = e.Position
		}
		return nil
	})
}
func (v *controlledView) ResetInput(ctx context.Context) error {
	v.inputMu.Lock()
	defer v.inputMu.Unlock()
	return v.release(ctx)
}
func (v *controlledView) release(ctx context.Context) error {
	if !v.owner {
		return nil
	}
	defer func() { v.owner = false; clear(v.held); clear(v.physicalHeld); v.buttons = 0; v.s.control.Unlock() }()
	v.s.mu.RLock()
	defer v.s.mu.RUnlock()
	if v.s.closed || v.s.transition != nil || v.s.source == nil || v.generation != v.s.generation {
		return nil
	}
	var err error
	d := v.s.source
	if sink, ok := d.(desktop.InputSink); ok {
		for k := range v.held {
			err = errors.Join(err, sink.Input(ctx, desktop.Event{Kind: desktop.Key, Keysym: k, Down: false}))
		}
		if v.buttons != 0 {
			err = errors.Join(err, sink.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: v.pos}))
		}
	}
	if p, ok := d.(desktop.PhysicalKeySink); ok {
		for u := range v.physicalHeld {
			err = errors.Join(err, p.KeyPhysical(ctx, u, false))
		}
	}
	if reset, ok := d.(desktop.InputResetter); ok {
		err = errors.Join(err, reset.ResetInput(ctx))
	}
	return err
}
func (v *controlledView) Close() error {
	v.inputMu.Lock()
	defer v.inputMu.Unlock()
	_ = v.view.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	return v.release(ctx)
}

// Backend reports a concrete capture implementation when the provider exposes
// it (for example, Windows DXGI vs GDI). Otherwise it is deliberately unknown.
func (s *Session) Backend() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if p, ok := s.source.(interface{ Backend() string }); ok {
		return p.Backend()
	}
	return ""
}

// Native-only extensions are feature-probed with Capabilities. They are never
// encoded as synthetic RFB message types or implemented via clipboard paste.
func (v *controlledView) KeyPhysical(ctx context.Context, u desktop.KeyUsage, down bool) error {
	return v.control(ctx, func(d desktop.Desktop) error {
		if !v.inputObserved() {
			return desktop.ErrUnsupportedInput
		}
		sink, ok := d.(desktop.PhysicalKeySink)
		if !ok {
			return desktop.ErrUnsupportedInput
		}
		if e := sink.KeyPhysical(ctx, u, down); e != nil {
			return e
		}
		if down {
			v.physicalHeld[u] = true
		} else {
			delete(v.physicalHeld, u)
		}
		return nil
	})
}
func (v *controlledView) TypeText(ctx context.Context, text string) error {
	return v.control(ctx, func(d desktop.Desktop) error {
		if !v.inputObserved() {
			return desktop.ErrUnsupportedInput
		}
		sink, ok := d.(desktop.TextSink)
		if !ok {
			return desktop.ErrUnsupportedInput
		}
		return sink.TypeText(ctx, text)
	})
}

func (v *view) VisualSnapshot(ctx context.Context) (frame.PixelFrame, frame.SurfaceFrame, <-chan struct{}, error) {
	v.mu.Lock()
	closed := v.closed
	v.mu.Unlock()
	if closed {
		return frame.PixelFrame{}, frame.SurfaceFrame{}, nil, ErrClosed
	}
	f, sf, ch, e := v.s.VisualSnapshot(ctx)
	if e == nil {
		v.observe(f.Generation)
	}
	return f, sf, ch, e
}

func (v *controlledView) ScrollCapabilities() desktop.ScrollUnit {
	v.s.mu.RLock()
	defer v.s.mu.RUnlock()
	if v.s.closed || v.s.transition != nil {
		return 0
	}
	return desktop.ScrollCapabilities(v.s.source)
}
