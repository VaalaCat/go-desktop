//go:build linux && !android

package godesktop

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/wayland/portal"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/godbus/dbus/v5"
)

func TestPortalNativeSelection(t *testing.T) {
	ctx := context.Background()
	for _, desktopName := range []string{"GNOME", "KDE", "ubuntu:GNOME"} {
		t.Setenv("XDG_SESSION_TYPE", "wayland")
		t.Setenv("XDG_CURRENT_DESKTOP", desktopName)
		// Deliberately invalid direct socket. Desktop routing must choose Portal
		// without opening this socket, and must not synthesize a screen inventory.
		t.Setenv("WAYLAND_DISPLAY", "definitely-not-a-compositor")
		_, p, e := resolve(ctx, nil)
		if e != nil {
			t.Fatal(e)
		}
		if _, ok := p.(*portal.Provider); !ok {
			t.Fatalf("%s selected %T", desktopName, p)
		}
		if ds, e := Displays(ctx); !errors.Is(e, desktop.ErrDisplaySelectionRequired) || len(ds) != 0 {
			t.Fatal(ds, e)
		}
	}
	_, p, e := resolve(ctx, []Option{WithBackend("portal"), WithManagedVirtualDisplay(), WithSeparateCursor()})
	if e != nil {
		t.Fatal(e)
	}
	if _, ok := p.(*portal.Provider); !ok {
		t.Fatalf("explicit Portal selected %T", p)
	}
	for _, opts := range [][]Option{
		{WithBackend("portal"), WithResize()},
		{WithBackend("portal"), WithNativeSurfaces()},
		{WithBackend("portal"), WithVirtualDisplay(800, 600)},
		{WithBackend("portal"), WithDisplay("arbitrary")},
		{WithBackend("wayland"), WithSeparateCursor()},
	} {
		if _, _, e = resolve(ctx, opts); e == nil {
			t.Fatalf("accepted incompatible Portal/direct option")
		}
	}
}

