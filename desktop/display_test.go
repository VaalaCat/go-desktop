package desktop

import (
	"context"
	"errors"
	"image"
	"sync"
	"testing"
	"time"
)

type displayProviderStub struct {
	mu      sync.Mutex
	display []Display
	err     error
}

func (p *displayProviderStub) Capabilities(context.Context) (Capabilities, error) {
	return Capabilities{}, nil
}
func (p *displayProviderStub) Open(context.Context, Spec) (Desktop, error) {
	return nil, errors.New("stub")
}
func (p *displayProviderStub) ListDisplays(context.Context) ([]Display, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]Display(nil), p.display...), p.err
}
func (p *displayProviderStub) set(d []Display, e error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.display = d
	p.err = e
}
func TestWatchDisplaysDedupAndCancellation(t *testing.T) {
	a, b := Display{ID: "a", PixelSize: image.Pt(800, 600)}, Display{ID: "b", PixelSize: image.Pt(640, 480)}
	p := &displayProviderStub{display: []Display{b, a}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := WatchDisplays(ctx, p, time.Millisecond)
	initial := <-ch
	if initial.Err != nil || len(initial.Displays) != 2 || initial.Displays[0] != a {
		t.Fatal(initial)
	}
	initial.Displays[0].Name = "caller-mutated"
	p.set([]Display{a, b}, nil)
	select {
	case u := <-ch:
		t.Fatalf("false topology change %+v", u)
	case <-time.After(320 * time.Millisecond):
	}
	a.PixelSize = image.Pt(1024, 768)
	p.set([]Display{a}, nil)
	select {
	case u := <-ch:
		if u.Err != nil || len(u.Displays) != 1 || u.Displays[0] != a {
			t.Fatal(u)
		}
	case <-time.After(time.Second):
		t.Fatal("missed topology change")
	}
	cancel()
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("watch not closed")
		}
	case <-time.After(time.Second):
		t.Fatal("watch did not cancel")
	}
}
