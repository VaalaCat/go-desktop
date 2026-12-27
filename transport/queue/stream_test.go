package queue

import (
	"bytes"
	"context"
	"errors"
	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
	"io"
	"testing"
	"time"
)

func TestFeedDrainWrapAndClose(t *testing.T) {
	s, _ := New(3)
	src := []byte{1, 2, 3, 4, 5}
	n, e := s.Feed(src)
	if n != 3 || !errors.Is(e, ErrFull) {
		t.Fatal(n, e)
	}
	b := make([]byte, 2)
	io.ReadFull(s, b)
	if !bytes.Equal(b, src[:2]) {
		t.Fatal(b)
	}
	n, e = s.Feed(src[3:])
	if n != 2 || e != nil {
		t.Fatal(n, e)
	}
	s.EndInput()
	all, e := io.ReadAll(s)
	if e != nil || !bytes.Equal(all, src[2:]) {
		t.Fatal(all, e)
	}
	ch := make(chan error, 1)
	go func() { _, e := s.Write(src); ch <- e }()
	out := []byte{}
	deadline := time.After(time.Second)
	for len(out) < 5 {
		n := s.Drain(b)
		out = append(out, b[:n]...)
		if len(out) < 5 {
			select {
			case <-deadline:
				t.Fatal("deadlock")
			case <-time.After(time.Millisecond):
			}
		}
	}
	if e := <-ch; e != nil || !bytes.Equal(out, src) {
		t.Fatal(out, e)
	}
	s.Close()
	if _, e = s.Read(b); !errors.Is(e, io.ErrClosedPipe) {
		t.Fatal(e)
	}
}

// Host-driven byte pump with deliberately tiny 13-byte queues, neither side
// owns a socket. Exercises handshake, compression, and a large fragmented
// framebuffer at arbitrary host transport message boundaries.
func TestRFBHostPump(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	server, _ := New(13)
	client, _ := New(17)
	defer server.Close()
	defer client.Close()
	b, _ := frame.New(71, 51, 0)
	for i := 0; i < len(b.Pix); i += 4 {
		b.Pix[i], b.Pix[i+1], b.Pix[i+2], b.Pix[i+3] = byte(i%101), byte(i%53), byte(i%17), 255
	}
	d, _ := memory.New(b)
	defer d.Close()
	go rfb.NewServer(d, rfb.ServerConfig{AllowNone: true}).ServeConn(ctx, server)
	done := make(chan error, 1)
	go func() {
		c, e := rfb.Connect(ctx, client, rfb.ClientConfig{AllowNone: true})
		if e != nil {
			done <- e
			return
		}
		defer c.Close()
		if e = c.Request(b.Bounds(), false); e != nil {
			done <- e
			return
		}
		u, e := c.ReadUpdate()
		if e == nil && !bytes.Equal(b.Pix, u.Buffer.Pix) {
			e = errors.New("frame differs")
		}
		done <- e
	}()
	// Read at most available downstream capacity; split each transport block.
	pump := func(from, to *Stream) {
		st, _ := to.State()
		n := min(st.InputFree, 31)
		if n == 0 {
			return
		}
		p := make([]byte, n)
		n = from.Drain(p)
		if n > 0 {
			got, e := to.Feed(p[:n])
			if got != n || e != nil {
				t.Fatalf("pump lost bytes: %d %v", got, e)
			}
		}
	}
	for {
		select {
		case e := <-done:
			if e != nil {
				t.Fatal(e)
			}
			return
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		default:
			pump(client, server)
			pump(server, client)
			_, a := client.State()
			_, z := server.State()
			select {
			case <-a:
			case <-z:
			case <-time.After(time.Microsecond):
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
	}
}

func TestIdleHostPumpAllocations(t *testing.T) {
	s, _ := New(4096)
	p := make([]byte, 4096)
	if a := testing.AllocsPerRun(100, func() { s.Feed(p); s.Read(p); s.Write(p); s.Drain(p); _ = s.StateSnapshot() }); a != 0 {
		t.Fatalf("uncontended feed/drain allocations=%f", a)
	}
}

func TestStreamHostWakeOnlyForProtocolTraffic(t *testing.T) {
	s, err := New(1)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	wake := make(chan struct{}, 1)
	s.SetHostWake(wake)
	p := []byte{42}
	if _, err := s.Feed(p); err != nil {
		t.Fatal(err)
	}
	assertHostWake(t, wake, false)
	if n, err := s.Read(p); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	assertHostWake(t, wake, true)
	if s.StateSnapshot().InputFree != 1 {
		t.Fatal("read did not free feed space")
	}
	if _, err := s.Write(p); err != nil {
		t.Fatal(err)
	}
	assertHostWake(t, wake, true)
	if s.Drain(p) != 1 {
		t.Fatal("write was not drainable")
	}
	assertHostWake(t, wake, false)
}

func assertHostWake(t *testing.T, wake <-chan struct{}, want bool) {
	t.Helper()
	got := false
	select {
	case <-wake:
		got = true
	default:
	}
	if got != want {
		t.Fatalf("host wake = %t, want %t", got, want)
	}
}
