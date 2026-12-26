package scrcpy

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"testing"

	"github.com/VaalaCat/go-desktop/desktop"
)

type digitizerWire struct {
	bytes.Buffer
	closed bool
}

func (w *digitizerWire) Close() error { w.closed = true; return nil }
func TestDigitizerTouchWire(t *testing.T) {
	ctx := context.Background()
	w := &digitizerWire{}
	c, e := OpenControl(w, Version)
	if e != nil {
		t.Fatal(e)
	}
	d, e := NewDigitizer(c)
	if e != nil {
		t.Fatal(e)
	}
	s := Session{Generation: 1, Size: image.Pt(200, 100)}
	if e = d.UpdateSession(s); e != nil {
		t.Fatal(e)
	}
	g, e := d.InputGeometry(ctx)
	if e != nil {
		t.Fatal(e)
	}
	contact := func(id uint32, p desktop.ContactPhase, x, y int) desktop.TouchContact {
		return desktop.TouchContact{ID: id, Phase: p, Position: image.Pt(x, y), HasPressure: true, Pressure: 32768}
	}
	send := func(cs ...desktop.TouchContact) {
		t.Helper()
		if e := d.Touch(ctx, desktop.TouchFrame{Geometry: g, Contacts: cs}); e != nil {
			t.Fatal(e)
		}
	}
	send(contact(9, desktop.ContactDown, 10, 20), contact(44, desktop.ContactDown, 30, 40))
	send(contact(44, desktop.ContactMove, 33, 44), contact(9, desktop.ContactMove, 11, 22))
	send(contact(44, desktop.ContactUp, 0, 0))
	if len(d.active) != 1 || d.active[9].Position != image.Pt(11, 22) {
		t.Fatal(d.active)
	}
	if e = d.ResetInput(ctx); e != nil {
		t.Fatal(e)
	}
	if len(d.active) != 0 {
		t.Fatal(d.active)
	}
	data := w.Bytes()
	if len(data) != 32*6 {
		t.Fatal(len(data))
	}
	wantIDs := []uint64{9, 44, 44, 9, 44, 9}
	wantActions := []byte{0, 0, 2, 2, 1, 1}
	for i, id := range wantIDs {
		b := data[i*32 : (i+1)*32]
		if b[0] != 2 || b[1] != wantActions[i] || binary.BigEndian.Uint64(b[2:]) != id || binary.BigEndian.Uint16(b[18:]) != 200 || binary.BigEndian.Uint16(b[20:]) != 100 {
			t.Fatalf("bad packet %d: %x", i, b)
		}
		if i < 4 && binary.BigEndian.Uint16(b[22:]) != 32768 {
			t.Fatal("wrong pressure")
		}
		if i >= 4 && binary.BigEndian.Uint16(b[22:]) != 0 {
			t.Fatal("up pressure")
		}
	}
	if e = d.UpdateSession(Session{Generation: 2, Size: s.Size}); e != nil {
		t.Fatal(e)
	}
	if e = d.Touch(ctx, desktop.TouchFrame{Geometry: g, Contacts: []desktop.TouchContact{contact(9, desktop.ContactDown, 1, 2)}}); !errors.Is(e, desktop.ErrStaleInputGeometry) {
		t.Fatal(e)
	}
	g, e = d.InputGeometry(ctx)
	if e != nil {
		t.Fatal(e)
	}
	send(contact(9, desktop.ContactDown, 1, 2))
	if e = d.UpdateSession(Session{Generation: 3, Size: s.Size}); !errors.Is(e, desktop.ErrStaleInputGeometry) || !w.closed {
		t.Fatal(e, w.closed)
	}
}
