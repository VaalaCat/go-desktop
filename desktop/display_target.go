package desktop

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sync"

	"github.com/VaalaCat/go-desktop/frame"
)

// DisplayTargetAdapter joins the existing display provider and its optional
// window target interface in one target inventory. A display authorization
// concerns an enumerated source slot, not a separate operating-system user
// session. Display sources retain ordinary global-input semantics. Clipboard,
// resize and display management remain outside the target grant.
type DisplayTargetAdapter struct {
	Provider
	mu       sync.Mutex
	displays map[string]displayTargetRecord
	serial   uint64
}
type displayTargetRecord struct {
	display Display
	target  Target
	stable  string
}

func WithDisplayTargets(p Provider) *DisplayTargetAdapter {
	return &DisplayTargetAdapter{Provider: p, displays: make(map[string]displayTargetRecord)}
}
func (a *DisplayTargetAdapter) Open(ctx context.Context, spec Spec) (Desktop, error) {
	if !spec.Target.Empty() {
		return OpenSelection(ctx, a, spec)
	}
	return a.Provider.Open(ctx, spec)
}
func (a *DisplayTargetAdapter) listDisplaysLocked(ctx context.Context) ([]Target, error) {
	if a.Provider == nil {
		return nil, ErrUnsupportedTarget
	}
	ds, e := a.Provider.ListDisplays(ctx)
	if e != nil {
		return nil, e
	}
	caps, e := a.Provider.Capabilities(ctx)
	if e != nil {
		return nil, e
	}
	next := make(map[string]displayTargetRecord, len(ds))
	var out []Target
	for _, d := range ds {
		if d.ID == "" || d.PixelSize.X <= 0 || d.PixelSize.Y <= 0 || d.Bounds.Empty() {
			continue
		}
		stable := ""
		if r, ok := a.Provider.(DisplayModeReopener); ok {
			id, identity, err := r.ResolveDisplay(ctx, d.ID, "")
			if err != nil || id != d.ID || identity == "" {
				continue
			}
			stable = identity
		}
		rec := a.displays[d.ID]
		// A mode or topology identity change expires the previous grant.
		// Use hardware identity where the platform implements it; otherwise
		// only promise the provider's enumerated display slot identity.
		if !rec.target.Ref.Valid() || rec.display != d || rec.stable != stable {
			var random [16]byte
			if _, e = rand.Read(random[:]); e != nil {
				return nil, e
			}
			a.serial++
			rec.target.Ref = TargetRef{Kind: TargetDisplay, ID: "display:" + hex.EncodeToString(random[:]), Generation: a.serial}
		}
		rec.display = d
		rec.stable = stable
		rec.target.Title = d.Name
		rec.target.Bounds = d.Bounds
		rec.target.PixelSize = d.PixelSize
		rec.target.GeometryRevision = 1
		rec.target.InputScope = InputScopeDesktop
		rec.target.Input = TargetInputCapabilities{Pointer: caps.Input, Keys: caps.Input, PhysicalKeys: caps.PhysicalKeys, Text: caps.TextInput}
		if rec.target.Input == (TargetInputCapabilities{}) {
			rec.target.InputScope = InputScopeNone
		}
		next[d.ID] = rec
		out = append(out, rec.target)
	}
	a.displays = next
	return out, nil
}
func (a *DisplayTargetAdapter) ListTargets(ctx context.Context) ([]Target, error) {
	a.mu.Lock()
	ds, e := a.listDisplaysLocked(ctx)
	a.mu.Unlock()
	// Portal consent-only backends cannot enumerate arbitrary display
	// references. Their ordinary explicit consent path remains available.
	if e != nil && !errors.Is(e, ErrDisplaySelectionRequired) {
		return nil, e
	}
	if p, ok := a.Provider.(TargetProvider); ok {
		ws, e := p.ListTargets(ctx)
		if e != nil {
			return nil, e
		}
		ds = append(ds, ws...)
	}
	return ds, nil
}
func (a *DisplayTargetAdapter) OpenTarget(ctx context.Context, ref TargetRef) (Desktop, error) {
	if !ref.Valid() {
		return nil, ErrTargetUnavailable
	}
	if ref.Kind == TargetWindow {
		if p, ok := a.Provider.(TargetProvider); ok {
			return p.OpenTarget(ctx, ref)
		}
		return nil, ErrUnsupportedTarget
	}
	if ref.Kind != TargetDisplay {
		return nil, ErrUnsupportedTarget
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, e := a.listDisplaysLocked(ctx); e != nil {
		return nil, e
	}
	var rec displayTargetRecord
	for _, r := range a.displays {
		if r.target.Ref == ref {
			rec = r
			break
		}
	}
	if !rec.target.Ref.Valid() {
		return nil, ErrTargetUnavailable
	}
	d, e := a.Provider.Open(ctx, Spec{DisplayID: rec.display.ID})
	if e != nil {
		return nil, e
	}
	if d == nil {
		return nil, ErrTargetUnavailable
	}
	if _, e = a.listDisplaysLocked(ctx); e != nil || a.displays[rec.display.ID].target.Ref != ref {
		_ = d.Close()
		return nil, ErrTargetUnavailable
	}
	return &displayBoundSource{d: d, meta: rec.target, owner: a, displayID: rec.display.ID}, nil
}

// ApplicationTargetSupport reports whether the wrapped platform has the
// optional application-directed route. A concrete adapter may implement the
// method only so it can forward to a capable underlying provider.
func (a *DisplayTargetAdapter) ApplicationTargetSupport() bool {
	_, ok := a.Provider.(ApplicationTargetProvider)
	return ok
}
func (a *DisplayTargetAdapter) OpenApplicationTarget(ctx context.Context, appRef, childRef TargetRef) (Desktop, error) {
	p, ok := a.Provider.(ApplicationTargetProvider)
	if !ok {
		return nil, ErrUnsupportedTarget
	}
	return p.OpenApplicationTarget(ctx, appRef, childRef)
}

// displayBoundSource is scoped to the selected display; it does not expose
// clipboard/resize/other displays. Metadata and mutation validate the
// selected topology. An adapter using the same provider owns the native
// display's own lifecycle; capture identity does not automatically follow
// an unrelated slot when a display is replaced.
type displayBoundSource struct {
	d         Desktop
	meta      Target
	owner     *DisplayTargetAdapter
	displayID string
}

func (d *displayBoundSource) CurrentTarget(ctx context.Context) (Target, error) {
	d.owner.mu.Lock()
	defer d.owner.mu.Unlock()
	if _, e := d.owner.listDisplaysLocked(ctx); e != nil {
		return Target{}, e
	}
	if d.owner.displays[d.displayID].target.Ref != d.meta.Ref {
		return Target{}, ErrTargetUnavailable
	}
	return d.meta, nil
}
func (d *displayBoundSource) Snapshot(ctx context.Context) (frame.Frame, <-chan struct{}, error) {
	f, ch, e := d.PixelSnapshot(ctx)
	if e != nil {
		return frame.Frame{}, ch, e
	}
	return f.Materialize(), ch, nil
}
func (d *displayBoundSource) PixelSnapshot(ctx context.Context) (frame.PixelFrame, <-chan struct{}, error) {
	f, ch, e := ReadPixels(ctx, d.d)
	if e == nil && (f.Buffer == nil || f.Buffer.Bounds().Size() != d.meta.PixelSize) {
		return frame.PixelFrame{}, nil, ErrTargetUnavailable
	}
	return f, ch, e
}
func (d *displayBoundSource) VisualSnapshot(ctx context.Context) (frame.PixelFrame, frame.SurfaceFrame, <-chan struct{}, error) {
	p, s, ch, e := ReadVisual(ctx, d.d)
	if e == nil && (p.Buffer == nil || p.Buffer.Bounds().Size() != d.meta.PixelSize) {
		s.Close()
		return frame.PixelFrame{}, frame.SurfaceFrame{}, nil, ErrTargetUnavailable
	}
	return p, s, ch, e
}
func (d *displayBoundSource) SnapshotSurface(ctx context.Context) (frame.SurfaceFrame, <-chan struct{}, error) {
	s, ok := d.d.(frame.SurfaceSource)
	if !ok {
		return frame.SurfaceFrame{}, nil, frame.ErrSurfaceUnavailable
	}
	f, ch, e := s.SnapshotSurface(ctx)
	if e == nil {
		if f.Surface == nil {
			return frame.SurfaceFrame{}, nil, frame.ErrSurfaceUnavailable
		}
		desc, err := f.Surface.Desc()
		if err != nil || desc.Size != d.meta.PixelSize {
			f.Close()
			return frame.SurfaceFrame{}, nil, ErrTargetUnavailable
		}
	}
	return f, ch, e
}
func (d *displayBoundSource) SnapshotFrame(ctx context.Context, m frame.SnapshotMode) (frame.Snapshot, <-chan struct{}, error) {
	f, ch, e := ReadSnapshot(ctx, d.d, m)
	if e == nil && f.Size != d.meta.PixelSize {
		f.Close()
		return frame.Snapshot{}, nil, ErrTargetUnavailable
	}
	return f, ch, e
}
func (d *displayBoundSource) SnapshotModesCoherent() bool {
	p, ok := d.d.(SnapshotSource)
	return ok && p.SnapshotModesCoherent()
}
func (d *displayBoundSource) Input(ctx context.Context, e Event) error {
	if e.Kind == Clipboard {
		return ErrTargetDenied
	}
	if _, err := d.CurrentTarget(ctx); err != nil {
		return err
	}
	p, ok := d.d.(InputSink)
	if !ok {
		return ErrUnsupportedInput
	}
	return p.Input(ctx, e)
}
func (d *displayBoundSource) KeyPhysical(ctx context.Context, k KeyUsage, down bool) error {
	if _, e := d.CurrentTarget(ctx); e != nil {
		return e
	}
	p, ok := d.d.(PhysicalKeySink)
	if !ok {
		return ErrUnsupportedInput
	}
	return p.KeyPhysical(ctx, k, down)
}
func (d *displayBoundSource) TypeText(ctx context.Context, text string) error {
	if _, e := d.CurrentTarget(ctx); e != nil {
		return e
	}
	p, ok := d.d.(TextSink)
	if !ok {
		return ErrUnsupportedInput
	}
	return p.TypeText(ctx, text)
}
func (d *displayBoundSource) ResetInput(ctx context.Context) error {
	p, ok := d.d.(InputResetter)
	if !ok {
		return nil
	}
	return p.ResetInput(ctx)
}
func (d *displayBoundSource) Close() error { return d.d.Close() }

var _ TargetProvider = (*DisplayTargetAdapter)(nil)
var _ TargetSource = (*displayBoundSource)(nil)

func (a *DisplayTargetAdapter) CloseTargets() error {
	a.mu.Lock()
	clear(a.displays)
	a.mu.Unlock()
	if p, ok := a.Provider.(TargetInventoryCloser); ok {
		return p.CloseTargets()
	}
	return nil
}

func (d *displayBoundSource) ScrollCapabilities() ScrollUnit {
	return ScrollCapabilities(d.d)
}
