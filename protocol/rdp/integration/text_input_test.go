package integration_test

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/protocol/rdp/client"
	"github.com/VaalaCat/go-desktop/protocol/rdp/server"
	yard "github.com/tailscale/yardparty/rdp"
)

type textDesktop struct {
	*memory.Desktop
	typed chan string
}

func (d *textDesktop) TypeText(ctx context.Context, text string) error {
	select {
	case d.typed <- text:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func TestRealRDPDirectUnicodeText(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	base, e := memory.New(gfxFixture(t, 1))
	if e != nil {
		t.Fatal(e)
	}
	d := &textDesktop{Desktop: base, typed: make(chan string, 32)}
	tlsCfg, pin := cert(t)
	s, e := server.NewServer(server.ServerConfig{TLSConfig: tlsCfg, AllowInput: true, Authorize: func(_ context.Context, ci *yard.ConnInfo) error {
		if ci.User != "fixture" || ci.Password != "test-only" {
			return errors.New("fixture auth rejected")
		}
		return nil
	}, Open: func(context.Context, *yard.ConnInfo) (desktop.Desktop, error) { return d, nil }})
	if e != nil {
		t.Fatal(e)
	}
	ln, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer ln.Close()
	done := make(chan error, 1)
	go func() {
		c, e := ln.Accept()
		if e == nil {
			e = s.ServeConn(ctx, fragmentConn{c})
		}
		done <- e
	}()
	raw, e := (&net.Dialer{}).DialContext(ctx, "tcp", ln.Addr().String())
	if e != nil {
		t.Fatal(e)
	}
	c, e := client.Connect(ctx, fragmentConn{raw}, client.ClientConfig{Username: "fixture", Password: "test-only", CertificateFingerprint: pin, Width: 640, Height: 360})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	if err := c.TypeText(ctx, string([]byte{0xff})); !errors.Is(err, desktop.ErrUnsupportedInput) {
		t.Fatalf("invalid text: %v", err)
	}
	const want = "中文🙂𠮷A"
	if e = c.TypeText(ctx, want); e != nil {
		t.Fatal(e)
	}
	got := ""
	for range want {
		select {
		case ch := <-d.typed:
			got += ch
		case <-ctx.Done():
			t.Fatalf("typed %q", got)
		}
	}
	if got != want {
		t.Fatalf("typed %q wanted %q", got, want)
	}
	select {
	case event := <-d.Events():
		t.Fatalf("text unexpectedly used keysym or clipboard fallback: %+v", event)
	default:
	}
	c.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("session did not close")
	}
	t.Log("PASS actual RDP Unicode events → full Chinese and supplementary Unicode scalars via native TextSink contract, no clipboard")
}
