package server

import (
	"context"
	"image"
	"sync"
	"testing"

	"github.com/VaalaCat/go-desktop/desktop"
	yard "github.com/tailscale/yardparty/rdp"
)

type scrollSink struct {
	units  desktop.ScrollUnit
	events []desktop.Event
}

func (s *scrollSink) ScrollCapabilities() desktop.ScrollUnit { return s.units }
func (s *scrollSink) Input(_ context.Context, e desktop.Event) error {
	s.events = append(s.events, e)
	return nil
}

func TestPreciseScrollFromStandardRDP(t *testing.T) {
	var lease sync.Mutex
	s := &scrollSink{units: desktop.ScrollWheel120}
	a := adapter{ctx: context.Background(), sink: s, controller: &lease, pos: image.Pt(3, 4)}
	a.Mouse(yard.MouseEvent{NoMove: true, Wheel: 17, HWheel: -33})
	if len(s.events) != 1 || s.events[0] != desktop.ScrollEvent(image.Pt(3, 4), desktop.ScrollWheel120, -33, -17) {
		t.Fatal(s.events)
	}
	s.units = 0
	s.events = nil
	for i := 0; i < 4; i++ {
		a.Mouse(yard.MouseEvent{NoMove: true, Wheel: 30, HWheel: 30})
	}
	if len(s.events) != 4 || s.events[0].Buttons != 64 || s.events[1].Buttons != 0 || s.events[2].Buttons != 8 || s.events[3].Buttons != 0 {
		t.Fatal(s.events)
	}
}
