package session

import (
	"context"
	"errors"
	"image"
	"net"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
)

type scrollFixture struct {
	*memory.Desktop
	units desktop.ScrollUnit
}

func (s scrollFixture) ScrollCapabilities() desktop.ScrollUnit { return s.units }

func TestPreciseScrollNegotiationAndOrdering(t *testing.T) {
	for _, allow := range []bool{true, false} {
		t.Run(map[bool]string{true: "allowed", false: "denied"}[allow], func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			d, _ := memory.New(solid(t, 80, 60, 10))
			defer d.Close()
			s := scrollFixture{d, desktop.ScrollPixels}
			a, b := net.Pipe()
			done := make(chan error, 1)
			go func() { done <- NewServer(s, ServerConfig{TrustedStream: true, AllowInput: allow}).ServeConn(ctx, a) }()
			c, err := Connect(ctx, b, ClientConfig{TrustedStream: true, Requested: FeatureFrames | FeatureInput})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { c.Close(); cancel(); <-done }()
			ev := desktop.ScrollEvent(image.Pt(10, 20), desktop.ScrollPixels, 5, -7)
			ev.FrameSize = image.Pt(80, 60)
			if !allow {
				if c.ScrollCapabilities() != 0 || !errors.Is(c.Input(ctx, ev), ErrUnsupported) {
					t.Fatal("denied precise scroll advertised or accepted")
				}
				return
			}
			if c.ScrollCapabilities() != desktop.ScrollPixels {
				t.Fatal(c.ScrollCapabilities())
			}
			wheel := desktop.ScrollEvent(ev.Position, desktop.ScrollWheel120, 20, 0)
			if !errors.Is(c.Input(ctx, wheel), ErrUnsupported) {
				t.Fatal("unsupported units silently accepted")
			}
			end := desktop.ScrollEvent(ev.Position, desktop.ScrollPixels, 0, 0)
			end.ScrollEnd = true
			key := desktop.Event{Kind: desktop.Key, Keysym: 'a', Down: true}
			for _, want := range []desktop.Event{ev, key, end} {
				if err := c.Input(ctx, want); err != nil {
					t.Fatal(err)
				}
			}
			for _, want := range []desktop.Event{ev, key, end} {
				select {
				case got := <-d.Events():
					if got != want {
						t.Fatal(got, want)
					}
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
		})
	}
}
