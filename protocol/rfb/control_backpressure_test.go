package rfb

import (
	"bytes"
	"context"
	"image"
	"math/rand"
	"net"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

type updateGateConn struct {
	net.Conn
	entered, release, done chan struct{}
	gateOnce, closeOnce    sync.Once
}

func (c *updateGateConn) Write(p []byte) (int, error) {
	if len(p) > 4<<10 {
		c.gateOnce.Do(func() { close(c.entered) })
		select {
		case <-c.release:
		case <-c.done:
			return 0, net.ErrClosed
		}
	}
	return c.Conn.Write(p)
}
func (c *updateGateConn) Close() error {
	c.closeOnce.Do(func() { close(c.done) })
	return c.Conn.Close()
}

func TestRFBOrderedInputWhileUpdateBlocked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		pixels, _ := frame.New(320, 180, 0)
		rng := rand.New(rand.NewSource(81))
		rng.Read(pixels.Pix)
		for i := 3; i < len(pixels.Pix); i += 4 {
			pixels.Pix[i] = 255
		}
		source, _ := memory.NewOwned(pixels)
		defer source.Close()
		a, b := net.Pipe()
		gate := &updateGateConn{Conn: a, entered: make(chan struct{}), release: make(chan struct{}), done: make(chan struct{})}
		done := make(chan error, 1)
		go func() {
			done <- NewServer(source, ServerConfig{AllowNone: true, DisableZRLE: true, DisableTight: true}).ServeConn(ctx, gate)
		}()
		defer func() { cancel(); gate.Close(); <-done }()
		c, e := Connect(ctx, b, ClientConfig{AllowNone: true, DisableZRLE: true, DisableTight: true})
		if e != nil {
			t.Fatal(e)
		}
		defer c.Close()
		if e = c.Request(image.Rect(0, 0, 320, 180), false); e != nil {
			t.Fatal(e)
		}
		type result struct {
			u frame.Update
			e error
		}
		update := make(chan result, 1)
		go func() { u, e := c.ReadUpdate(); update <- result{u, e} }()
		select {
		case <-gate.entered:
		case <-ctx.Done():
			t.Fatal("picture did not enter blocked write")
		}
		for i := 0; i < 12; i++ {
			ev := desktop.Event{Kind: desktop.Key, Keysym: uint32(100 + i/2), Down: i%2 == 0}
			if i%4 == 2 || i%4 == 3 {
				ev = desktop.Event{Kind: desktop.Pointer, Position: image.Pt(12+i, 14), Buttons: uint8(3 - i%4)}
			}
			if err := c.SendInput(ev); err != nil {
				t.Fatal("send", err)
			}
			select {
			case got := <-source.Events():
				if got != ev {
					t.Fatal(got, ev)
				}
			case <-ctx.Done():
				t.Fatal("input waited on frame", i)
			}
		}
		close(gate.release)
		got := <-update
		if got.e != nil || !bytes.Equal(got.u.Buffer.Pix, pixels.Pix) {
			t.Fatal("invalid frame after input", got.e)
		}
	})
}
