//go:build linux

package sessionbridge

import (
	"context"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/accessibility"
	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/session"
	"github.com/godbus/dbus/v5"
)

// Requires an explicitly test-owned GTK application and private accessibility
// bus. This does not discover or attach to any existing user desktop/bus.
func TestLiveGTKBridge(t *testing.T) {
	addr, pidStr, output := os.Getenv("GO_DESKTOP_AX_SESSION"), os.Getenv("GO_DESKTOP_AX_PID"), os.Getenv("GO_DESKTOP_AX_OUTPUT")
	if os.Getenv("GO_DESKTOP_AX_OWNED") != "1" || addr == "" || pidStr == "" || output == "" {
		t.Skip("run testdata/run-gtk-session.sh on isolated Linux")
	}
	if !strings.HasPrefix(addr, "unix:path=") {
		t.Fatal("requires private filesystem Unix socket")
	}
	pid, e := strconv.ParseUint(pidStr, 10, 32)
	if e != nil || pid == 0 {
		t.Fatal("invalid fixture PID")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	bus, e := dbus.Connect(addr)
	if e != nil {
		t.Fatal(e)
	}
	defer bus.Close()
	var a11y string
	if e = bus.Object("org.a11y.Bus", "/org/a11y/bus").CallWithContext(ctx, "org.a11y.Bus.GetAddress", 0).Store(&a11y); e != nil {
		t.Fatal(e)
	}
	if !strings.HasPrefix(a11y, "unix:") {
		t.Fatal("nonlocal accessibility bus")
	}
	ab, e := dbus.Connect(a11y)
	if e != nil {
		t.Fatal(e)
	}
	defer ab.Close()
	var native accessibility.Session
	for ctx.Err() == nil && native == nil {
		var names []string
		if e = ab.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.ListNames", 0).Store(&names); e != nil {
			t.Fatal(e)
		}
		for _, name := range names {
			if !strings.HasPrefix(name, ":") {
				continue
			}
			var p uint32
			if ab.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.GetConnectionUnixProcessID", 0, name).Store(&p) != nil || p != uint32(pid) {
				continue
			}
			native, e = accessibility.OpenATSPI(ctx, accessibility.ATSPIOptions{Enable: true, AllowActions: true, AccessibilityBusAddress: a11y, BusName: name, ObjectPath: "/org/a11y/atspi/accessible/root"})
			if e == nil {
				break
			}
		}
		if native == nil {
			time.Sleep(100 * time.Millisecond)
		}
	}
	if native == nil {
		t.Fatalf("private GTK app did not register: %v", e)
	}
	defer native.Close()
	// Inspect caller-owned native capability names only to construct the exact
	// fixture allowlist. Never grant a wildcard action to the remote peer.
	initial, e := native.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	var click string
	for _, n := range initial.Elements {
		if n.Name == "Apply fixture" {
			for _, a := range n.Actions {
				if a.Kind == accessibility.Invoke {
					click = a.Name
					break
				}
			}
		}
	}
	if click == "" {
		t.Fatal("fixture button not available")
	}
	endpoint, e := NewEndpoint(native, session.SemanticOptions{AllowInspection: true, AllowNames: true, AllowActions: []session.SemanticActionDescriptor{{Kind: session.SemanticSetText}, {Kind: session.SemanticInvoke, Name: click}}})
	if e != nil {
		t.Fatal(e)
	}
	b, _ := frame.New(16, 16, 0)
	d, _ := memory.New(b)
	defer d.Close()
	l, r := net.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- session.NewServer(d, session.ServerConfig{TrustedStream: true, Semantic: endpoint}).ServeConn(ctx, l)
	}()
	c, e := session.Connect(ctx, r, session.ClientConfig{TrustedStream: true, Requested: session.FeatureSemantic | session.FeatureSemanticActions})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	tree, e := c.SemanticSnapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	var entry session.SemanticRef
	for _, n := range tree.Nodes {
		for _, a := range n.Actions {
			if a.Kind == session.SemanticSetText {
				entry = n.Ref
			}
		}
	}
	if entry == "" {
		t.Fatal("remote fixture entry not exposed as visible/enabled semantic action")
	}
	want := "go-desktop Session 无障碍 🐈"
	if e = c.PerformSemantic(ctx, entry, session.SemanticAction{Kind: session.SemanticSetText, Text: want}); e != nil {
		t.Fatal(e)
	}
	tree, e = c.SemanticSnapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	var button session.SemanticRef
	for _, n := range tree.Nodes {
		if n.Name == "Apply fixture" {
			for _, a := range n.Actions {
				if a.Kind == session.SemanticInvoke && a.Name == click {
					button = n.Ref
				}
			}
		}
	}
	if button == "" {
		t.Fatal("remote fixture button not exposed")
	}
	if e = c.PerformSemantic(ctx, button, session.SemanticAction{Kind: session.SemanticInvoke, Name: click}); e != nil {
		t.Fatal(e)
	}
	for ctx.Err() == nil {
		if data, err := os.ReadFile(output); err == nil {
			if string(data) != want {
				t.Fatalf("actual GTK callback mismatch %q", data)
			}
			c.Close()
			select {
			case <-done:
			case <-ctx.Done():
				t.Fatal("server did not stop")
			}
			t.Log("PASS actual scoped GTK AT-SPI → accessibility.Session → sessionbridge → negotiated Session semantic set-text/invoke; callback exact Unicode")
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("actual GTK callback absent")
}
