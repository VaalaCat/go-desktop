package integration_test

import (
	"context"
	"errors"
	"fmt"
	"image"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/desktop/engine"
	"github.com/VaalaCat/go-desktop/protocol/rdp/client"
	"github.com/VaalaCat/go-desktop/protocol/rdp/server"
)

type routedDesktopFixture struct {
	*memory.Desktop
	meta desktop.Target
}

func (d *routedDesktopFixture) CurrentTarget(context.Context) (desktop.Target, error) {
	return d.meta, nil
}

type routedProviderFixture struct {
	targets []desktop.Target
	colors  map[desktop.TargetRef][3]byte
	opened  chan *routedDesktopFixture
}

func (p *routedProviderFixture) Capabilities(context.Context) (desktop.Capabilities, error) {
	return desktop.Capabilities{Capture: true, Input: true}, nil
}
func (p *routedProviderFixture) ListDisplays(context.Context) ([]desktop.Display, error) {
	return nil, nil
}
func (p *routedProviderFixture) Open(context.Context, desktop.Spec) (desktop.Desktop, error) {
	return nil, desktop.ErrUnsupportedTarget
}
func (p *routedProviderFixture) ListTargets(context.Context) ([]desktop.Target, error) {
	return p.targets, nil
}
func (p *routedProviderFixture) OpenTarget(ctx context.Context, ref desktop.TargetRef) (desktop.Desktop, error) {
	for _, m := range p.targets {
		if m.Ref == ref {
			d, e := memory.New(pattern(p.colors[ref]))
			if e != nil {
				return nil, e
			}
			v := &routedDesktopFixture{Desktop: d, meta: m}
			select {
			case p.opened <- v:
				return v, nil
			case <-ctx.Done():
				_ = v.Close()
				return nil, ctx.Err()
			}
		}
	}
	return nil, desktop.ErrTargetUnavailable
}
func TestAuthenticatedRDPTargetRouting(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	a := desktop.Target{Ref: desktop.TargetRef{Kind: desktop.TargetWindow, ID: "route-a", Generation: 1}, PixelSize: image.Pt(640, 360), Input: desktop.TargetInputCapabilities{Pointer: true, Keys: true}, InputScope: desktop.InputScopeWindow}
	b := a
	b.Ref.ID = "route-b"
	red, blue := [3]byte{240, 20, 40}, [3]byte{18, 40, 225}
	p := &routedProviderFixture{targets: []desktop.Target{a, b}, colors: map[desktop.TargetRef][3]byte{a.Ref: red, b.Ref: blue}, opened: make(chan *routedDesktopFixture, 4)}
	var policy atomic.Int32
	router, e := engine.NewTargetRouter(p, func(_ context.Context, identity string, _ desktop.TargetRef) (engine.TargetGrant, error) {
		policy.Add(1)
		switch identity {
		case "alice":
			return engine.TargetGrant{Target: a.Ref, AllowInput: true}, nil
		case "bob":
			return engine.TargetGrant{Target: b.Ref, AllowInput: true}, nil
		}
		return engine.TargetGrant{}, desktop.ErrTargetDenied
	})
	if e != nil {
		t.Fatal(e)
	}
	tlsCfg, pin := cert(t)
	cfg := server.ServerConfig{TLSConfig: tlsCfg, AllowInput: true, LosslessGFX: true, Authorize: func(_ context.Context, ci *server.ConnInfo) error {
		if ci.User == "alice" && ci.Password == "alice-pass-test" || ci.User == "bob" && ci.Password == "bob-pass-test" {
			return nil
		}
		return fmt.Errorf("test credentials rejected")
	}, Targets: &server.TargetRouting{Connector: router, Principal: func(_ context.Context, ci *server.ConnInfo) (string, desktop.TargetRef, error) {
		return ci.User, desktop.TargetRef{}, nil
	}}}
	s, e := server.NewServer(cfg)
	if e != nil {
		t.Fatal(e)
	}
	ln, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer ln.Close()
	dial := func(user, password string) (*client.Client, chan error, error) {
		t.Helper()
		done := make(chan error, 1)
		go func() {
			c, e := ln.Accept()
			if e == nil {
				e = s.ServeConn(ctx, c)
			}
			done <- e
		}()
		raw, e := (&net.Dialer{}).DialContext(ctx, "tcp", ln.Addr().String())
		if e != nil {
			t.Fatal(e)
		}
		cl, e := client.Connect(ctx, raw, client.ClientConfig{Username: user, Password: password, CertificateFingerprint: pin, Width: 640, Height: 360})
		if e != nil {
			_ = raw.Close()
		}
		return cl, done, e
	}
	if cl, done, e := dial("alice", "wrong-password"); e == nil {
		if cl != nil {
			_ = cl.Close()
		}
		<-done
		t.Fatal("RDP accepted wrong credentials")
	} else {
		<-done
	}
	if policy.Load() != 0 || len(p.opened) != 0 {
		t.Fatal("authentication denial opened target")
	}
	alice, da, e := dial("alice", "alice-pass-test")
	if e != nil {
		t.Fatal(e)
	}
	defer alice.Close()
	bob, db, e := dial("bob", "bob-pass-test")
	if e != nil {
		t.Fatal(e)
	}
	defer bob.Close()
	sources := map[desktop.TargetRef]*routedDesktopFixture{}
	for i := 0; i < 2; i++ {
		select {
		case v := <-p.opened:
			sources[v.meta.Ref] = v
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	check := func(c *client.Client, col [3]byte) {
		t.Helper()
		for i := 0; i < 30; i++ {
			f, e := c.ReadFrame(100 * time.Millisecond)
			if errors.Is(e, client.ErrNoUpdate) {
				continue
			}
			if e != nil {
				t.Fatal(e)
			}
			px := f.Buffer.Row(130, 120, 1)
			if px[0] == col[2] && px[1] == col[1] && px[2] == col[0] {
				return
			}
		}
		t.Fatal("wrong RDP target pixels", col)
	}
	check(alice, red)
	check(bob, blue)
	for _, x := range []struct {
		c   *client.Client
		key uint32
		ref desktop.TargetRef
	}{{alice, 'a', a.Ref}, {bob, 'b', b.Ref}} {
		if e = x.c.SendInput(desktop.Event{Kind: desktop.Key, Keysym: x.key, Down: true}); e != nil {
			t.Fatal(e)
		}
		if e = x.c.SendInput(desktop.Event{Kind: desktop.Key, Keysym: x.key}); e != nil {
			t.Fatal(e)
		}
	}
	for _, x := range []struct {
		ref desktop.TargetRef
		key uint32
	}{{a.Ref, 'a'}, {b.Ref, 'b'}} {
		select {
		case ev := <-sources[x.ref].Events():
			if ev.Kind != desktop.Key || ev.Keysym != x.key || !ev.Down {
				t.Fatal("cross-routed RDP input", ev)
			}
		case <-ctx.Done():
			t.Fatal("independent RDP target controller did not receive input")
		}
	}
	_ = alice.Close()
	_ = bob.Close()
	<-da
	<-db
	t.Log("actual TLS RDP same listener: two credentials selected independent pixel/input sources, wrong password never opened source")
}
