package engine

import (
	"context"
	"errors"
	"image"
	"sync/atomic"
	"testing"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

type targetFixture struct {
	t      desktop.Target
	events *atomic.Int32
	closed bool
}

func (d *targetFixture) CurrentTarget(context.Context) (desktop.Target, error) { return d.t, nil }
func (d *targetFixture) Snapshot(context.Context) (frame.Frame, <-chan struct{}, error) {
	p, _ := frame.New(8, 8, 0)
	return frame.Frame{Buffer: p, Sequence: 1}, nil, nil
}
func (d *targetFixture) Close() error                               { d.closed = true; return nil }
func (d *targetFixture) Input(context.Context, desktop.Event) error { d.events.Add(1); return nil }
func (d *targetFixture) ClipboardSnapshot(context.Context) (desktop.ClipboardSnapshot, <-chan struct{}, error) {
	panic("target must not expose system clipboard")
}
func (d *targetFixture) SetClipboard(context.Context, desktop.ClipboardContent) error {
	panic("must not expose clipboard")
}

type targetProviderFixture struct {
	targets          []desktop.Target
	opened, displays atomic.Int32
	events           atomic.Int32
}

func (p *targetProviderFixture) Capabilities(context.Context) (desktop.Capabilities, error) {
	return desktop.Capabilities{Capture: true, Input: true, Clipboard: true, Resize: true}, nil
}
func (p *targetProviderFixture) ListDisplays(context.Context) ([]desktop.Display, error) {
	return nil, nil
}
func (p *targetProviderFixture) Open(context.Context, desktop.Spec) (desktop.Desktop, error) {
	p.displays.Add(1)
	return nil, desktop.ErrUnsupportedTarget
}
func (p *targetProviderFixture) ListTargets(context.Context) ([]desktop.Target, error) {
	return p.targets, nil
}
func (p *targetProviderFixture) OpenTarget(_ context.Context, r desktop.TargetRef) (desktop.Desktop, error) {
	for _, t := range p.targets {
		if t.Ref == r {
			p.opened.Add(1)
			return &targetFixture{t: t, events: &p.events}, nil
		}
	}
	return nil, desktop.ErrTargetUnavailable
}

func TestTargetRouterScopesAndLeases(t *testing.T) {
	ctx := context.Background()
	a := desktop.Target{Ref: desktop.TargetRef{Kind: desktop.TargetWindow, ID: "a", Generation: 1}, AppID: "same", PixelSize: image.Pt(8, 8), Input: desktop.TargetInputCapabilities{Pointer: true}}
	b := a
	b.Ref.ID = "b"
	b.Parent = a.Ref
	p := &targetProviderFixture{targets: []desktop.Target{a, b}}
	r, e := NewTargetRouter(p, func(_ context.Context, identity string, _ desktop.TargetRef) (TargetGrant, error) {
		switch identity {
		case "alice":
			return TargetGrant{a.Ref, true}, nil
		case "bob":
			return TargetGrant{b.Ref, true}, nil
		case "reader":
			return TargetGrant{b.Ref, false}, nil
		}
		return TargetGrant{}, errors.New("denied")
	})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = r.OpenAuthenticated(ctx, "unknown", desktop.TargetRef{}); !errors.Is(e, desktop.ErrTargetDenied) {
		t.Fatal(e)
	}
	if _, e = r.OpenAuthenticated(ctx, "alice", b.Ref); !errors.Is(e, desktop.ErrTargetDenied) {
		t.Fatal(e)
	}
	if p.opened.Load() != 0 || p.displays.Load() != 0 {
		t.Fatal("unauthorized source opened")
	}
	aa, e := r.OpenAuthenticated(ctx, "alice", desktop.TargetRef{})
	if e != nil {
		t.Fatal(e)
	}
	defer aa.Close()
	if _, e = r.OpenAuthenticated(ctx, "alice", a.Ref); !errors.Is(e, desktop.ErrControlBusy) {
		t.Fatal(e)
	}
	bb, e := r.OpenAuthenticated(ctx, "bob", b.Ref)
	if e != nil {
		t.Fatal(e)
	}
	defer bb.Close()
	read, e := r.OpenAuthenticated(ctx, "reader", b.Ref)
	if e != nil {
		t.Fatal(e)
	}
	defer read.Close()
	if _, ok := any(bb).(desktop.ClipboardSource); ok {
		t.Fatal("clipboard leaked")
	}
	if _, ok := any(bb).(desktop.ClipboardSink); ok {
		t.Fatal("clipboard leaked")
	}
	if _, ok := any(bb).(desktop.Resizer); ok {
		t.Fatal("display control leaked")
	}
	meta, e := bb.CurrentTarget(ctx)
	if e != nil || meta.Ref != b.Ref || !meta.Parent.Empty() {
		t.Fatal(meta, e)
	}
	if e = read.Input(ctx, desktop.Event{Kind: desktop.Pointer}); !errors.Is(e, desktop.ErrTargetDenied) {
		t.Fatal(e)
	}
	if e = aa.Input(ctx, desktop.Event{Kind: desktop.Clipboard}); !errors.Is(e, desktop.ErrTargetDenied) {
		t.Fatal(e)
	}
	if _, _, e = aa.Snapshot(ctx); e != nil {
		t.Fatal(e)
	}
	if _, _, e = bb.Snapshot(ctx); e != nil {
		t.Fatal(e)
	}
	for _, source := range []*BoundTarget{aa, bb} {
		if e = source.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: image.Pt(1, 1)}); e != nil {
			t.Fatal(e)
		}
	}
	if p.events.Load() != 2 {
		t.Fatal(p.events.Load())
	}
	if e = aa.Close(); e != nil {
		t.Fatal(e)
	}
	p.targets[0].Ref.Generation = 2
	if _, e = r.OpenAuthenticated(ctx, "alice", a.Ref); !errors.Is(e, desktop.ErrTargetUnavailable) {
		t.Fatal(e)
	}
	if p.displays.Load() != 0 {
		t.Fatal("display fallback")
	}
}

