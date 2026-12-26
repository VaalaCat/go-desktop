package engine

import (
	"context"
	"errors"
	"image"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

type reopenSource struct {
	*memory.Desktop
	closed chan struct{}
	once   sync.Once
}

func (d *reopenSource) Close() error { d.once.Do(func() { close(d.closed) }); return d.Desktop.Close() }

// Explicitly no live Resizer; expose a non-resizing adapter.
type fixedSource struct{ d *reopenSource }

func (s *fixedSource) Snapshot(c context.Context) (frame.Frame, <-chan struct{}, error) {
	return s.d.Snapshot(c)
}
func (s *fixedSource) Close() error                                   { return s.d.Close() }
func (s *fixedSource) Input(c context.Context, e desktop.Event) error { return s.d.Input(c, e) }
func (s *fixedSource) ResetInput(c context.Context) error             { return nil }

type reopenProvider struct {
	mu                    sync.Mutex
	mode                  string
	id                    string
	opens                 int
	last                  *reopenSource
	failNew, failRollback bool
	entered, proceed      chan struct{}
}

func newReopenProvider() *reopenProvider           { return &reopenProvider{mode: "old", id: "1"} }
func (p *reopenProvider) ModeChangesEnabled() bool { return true }
func (p *reopenProvider) Capabilities(context.Context) (desktop.Capabilities, error) {
	return desktop.Capabilities{Capture: true, Resize: true, Input: true}, nil
}
func (p *reopenProvider) ListDisplays(context.Context) ([]desktop.Display, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return []desktop.Display{{ID: p.id, PixelSize: p.size()}}, nil
}
func (p *reopenProvider) size() image.Point {
	if p.mode == "new" {
		return image.Pt(8, 6)
	}
	return image.Pt(4, 4)
}
func (p *reopenProvider) ResolveDisplay(_ context.Context, id, key string) (string, string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if key != "" && key != "stable" || id != "" && id != p.id {
		return "", "", desktop.ErrDisplayModeUnavailable
	}
	return p.id, "stable", nil
}
func (p *reopenProvider) DisplayModes(_ context.Context, id string) ([]desktop.DisplayMode, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if id != p.id {
		return nil, desktop.ErrDisplayModeUnavailable
	}
	return []desktop.DisplayMode{{ID: "old", PixelSize: image.Pt(4, 4), Current: p.mode == "old"}, {ID: "new", PixelSize: image.Pt(8, 6), Current: p.mode == "new"}}, nil
}
func (p *reopenProvider) SetDisplayMode(ctx context.Context, id, mode string) error {
	p.mu.Lock()
	if id != p.id || mode != "old" && mode != "new" {
		p.mu.Unlock()
		return desktop.ErrDisplayModeUnavailable
	}
	if mode == "old" && p.failRollback {
		p.mu.Unlock()
		return errors.New("rollback failed")
	}
	p.mode = mode
	if mode == "new" {
		p.id = "2"
	} else {
		p.id = "3"
	}
	entered, proceed := p.entered, p.proceed
	p.mu.Unlock()
	if mode == "new" && entered != nil {
		close(entered)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-proceed:
		}
	}
	return nil
}
func (p *reopenProvider) Open(_ context.Context, spec desktop.Spec) (desktop.Desktop, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if spec.DisplayID != p.id {
		return nil, errors.New("wrong display identity")
	}
	if p.mode == "new" && p.failNew {
		return nil, errors.New("injected reopen failure")
	}
	if p.last != nil {
		select {
		case <-p.last.closed:
		default:
			return nil, errors.New("old native resource still open")
		}
	}
	size := p.size()
	b, _ := frame.New(size.X, size.Y, 0)
	d, e := memory.NewOwned(b)
	if e != nil {
		return nil, e
	}
	src := &reopenSource{Desktop: d, closed: make(chan struct{})}
	p.last = src
	p.opens++
	return &fixedSource{d: src}, nil
}
func TestModeReopenRetainsViewsAndRejectsStaleInput(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	p := newReopenProvider()
	p.entered, p.proceed = make(chan struct{}), make(chan struct{})
	s, e := Open(ctx, p, desktop.Spec{})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	old := p.last
	v := s.Attach(true)
	defer v.Close()
	first, ch, e := v.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	result := make(chan error, 1)
	go func() { result <- s.SetDisplayMode(ctx, "1", "new") }()
	<-p.entered
	if e = v.(desktop.InputSink).Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: image.Pt(1, 1)}); !errors.Is(e, ErrControlBusy) {
		t.Fatal("transition accepted input", e)
	}
	read := make(chan frame.Frame, 1)
	go func() { f, _, _ := v.Snapshot(ctx); read <- f }()
	select {
	case <-read:
		t.Fatal("read escaped mid-mode transition")
	case <-time.After(20 * time.Millisecond):
	}
	close(p.proceed)
	if e = <-result; e != nil {
		t.Fatal(e)
	}
	select {
	case <-old.closed:
	default:
		t.Fatal("old source not closed")
	}
	select {
	case <-ch:
	default:
		t.Fatal("old frame reader not woken")
	}
	next := <-read
	if next.Buffer == nil || next.Buffer.Bounds().Size() != image.Pt(8, 6) || next.Sequence <= first.Sequence {
		t.Fatal(next)
	}
	// A view that hasn't observed the new generation cannot send stale input.
	stale := s.Attach(true)
	defer stale.Close()
	if e = stale.(desktop.InputSink).Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: image.Pt(1, 1)}); !errors.Is(e, desktop.ErrUnsupportedInput) {
		t.Fatal("stale pointer accepted", e)
	}
	if _, _, e = stale.Snapshot(ctx); e != nil {
		t.Fatal(e)
	}
	if e = stale.(desktop.InputSink).Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: image.Pt(7, 5)}); e != nil {
		t.Fatal(e)
	}
	if e = stale.(desktop.Resizer).Resize(ctx, image.Pt(4, 4)); e != nil {
		t.Fatal(e)
	}
	last, _, e := stale.Snapshot(ctx)
	if e != nil || last.Buffer.Bounds().Size() != image.Pt(4, 4) {
		t.Fatal(last, e)
	}
}
func TestModeReopenRollback(t *testing.T) {
	for _, failRollback := range []bool{false, true} {
		t.Run(map[bool]string{false: "restored", true: "terminal"}[failRollback], func(t *testing.T) {
			ctx := context.Background()
			p := newReopenProvider()
			p.failNew = true
			p.failRollback = failRollback
			s, e := Open(ctx, p, desktop.Spec{})
			if e != nil {
				t.Fatal(e)
			}
			defer s.Close()
			v := s.Attach(false)
			defer v.Close()
			old := p.last
			if e = s.SetDisplayMode(ctx, "1", "new"); e == nil {
				t.Fatal("reopen failure lost")
			}
			select {
			case <-old.closed:
			default:
				t.Fatal("old native resource not released")
			}
			f, _, e := v.Snapshot(ctx)
			if failRollback {
				if e == nil {
					t.Fatal("terminal capture presented fake frame")
				}
			} else if e != nil || f.Buffer.Bounds().Size() != image.Pt(4, 4) {
				t.Fatal(f, e)
			}
		})
	}
}

