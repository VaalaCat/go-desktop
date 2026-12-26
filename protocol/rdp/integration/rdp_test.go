package integration_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/rdp/client"
	"github.com/VaalaCat/go-desktop/protocol/rdp/server"
	yard "github.com/tailscale/yardparty/rdp"
	"image"
	"image/png"
	"math/big"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func cert(t *testing.T) (*tls.Config, string) {
	t.Helper()
	k, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	c := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "go-desktop isolated fixture"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	raw, e := x509.CreateCertificate(rand.Reader, c, c, &k.PublicKey, k)
	if e != nil {
		t.Fatal(e)
	}
	sum := sha256.Sum256(raw)
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{raw}, PrivateKey: k}}}, hex.EncodeToString(sum[:])
}
func pattern(col [3]byte) *frame.Buffer {
	b, _ := frame.New(640, 360, 0)
	for y := 0; y < b.Height; y++ {
		for x := 0; x < b.Width; x++ {
			p := b.Row(y, x, 1)
			v := [3]byte{16, 35, 54}
			if x > 30 && x < 610 && y > 30 && y < 330 {
				v = [3]byte{236, 244, 250}
			}
			if x > 80 && x < 280 && y > 90 && y < 230 {
				v = col
			}
			if x > 350 && x < 560 && y > 80 && y < 280 {
				v = [3]byte{197, 220, 238}
			}
			p[0], p[1], p[2], p[3] = v[2], v[1], v[0], 255
		}
	}
	return b
}

type fragmentConn struct{ net.Conn }

func (c fragmentConn) Read(p []byte) (int, error) { return c.Conn.Read(p[:min(257, len(p))]) }
func (c fragmentConn) Write(p []byte) (int, error) {
	n := 0
	for n < len(p) {
		k, e := c.Conn.Write(p[n:min(n+149, len(p))])
		n += k
		if e != nil {
			return n, e
		}
	}
	return n, nil
}
func TestRealRDPSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	blue, green := [3]byte{32, 70, 107}, [3]byte{19, 111, 99}
	d, _ := memory.New(pattern(blue))
	defer d.Close()
	tlsCfg, pin := cert(t)
	s, e := server.NewServer(server.ServerConfig{TLSConfig: tlsCfg, Authorize: func(_ context.Context, ci *yard.ConnInfo) error {
		if ci.User != "fixture" || ci.Password != "test-only" {
			return fmt.Errorf("fixture auth rejected")
		}
		return nil
	}, Open: func(context.Context, *yard.ConnInfo) (desktop.Desktop, error) { return d, nil }, AllowInput: true})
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
	get := func(want [3]byte) *frame.Buffer {
		t.Helper()
		for i := 0; i < 50; i++ {
			f, e := c.ReadFrame(150 * time.Millisecond)
			if errors.Is(e, client.ErrNoUpdate) {
				continue
			}
			if e != nil {
				t.Fatal(e)
			}
			if f.Buffer.Bounds().Dx() != 640 || f.Buffer.Bounds().Dy() != 360 {
				t.Fatal(f.Buffer.Bounds())
			}
			p := f.Buffer.Row(130, 120, 1)
			if p[2] == want[0] && p[1] == want[1] && p[0] == want[2] {
				return f.Buffer
			}
		}
		t.Fatal("never received expected RDP pixel", want)
		return nil
	}
	_ = get(blue)
	if e = d.Publish(pattern(green)); e != nil {
		t.Fatal(e)
	}
	last := get(green)
	for _, ev := range []desktop.Event{{Kind: desktop.Key, Keysym: 'a', Down: true}, {Kind: desktop.Key, Keysym: 'a', Down: false}, {Kind: desktop.Pointer, Position: image.Pt(80, 90), Buttons: 1}, {Kind: desktop.Pointer, Position: image.Pt(80, 90), Buttons: 0}} {
		if e = c.SendInput(ev); e != nil {
			t.Fatal(e)
		}
	}
	var kd, ku, md, mu bool
	for !(kd && ku && md && mu) {
		select {
		case <-ctx.Done():
			t.Fatal("missing input events", kd, ku, md, mu)
		case ev := <-d.Events():
			switch ev.Kind {
			case desktop.Key:
				if ev.Keysym == 'a' {
					if ev.Down {
						kd = true
					} else {
						ku = true
					}
				}
			case desktop.Pointer:
				if ev.Position == image.Pt(80, 90) {
					if ev.Buttons == 1 {
						md = true
					} else if md && ev.Buttons == 0 {
						mu = true
					}
				}
			}
		}
	}
	t.Log("PASS RDP TLS certificate pin + explicit auth, 640x360 native SDK frame change, key/pointer down/up over fragmented caller stream")
	if name := os.Getenv("GO_DESKTOP_RDP_SCREENSHOT"); name != "" {
		im := image.NewNRGBA(last.Bounds())
		for y := 0; y < last.Height; y++ {
			for x := 0; x < last.Width; x++ {
				p := last.Row(y, x, 1)
				i := y*im.Stride + x*4
				im.Pix[i], im.Pix[i+1], im.Pix[i+2], im.Pix[i+3] = p[2], p[1], p[0], 255
			}
		}
		f, e := os.Create(name)
		if e != nil {
			t.Fatal(e)
		}
		if e = png.Encode(f, im); e != nil {
			t.Fatal(e)
		}
		f.Close()
	}
	c.Close()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("RDP server did not close")
	}
}
func TestRequiresPinAndServerAuth(t *testing.T) {
	if _, e := server.NewServer(server.ServerConfig{}); e == nil {
		t.Fatal("accepted implicit authorization")
	}
	a, b := net.Pipe()
	defer b.Close()
	if _, e := client.Connect(context.Background(), a, client.ClientConfig{}); e == nil {
		t.Fatal("accepted unpinned peer")
	}
}

func TestWrongCertificateDoesNotReachAuth(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	tlsCfg, _ := cert(t)
	var called atomic.Bool
	s, e := server.NewServer(server.ServerConfig{TLSConfig: tlsCfg, Authorize: func(context.Context, *yard.ConnInfo) error { called.Store(true); return errors.New("unexpected auth") }, Open: func(context.Context, *yard.ConnInfo) (desktop.Desktop, error) {
		return nil, errors.New("unexpected open")
	}})
	if e != nil {
		t.Fatal(e)
	}
	a, b := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- s.ServeConn(ctx, a) }()
	c, e := client.Connect(ctx, b, client.ClientConfig{Username: "fixture", Password: "secret-fixture", CertificateFingerprint: strings.Repeat("00", 32)})
	if c != nil {
		c.Close()
	}
	if e == nil || called.Load() {
		t.Fatal("wrong certificate reached auth", e)
	}
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("server didn't terminate")
	}
}
