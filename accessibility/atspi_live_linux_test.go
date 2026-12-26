//go:build linux

package accessibility

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Only the opt-in runner supplies a disposable GTK process PID and private bus.
func TestLiveGTK(t *testing.T) {
	addr, pidstr, out := os.Getenv("GO_DESKTOP_AX_SESSION"), os.Getenv("GO_DESKTOP_AX_PID"), os.Getenv("GO_DESKTOP_AX_OUTPUT")
	if addr == "" || pidstr == "" || out == "" {
		t.Skip("run testdata/run-gtk.sh on isolated Linux")
	}
	pid, e := strconv.ParseUint(pidstr, 10, 32)
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	conn, socket, e := connectLocal(ctx, addr)
	if e != nil {
		t.Fatal(e)
	}
	var busAddr string
	e = conn.Object("org.a11y.Bus", "/org/a11y/bus").CallWithContext(ctx, "org.a11y.Bus.GetAddress", 0).Store(&busAddr)
	socket.Close()
	conn.Close()
	if e != nil {
		t.Fatal(e)
	}
	conn, socket, e = connectLocal(ctx, busAddr)
	if e != nil {
		t.Fatal(e)
	}
	defer conn.Close()
	defer socket.Close()
	var s Session
	for ctx.Err() == nil && s == nil {
		var names []string
		if e = conn.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.ListNames", 0).Store(&names); e != nil {
			t.Fatal(e)
		}
		for _, name := range names {
			if !strings.HasPrefix(name, ":") {
				continue
			}
			var p uint32
			if conn.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.GetConnectionUnixProcessID", 0, name).Store(&p) != nil || p != uint32(pid) {
				continue
			}
			s, e = OpenATSPI(ctx, ATSPIOptions{Enable: true, AllowActions: true, AccessibilityBusAddress: busAddr, BusName: name, ObjectPath: "/org/a11y/atspi/accessible/root"})
			if e == nil {
				break
			}
		}
		if s == nil {
			time.Sleep(100 * time.Millisecond)
		}
	}
	if s == nil {
		t.Fatalf("fixture app did not register accessibility: %v", e)
	}
	defer s.Close()
	tree, e := s.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	var entry ElementRef
	for _, el := range tree.Elements {
		t.Logf("role=%q name=%q actions=%v", el.Role, el.Name, el.Actions)
		for _, a := range el.Actions {
			if a.Kind == SetText {
				entry = el.Ref
			}
		}
	}
	if entry == "" {
		t.Fatal("GTK entry not exposed")
	}
	expected := "go-desktop 无障碍 🐈"
	if e = s.Perform(ctx, entry, Action{Kind: SetText, Text: expected}); e != nil {
		t.Fatal(e)
	}
	tree, e = s.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	var apply ElementRef
	var click string
	for _, el := range tree.Elements {
		if el.Name == "Apply fixture" {
			for _, a := range el.Actions {
				if a.Kind == Invoke {
					apply = el.Ref
					click = a.Name
				}
			}
		}
	}
	if apply == "" {
		t.Fatal("GTK button not exposed")
	}
	if e = s.Perform(ctx, apply, Action{Kind: Invoke, Name: click}); e != nil {
		t.Fatal(e)
	}
	for ctx.Err() == nil {
		b, e := os.ReadFile(out)
		if e == nil {
			if string(b) != expected {
				t.Fatalf("GTK callback received %q", b)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("GTK button callback did not receive actual native entry content")
}
