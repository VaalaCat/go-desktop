package integration_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/protocol/rdp/client"
	yard "github.com/tailscale/yardparty/rdp"
)

type wireFixture struct{ f *yard.Frame }

func (f *wireFixture) Capture() (*yard.Frame, error) { return f.f, nil }
func (f *wireFixture) Key(yard.KeyEvent)             {}
func (f *wireFixture) Mouse(yard.MouseEvent)         {}
func (f *wireFixture) SyncToggles(uint32)            {}
func (f *wireFixture) Close() error                  { return nil }

// Yardparty logs the advertised capability versions after decoding the actual
// RDP DVC packet. It negotiates AVC-disabled GFX10, so the supplied H264
// decoder must *not* be opened and the planar frame must remain lossless.
func TestRealRDPAVCOfferLosslessFallback(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	b := gfxFixture(t, 1)
	desk := &wireFixture{f: &yard.Frame{Width: b.Width, Height: b.Height, Stride: b.Stride, Pix: b.Pix}}
	tlsConfig, pin := cert(t)
	offers := make(chan string, 4)
	s := &yard.Server{TLSConfig: tlsConfig, Experiment: "noprog", Verbose: true, Logf: func(f string, a ...any) {
		if strings.Contains(f, "gfx: client offers versions") {
			select {
			case offers <- fmt.Sprintf(f, a...):
			default:
			}
		}
	}, NewSession: func(ci *yard.ConnInfo) (yard.Desktop, error) {
		if ci.User != "fixture" || ci.Password != "test-only" {
			return nil, errors.New("fixture auth rejected")
		}
		return desk, nil
	}}
	ln, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer ln.Close()
	done := make(chan error, 1)
	go func() {
		conn, e := ln.Accept()
		if e == nil {
			e = s.ServeConn(fragmentConn{conn})
		}
		done <- e
	}()
	conn, e := (&net.Dialer{}).DialContext(ctx, "tcp", ln.Addr().String())
	if e != nil {
		t.Fatal(e)
	}
	var calls atomic.Int32
	c, e := client.Connect(ctx, fragmentConn{conn}, client.ClientConfig{Username: "fixture", Password: "test-only", CertificateFingerprint: pin, EnableGFX: true, Width: b.Width, Height: b.Height, H264Decoder: func(context.Context) (h264.YCbCrDecoder, error) {
		calls.Add(1)
		return nil, errors.New("the fixture server must negotiate non-AVC fallback")
	}})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	var exact bool
	for ctx.Err() == nil {
		f, e := c.ReadFrame(100 * time.Millisecond)
		if errors.Is(e, client.ErrNoUpdate) {
			continue
		}
		if e != nil {
			t.Fatal(e)
		}
		if c.GFXActive() && bytes.Equal(b.Pix, f.Buffer.Pix) {
			exact = true
			break
		}
	}
	if !exact || calls.Load() != 0 || c.GFXVideoUpdates() != 0 {
		t.Fatal("lossless fallback not observed")
	}
	select {
	case log := <-offers:
		if !strings.Contains(log, "0xa0002") {
			t.Fatalf("missing actual GFX10 AVC capability: %s", log)
		} else {
			t.Log(log)
		}
	case <-ctx.Done():
		t.Fatal("no actual GFX capability advertisement")
	}
	c.Close()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("server did not close")
	}
	t.Log("PASS actual RDP GFX10 capability offer + AVC-disabled lossless fallback, decoder unopened")
}