func TestWindowSpecNeverFallsBackToDisplay(t *testing.T) {
	ctx := context.Background()
	p := &targetProviderFixture{}
	bad := desktop.TargetRef{Kind: desktop.TargetWindow, ID: "not-present", Generation: 1}
	for _, spec := range []desktop.Spec{{Target: bad}, {Target: bad, DisplayID: "main"}, {Target: bad, Virtual: true}, {Target: desktop.TargetRef{Kind: desktop.TargetWindow, ID: "invalid"}}} {
		if _, err := Open(ctx, p, spec); err == nil {
			t.Fatal("invalid selection succeeded")
		}
	}
	if p.displays.Load() != 0 {
		t.Fatal("opened a display")
	}
}

func TestApplicationGrantExactChildMembership(t *testing.T) {
	ctx := context.Background()
	a := desktop.Target{Ref: desktop.TargetRef{Kind: desktop.TargetWindow, ID: "one", Generation: 1}, AppID: "same", PixelSize: image.Pt(8, 8)}
	b := a
	b.Ref.ID = "two"
	c := a
	c.Ref.ID = "other"
	c.AppID = "different"
	p := &targetProviderFixture{targets: []desktop.Target{a, b, c}}
	apps := desktop.GroupApplications(p.targets)
	var group desktop.Application
	for _, app := range apps {
		if app.ID == "same" {
			group = app
		}
	}
	if !group.Ref.Valid() || group.Ref.Kind != desktop.TargetApp || len(group.Windows) != 2 {
		t.Fatal(group)
	}
	r, e := NewTargetRouter(p, func(_ context.Context, identity string, _ desktop.TargetRef) (TargetGrant, error) {
		if identity != "app-user" {
			return TargetGrant{}, desktop.ErrTargetDenied
		}
		return TargetGrant{Target: group.Ref, AllowInput: true}, nil
	})
	if e != nil {
		t.Fatal(e)
	}
	list, e := r.TargetsAuthenticated(ctx, "app-user")
	if e != nil || len(list) != 2 {
		t.Fatal(list, e)
	}
	if _, e = r.OpenAuthenticated(ctx, "app-user", desktop.TargetRef{}); !errors.Is(e, desktop.ErrTargetSelectionRequired) {
		t.Fatal(e)
	}
	if _, e = r.OpenAuthenticated(ctx, "app-user", c.Ref); !errors.Is(e, desktop.ErrTargetDenied) {
		t.Fatal(e)
	}
	one, e := r.OpenAuthenticated(ctx, "app-user", a.Ref)
	if e != nil {
		t.Fatal(e)
	}
	defer one.Close()
	two, e := r.OpenAuthenticated(ctx, "app-user", b.Ref)
	if e != nil {
		t.Fatal(e)
	}
	defer two.Close()
	added := a
	added.Ref.ID = "new-child"
	p.targets = append(p.targets, added)
	if _, e = r.OpenAuthenticated(ctx, "app-user", added.Ref); !errors.Is(e, desktop.ErrTargetUnavailable) {
		t.Fatal("new child must be reauthorized", e)
	}
}