// A private loopback D-Bus peer performs the actual binary message encoding,
// authentication and portal request/response exchange without accessing any
// user desktop/bus. The mock denies Start and observes Session.Close.
func portalDenyPeer(conn net.Conn, virtual bool) error {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	reader := bufio.NewReader(conn)
	b, e := reader.ReadByte()
	if e != nil || b != 0 {
		return fmt.Errorf("bad DBus auth prefix: %x %v", b, e)
	}
	line, e := reader.ReadString('\n')
	if e != nil || strings.TrimSpace(line) != "AUTH" {
		return fmt.Errorf("bad AUTH: %q %v", line, e)
	}
	if _, e = io.WriteString(conn, "REJECTED EXTERNAL\r\n"); e != nil {
		return e
	}
	line, e = reader.ReadString('\n')
	if e != nil || !strings.HasPrefix(strings.TrimSpace(line), "AUTH EXTERNAL") {
		return fmt.Errorf("bad EXTERNAL: %q %v", line, e)
	}
	if _, e = io.WriteString(conn, "OK 1234567890abcdef1234567890abcdef\r\n"); e != nil {
		return e
	}
	line, e = reader.ReadString('\n')
	if e != nil || strings.TrimSpace(line) != "BEGIN" {
		return fmt.Errorf("bad BEGIN: %q %v", line, e)
	}
	serial := uint32(0)
	send := func(m *dbus.Message) error {
		serial++
		if len(m.Body) > 0 {
			m.Headers[dbus.FieldSignature] = dbus.MakeVariant(dbus.SignatureOf(m.Body...))
		}
		var b bytes.Buffer
		if e := m.EncodeTo(&b, binary.LittleEndian); e != nil {
			return e
		}
		wire := b.Bytes()
		binary.LittleEndian.PutUint32(wire[8:12], serial)
		_, e := conn.Write(wire)
		return e
	}
	const name = "org.freedesktop.portal.Desktop"
	const path = "/org/freedesktop/portal/desktop"
	const handle = dbus.ObjectPath(path + "/session/1_1/mock")
	stages := 0
	for {
		m, e := dbus.DecodeMessage(reader)
		if e != nil {
			return e
		}
		member, _ := m.Headers[dbus.FieldMember].Value().(string)
		iface, _ := m.Headers[dbus.FieldInterface].Value().(string)
		reply := func(body ...any) error {
			return send(&dbus.Message{Type: dbus.TypeMethodReply, Headers: map[dbus.HeaderField]dbus.Variant{dbus.FieldReplySerial: dbus.MakeVariant(m.Serial())}, Body: body})
		}
		respond := func(resultCode uint32, props map[string]dbus.Variant) error {
			opts, ok := m.Body[len(m.Body)-1].(map[string]dbus.Variant)
			if !ok {
				return fmt.Errorf("bad request options")
			}
			tok, _ := opts["handle_token"].Value().(string)
			if tok == "" {
				return fmt.Errorf("missing request token")
			}
			request := dbus.ObjectPath(path + "/request/1_1/" + tok)
			if e := reply(request); e != nil {
				return e
			}
			return send(&dbus.Message{Type: dbus.TypeSignal, Headers: map[dbus.HeaderField]dbus.Variant{
				dbus.FieldPath: dbus.MakeVariant(request), dbus.FieldInterface: dbus.MakeVariant(name + ".Request"), dbus.FieldMember: dbus.MakeVariant("Response"), dbus.FieldSender: dbus.MakeVariant(":1.9"),
			}, Body: []any{resultCode, props}})
		}
		switch member {
		case "Hello":
			if e = reply(":1.1"); e != nil {
				return e
			}
		case "AddMatch":
			if e = reply(); e != nil {
				return e
			}
		case "Get":
			if iface != "org.freedesktop.DBus.Properties" || len(m.Body) != 2 {
				return fmt.Errorf("bad property call")
			}
			value := uint32(0)
			switch m.Body[1] {
			case "AvailableSourceTypes":
				value = 5
			case "AvailableCursorModes":
				value = 7
			default:
				return fmt.Errorf("unexpected property %v", m.Body)
			}
			if e = reply(dbus.MakeVariant(value)); e != nil {
				return e
			}
		case "CreateSession":
			if iface != name+".ScreenCast" || stages != 0 {
				return fmt.Errorf("bad session creation")
			}
			stages++
			if e = respond(0, map[string]dbus.Variant{"session_handle": dbus.MakeVariant(handle)}); e != nil {
				return e
			}
		case "SelectSources":
			if stages != 1 {
				return fmt.Errorf("bad SelectSources")
			}
			opts, ok := m.Body[1].(map[string]dbus.Variant)
			if !ok {
				return fmt.Errorf("bad SelectSources options")
			}
			wanted := uint32(1)
			if virtual {
				wanted = 4
			}
			if opts["types"].Value() != wanted || opts["cursor_mode"].Value() != uint32(4) || opts["multiple"].Value() != false {
				return fmt.Errorf("bad portal selection: %v", opts)
			}
			stages++
			if e = respond(0, map[string]dbus.Variant{}); e != nil {
				return e
			}
		case "Start":
			if stages != 2 {
				return fmt.Errorf("bad Start")
			}
			stages++
			if e = respond(1, map[string]dbus.Variant{}); e != nil {
				return e
			}
		case "Close":
			if stages != 3 || iface != name+".Session" || m.Headers[dbus.FieldPath].Value() != handle {
				return fmt.Errorf("bad Close")
			}
			return reply()
		default:
			return fmt.Errorf("unexpected method %s.%s", iface, member)
		}
	}
}
func TestNativePortalConsentDeniedNoFallback(t *testing.T) {
	for _, virtual := range []bool{false, true} {
		t.Run(fmt.Sprint("virtual=", virtual), func(t *testing.T) {
			listener, e := net.Listen("tcp", "127.0.0.1:0")
			if e != nil {
				t.Skipf("isolated loopback fixture unavailable: %v", e)
			}
			defer listener.Close()
			address := listener.Addr().(*net.TCPAddr)
			t.Setenv("DBUS_SESSION_BUS_ADDRESS", fmt.Sprintf("tcp:host=127.0.0.1,port=%d", address.Port))
			t.Setenv("XDG_SESSION_TYPE", "wayland")
			t.Setenv("XDG_CURRENT_DESKTOP", "GNOME")
			t.Setenv("WAYLAND_DISPLAY", "definitely-not-a-compositor")
			done := make(chan error, 1)
			go func() {
				c, e := listener.Accept()
				if e == nil {
					e = portalDenyPeer(c, virtual)
				}
				done <- e
			}()
			opts := []Option{WithSeparateCursor()}
			if virtual {
				opts = append(opts, WithManagedVirtualDisplay())
			}
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			s, e := Open(ctx, opts...)
			if s != nil {
				s.Close()
				t.Fatal("denied selection opened a capture")
			}
			if e == nil || !strings.Contains(e.Error(), "user canceled selection") {
				t.Fatalf("denial not preserved: %v", e)
			}
			select {
			case e := <-done:
				if e != nil {
					t.Fatal(e)
				}
			case <-ctx.Done():
				t.Fatal("portal session close not observed")
			}
		})
	}
}

func TestSDKOptionalPortalSelection(t *testing.T) {
	path := t.TempDir() + "/restore-token"
	_, p, err := resolve(t.Context(), []Option{WithBackend("portal"), WithResize(), WithSeparateCursor(), WithClipboard(), WithOptionalCapabilities(), WithPortalRestoreTokenPath(path)})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := p.(*portal.Provider); !ok {
		t.Fatalf("provider=%T", p)
	}
}
