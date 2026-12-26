package session

import (
	"context"
	"errors"
	"image"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/desktop/engine"
	"github.com/VaalaCat/go-desktop/frame"
)

// Owned, observable remote input sink. This exercises actual Native Session
// framing, negotiation, engine controller lifecycle and input dispatch. It is
// not a claim about a Windows/Wayland compositor or physical input hardware.
type digitizerFixture struct {
	*memory.Desktop
	mu        sync.Mutex
	active    map[uint32]image.Point
	penActive bool
	pen       desktop.PenEvent
	resets    int
}

func (d *digitizerFixture) PointerCapabilities() desktop.PointerCapabilities {
	return desktop.PointerCapabilities{MaxTouches: 2, TouchPressure: true, Pen: true, PenPressure: true, PenTilt: true, PenHover: true}
}
func (d *digitizerFixture) InputGeometry(ctx context.Context) (desktop.InputGeometry, error) {
	f, _, err := d.Snapshot(ctx)
	if err != nil {
		return desktop.InputGeometry{}, err
	}
	size := f.Buffer.Bounds().Size()
	gen := uint64(1)
	if size != image.Pt(24, 20) {
		gen = 2
	}
	return desktop.InputGeometry{Generation: gen, Size: size}, nil
}
func (d *digitizerFixture) Touch(ctx context.Context, v desktop.TouchFrame) error {
	g, _ := d.InputGeometry(ctx)
	if g != v.Geometry {
		return desktop.ErrStaleInputGeometry
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, c := range v.Contacts {
		_, active := d.active[c.ID]
		switch c.Phase {
		case desktop.ContactDown:
			if active || len(d.active) >= 2 {
				return desktop.ErrInvalidContact
			}
			d.active[c.ID] = c.Position
		case desktop.ContactMove:
			if !active {
				return desktop.ErrInvalidContact
			}
			d.active[c.ID] = c.Position
		case desktop.ContactUp, desktop.ContactCancel:
			if !active {
				return desktop.ErrInvalidContact
			}
			delete(d.active, c.ID)
		}
	}
	return nil
}
func (d *digitizerFixture) Pen(ctx context.Context, p desktop.PenEvent) error {
	g, _ := d.InputGeometry(ctx)
	if g != p.Geometry {
		return desktop.ErrStaleInputGeometry
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.pen = p
	d.penActive = p.Phase != desktop.ContactCancel && p.Phase != desktop.ContactLeave
	return nil
}
func (d *digitizerFixture) ResetInput(context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	clear(d.active)
	d.penActive = false
	d.resets++
	return nil
}
func (d *digitizerFixture) Close() error {
	return errors.Join(d.ResetInput(context.Background()), d.Desktop.Close())
}

type digitizerProvider struct{ d *digitizerFixture }

func (p *digitizerProvider) Capabilities(context.Context) (desktop.Capabilities, error) {
	return desktop.Capabilities{Capture: true, Input: true, Digitizer: desktop.PointerCapabilities{MaxTouches: 2, Pen: true}}, nil
}
func (p *digitizerProvider) ListDisplays(context.Context) ([]desktop.Display, error) {
	return []desktop.Display{{ID: "test", PixelSize: image.Pt(24, 20)}}, nil
}
func (p *digitizerProvider) Open(context.Context, desktop.Spec) (desktop.Desktop, error) {
	b, _ := frame.New(24, 20, 0)
	d, e := memory.NewOwned(b)
	if e != nil {
		return nil, e
	}
	p.d = &digitizerFixture{Desktop: d, active: make(map[uint32]image.Point)}
	return p.d, nil
}

func TestDigitizerNativeSessionLifecycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	p := &digitizerProvider{}
	e, err := engine.Open(ctx, p, desktop.Spec{})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	v := e.Attach(true)
	defer v.Close()
	other := e.Attach(true)
	defer other.Close()
	ro := e.Attach(false)
	defer ro.Close()
	if digitizerFeatures(ro) != 0 {
		t.Fatal("view only advertised digitizer")
	}
	a, b := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- NewServer(v, ServerConfig{TrustedStream: true, AllowInput: true}).ServeConn(ctx, a) }()
	c, err := Connect(ctx, b, ClientConfig{TrustedStream: true, Requested: FeatureFrames | FeatureTouch | FeaturePen | FeatureInput})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if !c.Features().Has(FeatureTouch | FeaturePen) {
		t.Fatal(c.Features())
	}
	if _, err = c.Digitizer(ctx, 1); !errors.Is(err, desktop.ErrStaleInputGeometry) {
		t.Fatalf("mapping before picture: %v", err)
	}
	f, err := c.NextFrame(ctx)
	if err != nil {
		t.Fatal(err)
	}
	metadata, err := c.Digitizer(ctx, f.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	g := metadata.Geometry
	d := p.d
	contact := func(id uint32, ph desktop.ContactPhase, x, y int) desktop.TouchContact {
		return desktop.TouchContact{ID: id, Phase: ph, Position: image.Pt(x, y)}
	}
	barrier := func(seq uint64) {
		t.Helper()
		if _, er := c.Digitizer(ctx, seq); er != nil {
			t.Fatal(er)
		}
	}
	send := func(cs ...desktop.TouchContact) {
		t.Helper()
		if er := c.Touch(ctx, desktop.TouchFrame{Geometry: g, Contacts: cs}); er != nil {
			t.Fatal(er)
		}
		barrier(f.Sequence)
	}
	send(contact(9, desktop.ContactDown, 1, 2), contact(20, desktop.ContactDown, 3, 4))
	d.mu.Lock()
	if len(d.active) != 2 {
		t.Fatal(d.active)
	}
	d.mu.Unlock()
	if err = other.(desktop.TouchSink).Touch(ctx, desktop.TouchFrame{Geometry: g, Contacts: []desktop.TouchContact{contact(1, desktop.ContactDown, 0, 0)}}); !errors.Is(err, engine.ErrControlBusy) {
		t.Fatal(err)
	}
	send(contact(9, desktop.ContactMove, 5, 6), contact(20, desktop.ContactMove, 7, 8))
	send(contact(9, desktop.ContactUp, 5, 6))
	d.mu.Lock()
	if len(d.active) != 1 || d.active[20] != image.Pt(7, 8) {
		t.Fatal(d.active)
	}
	d.mu.Unlock()
	send(contact(20, desktop.ContactCancel, 7, 8))
	pen := desktop.PenEvent{Geometry: g, ID: 5, Phase: desktop.ContactHover, Position: image.Pt(10, 11), HasTilt: true, TiltX: 35, TiltY: -12}
	if err = c.Pen(ctx, pen); err != nil {
		t.Fatal(err)
	}
	barrier(f.Sequence)
	d.mu.Lock()
	if d.pen != penWithNativeGeometry(pen) || !d.penActive {
		t.Fatal(d.pen)
	}
	d.mu.Unlock()
	// Same-sized source replacement invalidates previously shown coordinates.
	if err = e.Switch(ctx, desktop.Spec{}); err != nil {
		t.Fatal(err)
	}
	next, err := c.NextFrame(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.Digitizer(ctx, f.Sequence); !errors.Is(err, desktop.ErrStaleInputGeometry) {
		t.Fatal(err)
	}
	metadata, err = c.Digitizer(ctx, next.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	if metadata.Geometry == g {
		t.Fatal("same sized source reused generation")
	}
	if err = c.Touch(ctx, desktop.TouchFrame{Geometry: g, Contacts: []desktop.TouchContact{contact(999, desktop.ContactDown, 1, 2)}}); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-c.InputErrors():
		if !errors.Is(err, desktop.ErrStaleInputGeometry) {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	g = metadata.Geometry
	f = next
	d = p.d
	send(contact(20, desktop.ContactDown, 9, 10))
	if err = c.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.active) != 0 || d.resets == 0 {
		t.Fatal("input not reset on disconnect", d.active, d.resets)
	}
}
func penWithNativeGeometry(p desktop.PenEvent) desktop.PenEvent {
	p.Geometry.Generation = 1
	p.Geometry.Revision = 0
	return p
}

func TestDigitizerViewOnlyNegotiation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	p := &digitizerProvider{}
	d, err := p.Open(ctx, desktop.Spec{})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	a, b := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- NewServer(d, ServerConfig{TrustedStream: true, AllowInput: false}).ServeConn(ctx, a) }()
	c, err := Connect(ctx, b, ClientConfig{TrustedStream: true, Requested: FeatureFrames | FeatureTouch | FeaturePen})
	if err != nil {
		t.Fatal(err)
	}
	if c.Features()&(FeatureTouch|FeaturePen) != 0 {
		t.Fatal(c.Features())
	}
	if _, err = c.Digitizer(ctx, 1); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
	_ = c.Close()
	<-done
}

func TestScaledViewportNativeDigitizer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	p := &digitizerProvider{}
	eng, e := engine.Open(ctx, p, desktop.Spec{})
	if e != nil {
		t.Fatal(e)
	}
	defer eng.Close()
	v, e := eng.AttachViewport(true, image.Pt(12, 12))
	if e != nil {
		t.Fatal(e)
	}
	defer v.Close()
	a, b := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- NewServer(v, ServerConfig{TrustedStream: true, AllowInput: true}).ServeConn(ctx, a) }()
	c, e := Connect(ctx, b, ClientConfig{TrustedStream: true, Requested: FeatureFrames | FeatureTouch | FeaturePen | FeatureInput})
	if e != nil {
		t.Fatal(e)
	}
	defer func() { c.Close(); <-done }()
	f, e := c.NextFrame(ctx)
	if e != nil || f.Buffer.Bounds().Size() != image.Pt(12, 12) {
		t.Fatal(f, e)
	}
	meta, e := c.Digitizer(ctx, f.Sequence)
	if e != nil {
		t.Fatal(e)
	}
	g := meta.Geometry
	if g.Size != image.Pt(12, 12) {
		t.Fatal(g)
	}
	contacts := []desktop.TouchContact{{ID: 1, Phase: desktop.ContactDown, Position: image.Pt(6, 6)}, {ID: 2, Phase: desktop.ContactDown, Position: image.Pt(0, 1)}}
	if e = c.Touch(ctx, desktop.TouchFrame{Geometry: g, Contacts: contacts}); e != nil {
		t.Fatal(e)
	}
	if _, e = c.Digitizer(ctx, f.Sequence); e != nil {
		t.Fatal(e)
	}

	p.d.mu.Lock()
	first, second := p.d.active[1], p.d.active[2]
	p.d.mu.Unlock()
	if first != image.Pt(13, 11) || second != image.Pt(1, 1) {
		t.Fatal(first, second)
	}
	if e = c.Pen(ctx, desktop.PenEvent{Geometry: g, ID: 3, Phase: desktop.ContactDown, Position: image.Pt(11, 10), HasPressure: true, Pressure: 123}); e != nil {
		t.Fatal(e)
	}
	if _, e = c.Digitizer(ctx, f.Sequence); e != nil {
		t.Fatal(e)
	}

	p.d.mu.Lock()
	pen := p.d.pen
	p.d.mu.Unlock()
	if pen.Position != image.Pt(23, 19) || pen.Pressure != 123 {
		t.Fatal(pen)
	}
}