type nativeReopenProvider struct {
	*reopenProvider
	released atomic.Int32
}
type nativeOnlyModeDesktop struct{ *surfaceDesktop }

func (d *nativeOnlyModeDesktop) Snapshot(context.Context) (frame.Frame, <-chan struct{}, error) {
	return frame.Frame{}, nil, errors.New("unexpected CPU readback")
}
func (p *nativeReopenProvider) Open(ctx context.Context, spec desktop.Spec) (desktop.Desktop, error) {
	d, e := p.reopenProvider.Open(ctx, spec)
	if e != nil {
		return nil, e
	}
	p.mu.Lock()
	size, handle := p.size(), p.opens
	p.mu.Unlock()
	lease, e := frame.NewSurface(frame.SurfaceDesc{Kind: frame.SurfaceCVPixelBuffer, Format: frame.SurfaceBGRA, Size: size}, handle, nil, func() { p.released.Add(1) })
	if e != nil {
		d.Close()
		return nil, e
	}
	out := &surfaceDesktop{Desktop: d}
	e = out.store.Publish(frame.SurfaceFrame{Surface: lease, Sequence: 1})
	lease.Close()
	if e != nil {
		out.Close()
		return nil, e
	}
	return &nativeOnlyModeDesktop{out}, nil
}
func TestModeReopenRetainsOutstandingNativeLease(t *testing.T) {
	ctx := context.Background()
	p := &nativeReopenProvider{reopenProvider: newReopenProvider()}
	s, e := Open(ctx, p, desktop.Spec{})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	v := s.Attach(false)
	defer v.Close()
	src := v.(frame.SurfaceSource)
	old, ch, e := src.SnapshotSurface(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer old.Close()
	if e = s.SetDisplayMode(ctx, "1", "new"); e != nil {
		t.Fatal(e)
	}
	select {
	case <-ch:
	default:
		t.Fatal("old surface source didn't notify")
	}
	if p.released.Load() != 0 {
		t.Fatal("old retained lease freed during reopen")
	}
	next, _, e := src.SnapshotSurface(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer next.Close()
	desc, e := next.Surface.Desc()
	if e != nil || desc.Size != image.Pt(8, 6) || next.Sequence <= old.Sequence {
		t.Fatal(desc, next.Sequence, e)
	}
	if e = old.Surface.Use(ctx, func(desc frame.SurfaceDesc, h any) error {
		if desc.Size != image.Pt(4, 4) || h.(int) != 1 {
			t.Fatal(desc, h)
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	old.Close()
	if p.released.Load() != 1 {
		t.Fatal("old lease not released")
	}
	s.Close()
	if p.released.Load() != 1 {
		t.Fatal("new retained lease released early")
	}
	next.Close()
	if p.released.Load() != 2 {
		t.Fatal("new lease leaked")
	}
}
