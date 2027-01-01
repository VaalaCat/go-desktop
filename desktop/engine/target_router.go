package engine

import (
	"context"
	"errors"
	"sync"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

// TargetGrant is a host's authorization for a display, window or exact
// application group and optional input. It grants no implicit native shared
// clipboard, display management, file transfers or accessibility rights.
type TargetGrant struct {
	Target     desktop.TargetRef
	AllowInput bool
}

// TargetResolver is called only with the authenticated identity provided by
// the caller (not a self-asserted wire username). requested may be empty,
// meaning the resolver selects that identity's default target/group. An
// explicit request must match that exact incarnation or be a member of the
// exact granted application group; no fallback.
type TargetResolver func(ctx context.Context, authenticatedIdentity string, requested desktop.TargetRef) (TargetGrant, error)

type TargetRouter struct {
	provider desktop.Provider
	resolve  TargetResolver
	mu       sync.Mutex
	leases   map[desktop.TargetRef]struct{}
}

func NewTargetRouter(provider desktop.Provider, resolve TargetResolver) (*TargetRouter, error) {
	if provider == nil || resolve == nil {
		return nil, desktop.ErrTargetDenied
	}
	if _, ok := provider.(desktop.TargetProvider); !ok {
		return nil, desktop.ErrUnsupportedTarget
	}
	return &TargetRouter{provider: provider, resolve: resolve, leases: make(map[desktop.TargetRef]struct{})}, nil
}

func (r *TargetRouter) authorize(ctx context.Context, identity string, requested desktop.TargetRef) (TargetGrant, desktop.TargetRef, []desktop.Target, error) {
	zero := desktop.TargetRef{}
	if identity == "" || !requested.Empty() && !requested.Valid() {
		return TargetGrant{}, zero, nil, desktop.ErrTargetDenied
	}
	if err := ctx.Err(); err != nil {
		return TargetGrant{}, zero, nil, err
	}
	g, err := r.resolve(ctx, identity, requested)
	if err != nil || !g.Target.Valid() {
		return TargetGrant{}, zero, nil, desktop.ErrTargetDenied
	}
	if g.Target.Kind != desktop.TargetApp {
		if !requested.Empty() && requested != g.Target {
			return TargetGrant{}, zero, nil, desktop.ErrTargetDenied
		}
		return g, zero, nil, nil
	}
	p := r.provider.(desktop.TargetProvider)
	all, e := p.ListTargets(ctx)
	if e != nil {
		return TargetGrant{}, zero, nil, e
	}
	for _, a := range desktop.GroupApplications(all) {
		if a.Ref != g.Target {
			continue
		}
		if requested.Empty() || requested == g.Target {
			return g, a.Ref, a.Windows, nil
		}
		for _, w := range a.Windows {
			if w.Ref == requested {
				g.Target = w.Ref
				return g, a.Ref, a.Windows, nil
			}
		}
		return TargetGrant{}, zero, nil, desktop.ErrTargetDenied
	}
	return TargetGrant{}, zero, nil, desktop.ErrTargetUnavailable
}

// TargetsAuthenticated returns only an identity's explicitly granted target
// or observed app group children. The caller must authenticate first. Never
// expose inventory from an unrelated app or authorize a newly created child.
func (r *TargetRouter) TargetsAuthenticated(ctx context.Context, identity string) ([]desktop.Target, error) {
	g, _, windows, e := r.authorize(ctx, identity, desktop.TargetRef{})
	if e != nil {
		return nil, e
	}
	if g.Target.Kind != desktop.TargetApp {
		all, e := r.provider.(desktop.TargetProvider).ListTargets(ctx)
		if e != nil {
			return nil, e
		}
		for _, t := range all {
			if t.Ref == g.Target {
				windows = []desktop.Target{t}
				break
			}
		}
	}
	if len(windows) == 0 {
		return nil, desktop.ErrTargetUnavailable
	}
	for i := range windows {
		windows[i].Parent = desktop.TargetRef{}
		if !g.AllowInput {
			windows[i].Input = desktop.TargetInputCapabilities{}
			windows[i].InputScope = desktop.InputScopeNone
		}
	}
	return windows, nil
}

// OpenAuthenticated selects and binds a source only after host-side
// authentication. One writable connection per window incarnation is allowed;
// independent windows have independent leases. Readers share no controller.
// Caller owns the binding and must close it, even if the transport fails.
func (r *TargetRouter) OpenAuthenticated(ctx context.Context, identity string, requested desktop.TargetRef) (*BoundTarget, error) {
	g, application, members, err := r.authorize(ctx, identity, requested)
	if err != nil {
		return nil, err
	}
	if g.Target.Kind == desktop.TargetApp {
		return nil, desktop.ErrTargetSelectionRequired
	}
	// A physical desktop has one global keyboard/mouse regardless of its
	// monitors. A process-input route reserves every granted member.
	var nativeApp desktop.ApplicationTargetProvider
	if application.Valid() && g.AllowInput {
		nativeApp, _ = r.provider.(desktop.ApplicationTargetProvider)
		if probe, ok := r.provider.(interface{ ApplicationTargetSupport() bool }); ok && !probe.ApplicationTargetSupport() {
			nativeApp = nil
		}
	}
	keys := []desktop.TargetRef{g.Target}
	if g.Target.Kind == desktop.TargetDisplay {
		keys = []desktop.TargetRef{{Kind: desktop.TargetDisplay, ID: "global-desktop-input", Generation: 1}}
	}
	if nativeApp != nil {
		keys = []desktop.TargetRef{application}
		for _, member := range members {
			keys = append(keys, member.Ref)
		}
	}
	if g.AllowInput {
		r.mu.Lock()
		for _, key := range keys {
			if _, taken := r.leases[key]; taken {
				r.mu.Unlock()
				return nil, desktop.ErrControlBusy
			}
		}
		for _, key := range keys {
			r.leases[key] = struct{}{}
		}
		r.mu.Unlock()
	}
	release := func() {
		if !g.AllowInput {
			return
		}
		r.mu.Lock()
		for _, key := range keys {
			delete(r.leases, key)
		}
		r.mu.Unlock()
	}
	var s *Session
	if nativeApp == nil {
		s, err = Open(ctx, r.provider, desktop.Spec{Target: g.Target})
	} else {
		var d desktop.Desktop
		d, err = nativeApp.OpenApplicationTarget(ctx, application, g.Target)
		if err == nil {
			meta, ok := d.(desktop.TargetSource)
			if !ok {
				err = desktop.ErrTargetUnavailable
			} else {
				t, e := meta.CurrentTarget(ctx)
				if e != nil || t.Ref != g.Target || t.InputScope != desktop.InputScopeApplication {
					err = errors.Join(desktop.ErrTargetDenied, e)
				}
			}
			if err == nil {
				s = newSession(r.provider, d, desktop.Spec{Target: g.Target}, "")
			}
		}
		if err != nil && d != nil {
			_ = d.Close()
		}
	}
	if err != nil {
		release()
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		_ = s.Close()
		release()
		return nil, err
	}
	meta, err := s.CurrentTarget(ctx)
	if err != nil {
		_ = s.Close()
		release()
		return nil, err
	}
	b := &BoundTarget{s: s, view: s.Attach(g.AllowInput), grant: g, release: release, routes: meta.Input}
	return b, nil
}

// BoundTarget is a restricted source for an authenticated connection.
// It never exposes Session.Switch, display inventory, desktop resize,
// clipboard or accessibility endpoints. Optional target-scope extensions must
// be separately authorized by the host. Input remains window-directed.
type BoundTarget struct {
	s        *Session
	view     desktop.Desktop
	grant    TargetGrant
	routes   desktop.TargetInputCapabilities
	release  func()
	once     sync.Once
	closeErr error
}

func (b *BoundTarget) CurrentTarget(ctx context.Context) (desktop.Target, error) {
	t, e := b.s.CurrentTarget(ctx)
	t.Parent = desktop.TargetRef{} // related windows were not granted
	if !b.grant.AllowInput {
		t.Input = desktop.TargetInputCapabilities{}
		t.InputScope = desktop.InputScopeNone
	}
	return t, e
}
func (b *BoundTarget) AllowInput() bool { return b.grant.AllowInput }
func (b *BoundTarget) Snapshot(ctx context.Context) (frame.Frame, <-chan struct{}, error) {
	return b.view.Snapshot(ctx)
}
func (b *BoundTarget) PixelSnapshot(ctx context.Context) (frame.PixelFrame, <-chan struct{}, error) {
	return desktop.ReadPixels(ctx, b.view)
}
func (b *BoundTarget) VisualSnapshot(ctx context.Context) (frame.PixelFrame, frame.SurfaceFrame, <-chan struct{}, error) {
	return desktop.ReadVisual(ctx, b.view)
}
func (b *BoundTarget) SnapshotSurface(ctx context.Context) (frame.SurfaceFrame, <-chan struct{}, error) {
	p, ok := b.view.(frame.SurfaceSource)
	if !ok {
		return frame.SurfaceFrame{}, nil, frame.ErrSurfaceUnavailable
	}
	return p.SnapshotSurface(ctx)
}
func (b *BoundTarget) SnapshotFrame(ctx context.Context, mode frame.SnapshotMode) (frame.Snapshot, <-chan struct{}, error) {
	return desktop.ReadSnapshot(ctx, b.view, mode)
}
func (b *BoundTarget) SnapshotModesCoherent() bool {
	p, ok := b.view.(desktop.SnapshotSource)
	return ok && p.SnapshotModesCoherent()
}
func (b *BoundTarget) Input(ctx context.Context, e desktop.Event) error {
	if !b.grant.AllowInput || e.Kind == desktop.Clipboard {
		return desktop.ErrTargetDenied
	}
	if e.Kind == desktop.Key && !b.routes.Keys || (e.Kind == desktop.Pointer || e.Kind == desktop.Scroll) && !b.routes.Pointer || e.Kind != desktop.Key && e.Kind != desktop.Pointer && e.Kind != desktop.Scroll {
		return desktop.ErrUnsupportedInput
	}
	p, ok := b.view.(desktop.InputSink)
	if !ok {
		return desktop.ErrUnsupportedInput
	}
	return p.Input(ctx, e)
}
func (b *BoundTarget) KeyPhysical(ctx context.Context, u desktop.KeyUsage, down bool) error {
	if !b.grant.AllowInput {
		return desktop.ErrTargetDenied
	}
	if !b.routes.PhysicalKeys {
		return desktop.ErrUnsupportedInput
	}
	p, ok := b.view.(desktop.PhysicalKeySink)
	if !ok {
		return desktop.ErrUnsupportedInput
	}
	return p.KeyPhysical(ctx, u, down)
}
func (b *BoundTarget) TypeText(ctx context.Context, text string) error {
	if !b.grant.AllowInput {
		return desktop.ErrTargetDenied
	}
	if !b.routes.Text {
		return desktop.ErrUnsupportedInput
	}
	p, ok := b.view.(desktop.TextSink)
	if !ok {
		return desktop.ErrUnsupportedInput
	}
	return p.TypeText(ctx, text)
}
func (b *BoundTarget) ResetInput(ctx context.Context) error {
	if !b.grant.AllowInput {
		return nil
	}
	p, ok := b.view.(desktop.InputResetter)
	if !ok {
		return nil
	}
	return p.ResetInput(ctx)
}
func (b *BoundTarget) Close() error {
	b.once.Do(func() { defer b.release(); b.closeErr = errors.Join(b.view.Close(), b.s.Close()) })
	return b.closeErr
}

var _ desktop.Desktop = (*BoundTarget)(nil)
var _ desktop.TargetSource = (*BoundTarget)(nil)

func (r *TargetRouter) BindAuthenticated(ctx context.Context, identity string, requested desktop.TargetRef) (desktop.AuthenticatedTarget, error) {
	return r.OpenAuthenticated(ctx, identity, requested)
}

var _ desktop.TargetConnector = (*TargetRouter)(nil)

func (b *BoundTarget) ScrollCapabilities() desktop.ScrollUnit {
	if !b.grant.AllowInput || !b.routes.Pointer {
		return 0
	}
	return desktop.ScrollCapabilities(b.view)
}
