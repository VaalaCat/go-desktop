//go:build linux && !android

package portal

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/godbus/dbus/v5"
)

func TestDBusUnicodeKeysymInjection(t *testing.T) {
	service, client := mockBus(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	handle := dbus.ObjectPath(string(objectPath) + "/session/mock/input")
	d := &controlled{captured: testCapture(), keys: make(map[keyEvent]bool)}
	d.session = &session{bus: client.Object(busName, objectPath), handle: handle}
	type event struct {
		sym   int32
		state uint32
	}
	var got []event
	var mu sync.Mutex
	notify := func(h dbus.ObjectPath, opts map[string]dbus.Variant, sym int32, state uint32) *dbus.Error {
		mu.Lock()
		defer mu.Unlock()
		if h != handle || len(opts) != 0 || state > 1 {
			return dbus.MakeFailedError(errors.New("invalid scoped key event"))
		}
		got = append(got, event{sym, state})
		return nil
	}
	if e := service.ExportMethodTable(map[string]any{"NotifyKeyboardKeysym": notify}, objectPath, ifaceRD); e != nil {
		t.Fatal(e)
	}
	if e := d.TypeText(ctx, "A中😀"); e != nil {
		t.Fatal(e)
	}
	if e := d.TypeText(ctx, "a\n"); !errors.Is(e, desktop.ErrUnsupportedInput) {
		t.Fatal(e)
	}
	want := []event{{0x41, 1}, {0x41, 0}, {0x01004e2d, 1}, {0x01004e2d, 0}, {0x0101f600, 1}, {0x0101f600, 0}}
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(got, want) || len(d.keys) != 0 {
		t.Fatalf("got=%#v want=%#v held=%v", got, want, d.keys)
	}
	t.Log("actual isolated D-Bus transport verified consent-session Unicode keysym press/release; mock compositor only, no real text commit claim")
}
