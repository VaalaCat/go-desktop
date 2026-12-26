package integration_test

import (
	"context"
	"errors"
	"fmt"
	"image"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/desktop/engine"
	"github.com/VaalaCat/go-desktop/protocol/rdp/client"
	"github.com/VaalaCat/go-desktop/protocol/rdp/server"
)

func TestClassicRemoteAppSDK(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	meta := desktop.Target{Ref: desktop.TargetRef{Kind: desktop.TargetWindow, ID: "go-remoteapp", Generation: 1}, Title: "编辑器", PixelSize: image.Pt(640, 360), Input: desktop.TargetInputCapabilities{Pointer: true, Keys: true}, InputScope: desktop.InputScopeWindow}
	p := &routedProviderFixture{targets: []desktop.Target{meta}, colors: map[desktop.TargetRef][3]byte{meta.Ref: {240, 20, 40}}, opened: make(chan *routedDesktopFixture, 4)}
	router, e := engine.NewTargetRouter(p, func(_ context.Context, identity string, _ desktop.TargetRef) (engine.TargetGrant, error) {
		if identity != "fixture" {
			return engine.TargetGrant{}, desktop.ErrTargetDenied
		}
		return engine.TargetGrant{Target: meta.Ref, AllowInput: true}, nil
	})
	if e != nil {
		t.Fatal(e)
	}
	tlsCfg, pin := cert(t)
	s, e := server.NewServer(server.ServerConfig{TLSConfig: tlsCfg, AllowInput: true, RemoteApp: &server.RemoteAppConfig{Alias: "||editor"}, Authorize: func(_ context.Context, ci *server.ConnInfo) error {
		if ci.User != "fixture" || ci.Password != "secret" {
			return fmt.Errorf("denied")
		}
		return nil
	}, Targets: &server.TargetRouting{Connector: router, Principal: func(_ context.Context, ci *server.ConnInfo) (string, desktop.TargetRef, error) {
		return ci.User, desktop.TargetRef{}, nil
	}}})
	if e != nil {
		t.Fatal(e)
	}
	ln, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer ln.Close()
	dial := func(alias, password string) (*client.RemoteAppClient, chan error, error) {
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
			return nil, done, e
		}
		cl, e := client.ConnectRemoteApp(ctx, raw, client.ClientConfig{Username: "fixture", Password: password, CertificateFingerprint: pin, Width: 1024, Height: 768}, alias)
		return cl, done, e
	}
	denied, done, e := dial("||editor", "wrong")
	if e == nil {
		denied.Close()
		t.Fatal("wrong password accepted")
	}
	<-done
	if len(p.opened) != 0 {
		t.Fatal("wrong password opened window")
	}
	bad, done, e := dial("||wrong", "secret")
	if e != nil {
		t.Fatal(e)
	}
	for {
		_, e = bad.ReadFrame(100 * time.Millisecond)
		if !errors.Is(e, client.ErrNoUpdate) {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("incorrect alias did not resolve")
		}
	}
	if e := bad.SendInput(1, desktop.Event{Kind: desktop.Key, Keysym: 0x61, Down: true}); !errors.Is(e, desktop.ErrTargetUnavailable) {
		t.Fatalf("denied alias input %v", e)
	}
	if e == nil || !strings.Contains(e.Error(), "alias rejected") {
		t.Fatalf("incorrect alias response %v", e)
	}
	_ = bad.Close()
	<-done
	// Authentication authorizes a source; wrong alias never enables pixels/input.
	deniedSource := <-p.opened
	if len(deniedSource.Events()) != 0 {
		t.Fatal("denied alias received input")
	}
	good, done, e := dial("||editor", "secret")
	if e != nil {
		t.Fatal(e)
	}
	defer good.Close()
	if e := good.SendInput(1, desktop.Event{Kind: desktop.Key, Keysym: 0x61, Down: true}); !errors.Is(e, desktop.ErrTargetUnavailable) {
		t.Fatalf("pre-window input %v", e)
	}
	var src *routedDesktopFixture
	select {
	case src = <-p.opened:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	read := func(want [3]byte) client.RemoteAppFrame {
		t.Helper()
		for {
			f, e := good.ReadFrame(100 * time.Millisecond)
			if errors.Is(e, client.ErrNoUpdate) {
				if ctx.Err() != nil {
					t.Fatal(ctx.Err())
				}
				continue
			}
			if e != nil {
				t.Fatal(e)
			}
			if f.Window.Title != "编辑器" || f.Frame.Buffer.Width != 640 || f.Frame.Buffer.Height != 360 {
				t.Fatalf("window %#v", f.Window)
			}
			v := f.Frame.Buffer.Row(100, 100, 1)
			if v[0] == want[2] && v[1] == want[1] && v[2] == want[0] {
				return f
			}
		}
	}
	f := read([3]byte{240, 20, 40})
	if e := good.SendInput(f.Window.ID+1, desktop.Event{Kind: desktop.Key, Keysym: 0x61, Down: true}); !errors.Is(e, desktop.ErrTargetUnavailable) {
		t.Fatalf("wrong window %v", e)
	}
	if e := good.SendInput(f.Window.ID, desktop.Event{Kind: desktop.Pointer, Position: image.Pt(640, 10)}); !errors.Is(e, desktop.ErrUnsupportedInput) {
		t.Fatalf("outside window %v", e)
	}
	if e := good.SendInput(f.Window.ID, desktop.Event{Kind: desktop.Key, Keysym: 0x61, Down: true}); e != nil {
		t.Fatal(e)
	}
	if e := good.SendInput(f.Window.ID, desktop.Event{Kind: desktop.Key, Keysym: 0x61, Down: false}); e != nil {
		t.Fatal(e)
	}
	for _, down := range []bool{true, false} {
		select {
		case ev := <-src.Events():
			if ev.Kind != desktop.Key || ev.Keysym != 0x61 || ev.Down != down {
				t.Fatalf("key %#v", ev)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if e := good.SendInput(f.Window.ID, desktop.Event{Kind: desktop.Pointer, Position: image.Pt(100, 100), Buttons: 1}); e != nil {
		t.Fatal(e)
	}
	pointerDown := false
	for !pointerDown {
		select {
		case ev := <-src.Events():
			pointerDown = ev.Kind == desktop.Pointer && ev.Position == image.Pt(100, 100) && ev.Buttons == 1
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if e := src.Publish(pattern([3]byte{19, 111, 99})); e != nil {
		t.Fatal(e)
	}
	read([3]byte{19, 111, 99})
	_ = good.Close()
	<-done
	t.Log("classic RAIL over real TLS: credential/alias refusal, window metadata and cropped exact frames, scoped keyboard/pointer and invalid window/coordinates rejected")
}
