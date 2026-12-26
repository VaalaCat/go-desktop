package rfb

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"io"
	"net"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
)

func TestLegacyServerHandshake(t *testing.T) {
	for _, minor := range []int{3, 7, 8} {
		t.Run(fmt.Sprint(minor), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			b := picture(5, 3)
			d, _ := memory.New(b)
			defer d.Close()
			s := NewServer(d, ServerConfig{AllowNone: true, Name: "legacy"})
			a, z := net.Pipe()
			defer z.Close()
			go s.ServeConn(ctx, a)
			stop := context.AfterFunc(ctx, func() { z.Close() })
			defer stop()
			read := func(n int) []byte {
				p := make([]byte, n)
				if _, e := io.ReadFull(z, p); e != nil {
					t.Fatal(e)
				}
				return p
			}
			write := func(p []byte) {
				if _, e := z.Write(p); e != nil {
					t.Fatal(e)
				}
			}
			if string(read(12)) != version38 {
				t.Fatal("bad version")
			}
			write([]byte(fmt.Sprintf("RFB 003.%03d\n", minor)))
			if minor == 3 {
				if binary.BigEndian.Uint32(read(4)) != 1 {
					t.Fatal("legacy security")
				}
			} else {
				if p := read(2); p[0] != 1 || p[1] != 1 {
					t.Fatal(p)
				}
				write([]byte{1})
				if minor == 8 && binary.BigEndian.Uint32(read(4)) != 0 {
					t.Fatal("security result")
				}
			}
			write([]byte{1})
			h := read(24)
			if binary.BigEndian.Uint16(h) != 5 || binary.BigEndian.Uint16(h[2:]) != 3 {
				t.Fatal(h)
			}
			if string(read(int(binary.BigEndian.Uint32(h[20:])))) != "legacy" {
				t.Fatal("name mismatch")
			}
		})
	}
}
func TestHandshakeTimeoutAndViewerLimit(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	d, _ := memory.New(picture(2, 2))
	defer d.Close()
	s := NewServer(d, ServerConfig{AllowNone: true, MaxViewers: 1, HandshakeTimeout: 80 * time.Millisecond})
	a, z := net.Pipe()
	defer z.Close()
	done := make(chan error, 1)
	go func() { done <- s.ServeConn(ctx, a) }()
	if _, e := io.ReadFull(z, make([]byte, 12)); e != nil {
		t.Fatal(e)
	}
	a2, z2 := net.Pipe()
	defer z2.Close()
	if e := s.ServeConn(ctx, a2); e == nil {
		t.Fatal("viewer limit not enforced")
	}
	select {
	case e := <-done:
		if e == nil {
			t.Fatal("stalled handshake returned nil")
		}
	case <-time.After(time.Second):
		t.Fatal("stalled handshake not closed")
	}
}
func TestCancelIdleClient(t *testing.T) {
	b := picture(4, 4)
	d, _ := memory.New(b)
	defer d.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	a, z := net.Pipe()
	defer a.Close()
	done := make(chan error, 1)
	go func() { done <- NewServer(d, ServerConfig{AllowNone: true}).ServeConn(ctx, a) }()
	c, e := Connect(ctx, z, ClientConfig{AllowNone: true})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	_ = request(t, c, b.Bounds(), false)
	if e = c.Request(image.Rect(0, 0, 4, 4), true); e != nil {
		t.Fatal(e)
	}
	cancel()
	if _, e = c.ReadUpdate(); e == nil {
		t.Fatal("cancel did not close read")
	}
	select {
	case e := <-done:
		if e != nil && !errors.Is(e, context.Canceled) && !errors.Is(e, io.ErrClosedPipe) {
			t.Fatal(e)
		}
	case <-time.After(time.Second):
		t.Fatal("server leaked")
	}
}
