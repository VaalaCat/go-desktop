//go:build linux && !android

package portal

import (
	"context"
	"errors"
	"image"
	"sync"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/godbus/dbus/v5"
)

func TestDBusNativeTouchContacts(t *testing.T) {
	service, client := mockBus(t)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	handle := dbus.ObjectPath(string(objectPath) + "/session/mock/touch")
	d := &controlled{captured: testCapture()}
	d.session = &session{bus: client.Object(busName, objectPath), handle: handle, touchGranted: true}
	d.size, d.logical, d.node, d.geometryRevision = image.Pt(200, 100), image.Pt(100, 50), 42, 1
	type pt struct{ x, y float64 }
	active := map[uint32]pt{}
	var mu sync.Mutex
	var rejectUp bool
	update := func(down bool, h dbus.ObjectPath, _ map[string]dbus.Variant, node, slot uint32, x, y float64) *dbus.Error {
		mu.Lock()
		defer mu.Unlock()
		_, ok := active[slot]
		if h != handle || node != 42 || down == ok {
			return dbus.MakeFailedError(errors.New("invalid touch lifecycle"))
		}
		active[slot] = pt{x, y}
		return nil
	}
	up := func(h dbus.ObjectPath, _ map[string]dbus.Variant, slot uint32) *dbus.Error {
		mu.Lock()
		defer mu.Unlock()
		if h != handle || rejectUp {
			return dbus.MakeFailedError(errors.New("failed touch release"))
		}
		if _, ok := active[slot]; !ok {
			return dbus.MakeFailedError(errors.New("missing slot"))
		}
		delete(active, slot)
		return nil
	}
	if e := service.ExportMethodTable(map[string]any{
		"NotifyTouchDown": func(h dbus.ObjectPath, o map[string]dbus.Variant, n, s uint32, x, y float64) *dbus.Error {
			return update(true, h, o, n, s, x, y)
		},
		"NotifyTouchMotion": func(h dbus.ObjectPath, o map[string]dbus.Variant, n, s uint32, x, y float64) *dbus.Error {
			return update(false, h, o, n, s, x, y)
		},
		"NotifyTouchUp": up,
	}, objectPath, ifaceRD); e != nil {
		t.Fatal(e)
	}
	g, e := d.InputGeometry(ctx)
	if e != nil {
		t.Fatal(e)
	}
	send := func(cs ...desktop.TouchContact) {
		t.Helper()
		if e := d.Touch(ctx, desktop.TouchFrame{Geometry: g, Contacts: cs}); e != nil {
			t.Fatal(e)
		}
	}
	c := func(id uint32, p desktop.ContactPhase, x, y int) desktop.TouchContact {
		return desktop.TouchContact{ID: id, Phase: p, Position: image.Pt(x, y)}
	}
	send(c(101, desktop.ContactDown, 20, 40), c(202, desktop.ContactDown, 40, 60))
	mu.Lock()
	if len(active) != 2 || active[0] != (pt{10, 20}) || active[1] != (pt{20, 30}) {
		t.Fatal(active)
	}
	mu.Unlock()
	send(c(101, desktop.ContactMove, 60, 80), c(202, desktop.ContactMove, 80, 40))
	send(c(101, desktop.ContactUp, 60, 80))
	mu.Lock()
	if len(active) != 1 || active[1] != (pt{40, 20}) {
		t.Fatal(active)
	}
	mu.Unlock()
	if e := d.ResetInput(ctx); e != nil {
		t.Fatal(e)
	}
	mu.Lock()
	if len(active) != 0 {
		t.Fatal(active)
	}
	mu.Unlock()
	d.mu.Lock()
	d.geometryRevision++
	d.mu.Unlock()
	if e := d.Touch(ctx, desktop.TouchFrame{Geometry: g, Contacts: []desktop.TouchContact{c(303, desktop.ContactDown, 2, 2)}}); !errors.Is(e, desktop.ErrStaleInputGeometry) {
		t.Fatal(e)
	}
	d.session.touchGranted = false
	if _, e := d.InputGeometry(ctx); !errors.Is(e, desktop.ErrUnsupportedInput) {
		t.Fatal(e)
	}
	d.session.touchGranted = true
	g, e = d.InputGeometry(ctx)
	if e != nil {
		t.Fatal(e)
	}
	send(c(404, desktop.ContactDown, 2, 2))
	mu.Lock()
	rejectUp = true
	mu.Unlock()
	if e = d.ResetInput(ctx); e == nil {
		t.Fatal("uncertain release reported success")
	}
	select {
	case <-d.failed:
	default:
		t.Fatal("uncertain release did not revoke input session")
	}
	t.Log("real isolated D-Bus wire, mock Portal compositor observed independent native touch slots; no physical compositor claim")
}
