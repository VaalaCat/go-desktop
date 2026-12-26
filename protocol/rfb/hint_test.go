package rfb

import (
	"context"
	"github.com/VaalaCat/go-desktop/frame"
	"image"
	"net"
	"sync"
	"testing"
	"time"
)

type hintSource struct {
	mu sync.Mutex
	f  frame.Frame
	ch chan struct{}
}

func (s *hintSource) Snapshot(context.Context) (frame.Frame, <-chan struct{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.f, s.ch, nil
}
func (s *hintSource) publish(pt image.Point) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.f.Buffer.Clone()
	b.Row(pt.Y, pt.X, 1)[0] ^= 255
	s.f = frame.Frame{Buffer: b, Sequence: s.f.Sequence + 1, DamageBase: s.f.Sequence, Damage: []image.Rectangle{image.Rectangle{Min: pt, Max: pt.Add(image.Pt(1, 1))}}}
	close(s.ch)
	s.ch = make(chan struct{})
}
func TestHintCannotHideSkippedFramesOrPartialBaseline(t *testing.T) {
	b := picture(100, 100)
	s := &hintSource{f: frame.Frame{Buffer: b, Sequence: 1}, ch: make(chan struct{})}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	a, z := net.Pipe()
	go NewServer(s, ServerConfig{AllowNone: true}).ServeConn(ctx, a)
	c, e := Connect(ctx, z, ClientConfig{AllowNone: true})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	assertPixels(t, b, request(t, c, b.Bounds(), false).Buffer)
	s.publish(image.Pt(1, 1))
	s.publish(image.Pt(90, 90))
	assertPixels(t, s.f.Buffer, request(t, c, b.Bounds(), true).Buffer)
	s.publish(image.Pt(2, 2))
	s.publish(image.Pt(91, 91))
	_ = request(t, c, image.Rect(0, 0, 10, 10), true)
	s.publish(image.Pt(3, 3))
	assertPixels(t, s.f.Buffer, request(t, c, b.Bounds(), true).Buffer)
}

type trailSource struct {
	mu sync.Mutex
	f  frame.PixelFrame
	ch chan struct{}
}

func (s *trailSource) Snapshot(ctx context.Context) (frame.Frame, <-chan struct{}, error) {
	f, ch, e := s.PixelSnapshot(ctx)
	return f.Materialize(), ch, e
}
func (s *trailSource) PixelSnapshot(context.Context) (frame.PixelFrame, <-chan struct{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.f, s.ch, nil
}
func (s *trailSource) publish(pt image.Point) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := frame.ClonePixels(s.f.Buffer)
	b.Row(pt.Y, pt.X, 1)[0] ^= 255
	h := []image.Rectangle{image.Rectangle{Min: pt, Max: pt.Add(image.Pt(1, 1))}}
	s.f = frame.PixelFrame{Buffer: b, Sequence: s.f.Sequence + 1, DamageBase: s.f.Sequence, Damage: h, DamageTrail: frame.ExtendDamageTrail(s.f.DamageTrail, s.f.Sequence, s.f.Sequence+1, h)}
	close(s.ch)
	s.ch = make(chan struct{})
}
func TestCumulativeDamageAndOverflowSlowViewer(t *testing.T) {
	b := picture(512, 384)
	s := &trailSource{f: frame.PixelFrame{Buffer: b, Sequence: 1}, ch: make(chan struct{})}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	a, z := net.Pipe()
	go NewServer(s, ServerConfig{AllowNone: true}).ServeConn(ctx, a)
	c, e := Connect(ctx, z, ClientConfig{AllowNone: true, DisableTight: true, DisableZRLE: true})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	assertPixels(t, b, request(t, c, b.Bounds(), false).Buffer)
	for _, pt := range []image.Point{{1, 1}, {500, 2}, {4, 370}, {490, 365}} {
		s.publish(pt)
	}
	if h, ok := s.f.DamageSince(1); !ok || len(h) != 4 {
		t.Fatal("history missing")
	}
	assertPixels(t, s.f.Materialize().Buffer, request(t, c, b.Bounds(), true).Buffer)
	last := s.f.Sequence
	for i := 0; i < 24; i++ {
		s.publish(image.Pt(9+i*17, 3+i*11))
	}
	if _, ok := s.f.DamageSince(last); ok {
		t.Fatal("overflow did not expire history")
	}
	assertPixels(t, s.f.Materialize().Buffer, request(t, c, b.Bounds(), true).Buffer)
}
