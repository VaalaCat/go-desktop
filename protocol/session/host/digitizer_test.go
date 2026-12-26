package host

import (
	"context"
	"encoding/json"
	"image"
	"testing"

	"github.com/VaalaCat/go-desktop/desktop"
	native "github.com/VaalaCat/go-desktop/protocol/session"
)

type hostDigitizerFixture struct {
	hostControlFixture
	events chan string
}

func (f hostDigitizerFixture) PointerCapabilities() desktop.PointerCapabilities {
	return desktop.PointerCapabilities{MaxTouches: 2, Pen: true}
}
func (f hostDigitizerFixture) InputGeometry(context.Context) (desktop.InputGeometry, error) {
	return desktop.InputGeometry{Generation: 1, Size: image.Pt(32, 24)}, nil
}
func (f hostDigitizerFixture) ResetInput(context.Context) error { return nil }
func (f hostDigitizerFixture) Touch(_ context.Context, v desktop.TouchFrame) error {
	if len(v.Contacts) != 2 || v.Contacts[0].ID != 8 || v.Contacts[1].ID != 9 {
		return desktop.ErrInvalidContact
	}
	f.events <- "touch"
	return nil
}
func (f hostDigitizerFixture) Pen(_ context.Context, v desktop.PenEvent) error {
	f.events <- "pen"
	return nil
}
func (f hostDigitizerFixture) Input(_ context.Context, v desktop.Event) error {
	f.events <- "key"
	return nil
}
func TestHostDigitizerOrderedQueue(t *testing.T) {
	source := hostDigitizerFixture{newHostControlFixture(t), make(chan string, 8)}
	peer := serveHostPeer(t, 83, source, native.ServerConfig{AllowInput: true})
	b, e := NewClient(101, 1000, true, Options{Input: true})
	if e != nil {
		t.Fatal(e)
	}
	defer b.Close()
	pumpHost(t, peer, b, func() bool { return b.FrameInfo().Sequence == 1 })
	info, e := b.CopyFrame(make([]byte, 32*24*4))
	if e != nil {
		t.Fatal(e)
	}
	if e = b.BeginExtension(ExtensionRequest{Operation: "digitizer", Sequence: info.Sequence}, nil); e != nil {
		t.Fatal(e)
	}
	var result ExtensionResult
	pumpHost(t, peer, b, func() bool {
		v, e := b.TakeExtension()
		if e != nil {
			return false
		}
		result = v
		return true
	})
	var metadata struct {
		OK    bool
		Value native.DigitizerInfo
		Error string
	}
	if e = json.Unmarshal(result.Metadata, &metadata); e != nil || !metadata.OK {
		t.Fatal(e, string(result.Metadata))
	}
	g := metadata.Value.Geometry
	f := desktop.TouchFrame{Geometry: g, Contacts: []desktop.TouchContact{{ID: 8, Phase: desktop.ContactDown, Position: image.Pt(1, 2)}, {ID: 9, Phase: desktop.ContactDown, Position: image.Pt(4, 5)}}}
	if e = b.SendTouch(f); e != nil {
		t.Fatal(e)
	}
	f.Contacts[0].ID = 999 // queued frame owns its slice
	if e = b.SendInput(desktop.Event{Kind: desktop.Key, Keysym: 'a', Down: true}); e != nil {
		t.Fatal(e)
	}
	if e = b.SendPen(desktop.PenEvent{Geometry: g, ID: 5, Phase: desktop.ContactHover, Position: image.Pt(5, 6)}); e != nil {
		t.Fatal(e)
	}
	pumpHost(t, peer, b, func() bool { return len(source.events) == 3 })
	for _, want := range []string{"touch", "key", "pen"} {
		if got := <-source.events; got != want {
			t.Fatalf("want %s got %s", want, got)
		}
	}
}