type applicationRouteFixture struct {
	*targetProviderFixture
	processOpens atomic.Int32
}

func (p *applicationRouteFixture) OpenApplicationTarget(ctx context.Context, app, child desktop.TargetRef) (desktop.Desktop, error) {
	for _, a := range desktop.GroupApplications(p.targets) {
		if a.Ref == app {
			for _, w := range a.Windows {
				if w.Ref == child {
					w.InputScope = desktop.InputScopeApplication
					p.processOpens.Add(1)
					return &targetFixture{t: w, events: &p.events}, nil
				}
			}
		}
	}
	return nil, desktop.ErrTargetUnavailable
}
func TestApplicationInputRouteOnlyForGroupGrant(t *testing.T) {
	ctx := context.Background()
	a := desktop.Target{Ref: desktop.TargetRef{Kind: desktop.TargetWindow, ID: "a", Generation: 1}, AppID: "app", PixelSize: image.Pt(8, 8), InputScope: desktop.InputScopeWindow}
	b := a
	b.Ref.ID = "b"
	p := &applicationRouteFixture{targetProviderFixture: &targetProviderFixture{targets: []desktop.Target{a, b}}}
	group := desktop.GroupApplications(p.targets)[0].Ref
	r, e := NewTargetRouter(p, func(_ context.Context, id string, _ desktop.TargetRef) (TargetGrant, error) {
		if id == "app" {
			return TargetGrant{Target: group, AllowInput: true}, nil
		}
		return TargetGrant{Target: a.Ref, AllowInput: true}, nil
	})
	if e != nil {
		t.Fatal(e)
	}
	w, e := r.OpenAuthenticated(ctx, "one-window", a.Ref)
	if e != nil {
		t.Fatal(e)
	}
	meta, e := w.CurrentTarget(ctx)
	if e != nil || meta.InputScope != desktop.InputScopeWindow || p.processOpens.Load() != 0 {
		t.Fatal(meta, e)
	}
	if _, e = r.OpenAuthenticated(ctx, "app", b.Ref); !errors.Is(e, desktop.ErrControlBusy) {
		t.Fatal("app route overlapped a member control", e)
	}
	_ = w.Close()
	app, e := r.OpenAuthenticated(ctx, "app", a.Ref)
	if e != nil {
		t.Fatal(e)
	}
	defer app.Close()
	meta, e = app.CurrentTarget(ctx)
	if e != nil || meta.InputScope != desktop.InputScopeApplication || p.processOpens.Load() != 1 {
		t.Fatal(meta, e)
	}
	if _, e = r.OpenAuthenticated(ctx, "app", b.Ref); !errors.Is(e, desktop.ErrControlBusy) {
		t.Fatal("same process got two input leases", e)
	}
}
