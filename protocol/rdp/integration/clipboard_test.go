package integration_test

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/protocol/rdp/client"
	"github.com/VaalaCat/go-desktop/protocol/rdp/server"
	yard "github.com/tailscale/yardparty/rdp"
)

type fixtureClipboard struct {
	mu      sync.Mutex
	s       desktop.ClipboardSnapshot
	changed chan struct{}
}

func newFixtureClipboard() *fixtureClipboard {
	return &fixtureClipboard{s: desktop.ClipboardSnapshot{Sequence: 1}, changed: make(chan struct{})}
}
func (c *fixtureClipboard) ClipboardSnapshot(context.Context) (desktop.ClipboardSnapshot, <-chan struct{}, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return desktop.ClipboardSnapshot{Sequence: c.s.Sequence, Content: c.s.Content.Clone()}, c.changed, nil
}
func (c *fixtureClipboard) SetClipboard(_ context.Context, v desktop.ClipboardContent) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.s.Sequence++
	c.s.Content = v.Clone()
	close(c.changed)
	c.changed = make(chan struct{})
	return nil
}

func TestRealRDPTextClipboard(t *testing.T) { testRealClipboard(t, false) }
func TestRealRDPRichClipboard(t *testing.T) { testRealClipboard(t, true) }
func testRealClipboard(t *testing.T, rich bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	clip := newFixtureClipboard()
	desk, e := memory.New(gfxFixture(t, 1))
	if e != nil {
		t.Fatal(e)
	}
	defer desk.Close()
	tlsConfig, pin := cert(t)
	s, e := server.NewServer(server.ServerConfig{TLSConfig: tlsConfig, AllowImageClipboard: rich, Authorize: func(_ context.Context, ci *yard.ConnInfo) error {
		if ci.User != "fixture" || ci.Password != "test-only" {
			return errors.New("fixture auth rejected")
		}
		return nil
	}, Open: func(context.Context, *yard.ConnInfo) (desktop.Desktop, error) { return desk, nil }, TextClipboard: func(context.Context, *server.ConnInfo) (server.Clipboard, error) {
		return server.Clipboard{Source: clip, Sink: clip}, nil
	}})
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
		conn, e := ln.Accept()
		if e == nil {
			e = s.ServeConn(ctx, fragmentConn{conn})
		}
		done <- e
	}()
	conn, e := (&net.Dialer{}).DialContext(ctx, "tcp", ln.Addr().String())
	if e != nil {
		t.Fatal(e)
	}
	c, e := client.Connect(ctx, fragmentConn{conn}, client.ClientConfig{Username: "fixture", Password: "test-only", CertificateFingerprint: pin, Width: 640, Height: 360, EnableClipboard: true})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	pump := func() {
		t.Helper()
		if _, e := c.ReadFrame(50 * time.Millisecond); e != nil && !errors.Is(e, client.ErrNoUpdate) {
			t.Fatal(e)
		}
	}
	until := func(done func() bool) {
		t.Helper()
		for !done() {
			if ctx.Err() != nil {
				t.Fatal("test timeout")
			}
			pump()
		}
	}
	until(c.ClipboardReady)
	fromClient := "客户端 UTF-8 👋"
	if e = c.SetClipboard(desktop.ClipboardContent{Text: fromClient}); e != nil {
		t.Fatal(e)
	}
	until(func() bool { v, _, _ := clip.ClipboardSnapshot(ctx); return v.Content.Text == fromClient })
	fromServer := "服务端 中文 ✅"
	if e = clip.SetClipboard(ctx, desktop.ClipboardContent{Text: fromServer}); e != nil {
		t.Fatal(e)
	}
	var formats client.ClipboardFormats
	until(func() bool {
		formats, _, e = c.ClipboardFormats()
		if e != nil {
			t.Fatal(e)
		}
		return formats.Text
	})
	result, e := c.RequestClipboardText()
	if e != nil {
		t.Fatal(e)
	}
	var got client.ClipboardResult
	until(func() bool {
		select {
		case got = <-result:
			return true
		default:
			return false
		}
	})
	if got.Err != nil || got.Content.Text != fromServer || len(got.Content.PNG) != 0 {
		t.Fatalf("clipboard mismatch %+v", got)
	}
	if rich {
		mk := func(col color.NRGBA) []byte {
			img := image.NewNRGBA(image.Rect(0, 0, 12, 8))
			for y := 0; y < 8; y++ {
				for x := 0; x < 12; x++ {
					img.SetNRGBA(x, y, col)
				}
			}
			var b bytes.Buffer
			if err := png.Encode(&b, img); err != nil {
				t.Fatal(err)
			}
			return b.Bytes()
		}
		img1, img2 := mk(color.NRGBA{R: 22, G: 123, B: 200, A: 255}), mk(color.NRGBA{R: 240, G: 50, B: 35, A: 255})
		offer := desktop.ClipboardContent{Text: "图片与文字 👋", PNG: img1}
		if e = c.SetClipboard(offer); e != nil {
			t.Fatal(e)
		}
		until(func() bool {
			v, _, _ := clip.ClipboardSnapshot(ctx)
			return v.Content.Text == offer.Text && bytes.Equal(v.Content.PNG, img1)
		})
		back := desktop.ClipboardContent{Text: "服务端图片 ✅", PNG: img2}
		if e = clip.SetClipboard(ctx, back); e != nil {
			t.Fatal(e)
		}
		until(func() bool { formats, _, e = c.ClipboardFormats(); return e == nil && formats.Text && formats.Image })
		ch, e := c.RequestClipboard()
		if e != nil {
			t.Fatal(e)
		}
		var result client.ClipboardResult
		until(func() bool {
			select {
			case result = <-ch:
				return true
			default:
				return false
			}
		})
		if result.Err != nil || result.Content.Text != back.Text || !bytes.Equal(result.Content.PNG, img2) {
			t.Fatalf("rich result mismatch: text %q png %d error %v", result.Content.Text, len(result.Content.PNG), result.Err)
		}
		t.Log("PASS standard RDP PNG + Unicode clipboard in both directions")
	}
	c.Close()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("server did not close")
	}
	t.Log("PASS real RDP cliprdr bidirectional Unicode text on explicit fake host clipboard")
}