func TestLiveOutputSizeDigitizerGeometry(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	p := &digitizerProvider{}
	eng, e := engine.Open(ctx, p, desktop.Spec{})
	check(e)
	defer eng.Close()
	view := eng.AttachScaledViewport(true)
	defer view.Close()
	a, b := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- NewServer(view, ServerConfig{TrustedStream: true, AllowInput: true}).ServeConn(ctx, a) }()
	c, e := Connect(ctx, b, ClientConfig{TrustedStream: true, Requested: FeatureFrames | FeatureTouch | FeaturePen | FeatureOutputSize})
	check(e)
	defer func() { c.Close(); <-done }()
	f, e := c.NextFrame(ctx)
	check(e)
	old, e := c.Digitizer(ctx, f.Sequence)
	check(e)
	contacts := func(phase desktop.ContactPhase, a, b image.Point) []desktop.TouchContact {
		return []desktop.TouchContact{{ID: 1, Phase: phase, Position: a}, {ID: 2, Phase: phase, Position: b}}
	}
	check(c.Touch(ctx, desktop.TouchFrame{Geometry: old.Geometry, Contacts: contacts(desktop.ContactDown, image.Pt(4, 6), image.Pt(10, 12))}))
	check(c.SetOutputSize(ctx, 50, image.Point{}))
	check(c.Touch(ctx, desktop.TouchFrame{Geometry: old.Geometry, Contacts: contacts(desktop.ContactMove, image.Pt(6, 8), image.Pt(12, 14))}))
	f, e = c.NextFrame(ctx)
	check(e)
	meta, e := c.Digitizer(ctx, f.Sequence)
	check(e)
	if f.Buffer.Bounds().Size() != image.Pt(12, 10) || meta.Geometry != old.Geometry {
		t.Fatalf("initial=%+v resized=%+v", old.Geometry, meta.Geometry)
	}
	check(c.Touch(ctx, desktop.TouchFrame{Geometry: meta.Geometry, Contacts: contacts(desktop.ContactMove, image.Pt(6, 8), image.Pt(4, 5))}))
	check(c.Pen(ctx, desktop.PenEvent{Geometry: old.Geometry, ID: 3, Phase: desktop.ContactDown, Position: image.Pt(3, 4)}))
	_, e = c.Digitizer(ctx, f.Sequence)
	check(e)
	p.d.mu.Lock()
	first, second, pen := p.d.active[1], p.d.active[2], p.d.pen.Position
	p.d.mu.Unlock()
	if first != image.Pt(6, 8) || second != image.Pt(4, 5) || pen != image.Pt(3, 4) {
		t.Fatalf("touch=%v/%v pen=%v", first, second, pen)
	}
	check(c.Touch(ctx, desktop.TouchFrame{Geometry: old.Geometry, Contacts: contacts(desktop.ContactUp, image.Pt(6, 8), image.Pt(4, 5))}))
	_, e = c.Digitizer(ctx, f.Sequence)
	check(e)
	p.d.mu.Lock()
	count := len(p.d.active)
	p.d.mu.Unlock()
	if count != 0 {
		t.Fatalf("%d contacts stranded", count)
	}
	select {
	case err := <-c.InputErrors():
		t.Fatal(err)
	default:
	}

	check(c.Touch(ctx, desktop.TouchFrame{Geometry: meta.Geometry, Contacts: contacts(desktop.ContactDown, image.Pt(4, 6), image.Pt(10, 12))}))
	_, e = c.Digitizer(ctx, f.Sequence)
	check(e)
	resized, e := frame.New(16, 14, 0)
	check(e)
	check(p.d.PublishOwned(resized))
	f, e = c.NextFrame(ctx)
	check(e)
	changed, e := c.Digitizer(ctx, f.Sequence)
	check(e)
	if changed.Geometry.Size != image.Pt(16, 14) || changed.Geometry.Generation == old.Geometry.Generation {
		t.Fatal(changed.Geometry)
	}
	check(c.Touch(ctx, desktop.TouchFrame{Geometry: old.Geometry, Contacts: contacts(desktop.ContactMove, image.Pt(5, 7), image.Pt(11, 13))}))
	select {
	case err := <-c.InputErrors():
		if !errors.Is(err, desktop.ErrStaleInputGeometry) {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	check(c.Touch(ctx, desktop.TouchFrame{Geometry: old.Geometry, Contacts: contacts(desktop.ContactCancel, image.Pt(5, 7), image.Pt(11, 13))}))
	_, e = c.Digitizer(ctx, f.Sequence)
	check(e)
	p.d.mu.Lock()
	count = len(p.d.active)
	p.d.mu.Unlock()
	if count != 0 {
		t.Fatalf("%d contacts stranded after native resize", count)
	}
	select {
	case err := <-c.InputErrors():
		t.Fatal(err)
	default:
	}
}
