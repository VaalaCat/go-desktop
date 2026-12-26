package engine

import (
	"context"
	"errors"
	"fmt"
	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"image"
	"reflect"
	"testing"
)

type provider struct {
	opens int
	last  *memory.Desktop
	fail  bool
}

func (p *provider) Capabilities(context.Context) (desktop.Capabilities, error) {
	return desktop.Capabilities{Capture: true, Input: true}, nil
}
func (p *provider) ListDisplays(context.Context) ([]desktop.Display, error) {
	return []desktop.Display{{ID: "fixture", PixelSize: image.Pt(4, 4)}}, nil
}
func (p *provider) Open(context.Context, desktop.Spec) (desktop.Desktop, error) {
	if p.fail {
		return nil, errors.New("fixture open failed")
	}
	p.opens++
	b, _ := frame.New(4, 4, 0)
	b.Pix[0] = byte(p.opens)
	d, e := memory.NewOwned(b)
	p.last = d
	return d, e
}
func TestOneEngineManyViewsAndSwitch(t *testing.T) {
	ctx := context.Background()
	p := &provider{}
	eng, e := Open(ctx, p, desktop.Spec{})
	if e != nil {
		t.Fatal(e)
	}
	defer eng.Close()
	panel := eng.Attach(true)
	agent := eng.Attach(false)
	other := eng.Attach(true)
	a, ch, e := panel.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	b, _, e := agent.Snapshot(ctx)
	if e != nil || a.Buffer != b.Buffer || p.opens != 1 {
		t.Fatal("separate capture", e)
	}
	if _, ok := agent.(desktop.InputSink); ok {
		t.Fatal("read-only view exposes input")
	}
	if e = panel.(desktop.InputSink).Input(ctx, desktop.Event{Kind: desktop.Key, Keysym: 'a', Down: true}); e != nil {
		t.Fatal(e)
	}
	if e = other.(desktop.InputSink).Input(ctx, desktop.Event{Kind: desktop.Key, Keysym: 'b', Down: true}); !errors.Is(e, ErrControlBusy) {
		t.Fatal(e)
	}
	panel.Close()
	if e = other.(desktop.InputSink).Input(ctx, desktop.Event{Kind: desktop.Key, Keysym: 'b', Down: true}); e != nil {
		t.Fatal(e)
	}
	other.Close()
	p.fail = true
	if e = eng.Switch(ctx, desktop.Spec{}); e == nil {
		t.Fatal("bad switch accepted")
	}
	old, _, e := agent.Snapshot(ctx)
	if e != nil || old.Buffer != a.Buffer {
		t.Fatal("failed switch lost old source")
	}
	p.fail = false
	if e = eng.Switch(ctx, desktop.Spec{}); e != nil {
		t.Fatal(e)
	}
	select {
	case <-ch:
	default:
		t.Fatal("old source didn't wake")
	}
	next, _, e := agent.Snapshot(ctx)
	if e != nil || next.Sequence <= old.Sequence || next.Buffer.Pix[0] != 2 {
		t.Fatal(next, e)
	}
	agent.Close()
	if _, _, e = eng.Snapshot(ctx); e != nil {
		t.Fatal("view closed engine")
	}
}

type keyboardDesktop struct {
	*memory.Desktop
	events []string
}

func (d *keyboardDesktop) KeyPhysical(_ context.Context, u desktop.KeyUsage, down bool) error {
	d.events = append(d.events, fmt.Sprintf("physical:%d:%t", u, down))
	return nil
}
func (d *keyboardDesktop) TypeText(_ context.Context, text string) error {
	d.events = append(d.events, "text:"+text)
	return nil
}

type keyboardProvider struct {
	*provider
	native *keyboardDesktop
}

func (p *keyboardProvider) Open(ctx context.Context, s desktop.Spec) (desktop.Desktop, error) {
	d, e := p.provider.Open(ctx, s)
	if e != nil {
		return nil, e
	}
	p.native = &keyboardDesktop{Desktop: d.(*memory.Desktop)}
	return p.native, nil
}
func TestNativeInputSharedLease(t *testing.T) {
	ctx := context.Background()
	p := &keyboardProvider{provider: &provider{}}
	e, err := Open(ctx, p, desktop.Spec{})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	a, b := e.Attach(true), e.Attach(true)
	if err = a.(desktop.PhysicalKeySink).KeyPhysical(ctx, desktop.KeyUsageA, true); err != nil {
		t.Fatal(err)
	}
	if err = b.(desktop.TextSink).TypeText(ctx, "你好"); !errors.Is(err, ErrControlBusy) {
		t.Fatal(err)
	}
	a.Close()
	if err = b.(desktop.TextSink).TypeText(ctx, "你好🐱"); err != nil {
		t.Fatal(err)
	}
	b.Close()
	if !reflect.DeepEqual(p.native.events, []string{"physical:4:true", "physical:4:false", "text:你好🐱"}) {
		t.Fatal(p.native.events)
	}
}
