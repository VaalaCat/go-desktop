package session

import (
	"bytes"
	"context"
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

type pictureGateConn struct {
	net.Conn
	entered, release, done chan struct{}
	gateOnce, closeOnce    sync.Once
}

func (c *pictureGateConn) Write(p []byte) (int, error) {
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
func (c *pictureGateConn) Close() error {
	c.closeOnce.Do(func() { close(c.done) })
	return c.Conn.Close()
}

// A large in-flight response inherently delays its ACK on a single stream,
// but must not prevent the receiver from executing subsequent inputs.
func TestOrderedControlWhilePictureBlocked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		pixels, _ := frame.New(320, 180, 0)
		rng := rand.New(rand.NewSource(71))
		rng.Read(pixels.Pix)
		for i := 3; i < len(pixels.Pix); i += 4 {
			pixels.Pix[i] = 255
		}
		source, _ := memory.NewOwned(pixels)
		defer source.Close()
		a, b := net.Pipe()
		gate := &pictureGateConn{Conn: a, entered: make(chan struct{}), release: make(chan struct{}), done: make(chan struct{})}
		done := make(chan error, 1)
		go func() {
			done <- NewServer(source, ServerConfig{TrustedStream: true, AllowInput: true}).ServeConn(ctx, gate)
		}()
		defer func() { cancel(); gate.Close(); <-done }()
		c, err := Connect(ctx, b, ClientConfig{TrustedStream: true, Requested: FeatureFrames | FeatureInput})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		type result struct {
			frame frame.Frame
			err   error
		}
		picture := make(chan result, 1)
		go func() { f, e := c.NextFrame(ctx); picture <- result{f, e} }()
		select {
		case <-gate.entered:
		case <-ctx.Done():
			t.Fatal("picture did not enter blocked write")
		}
		for i := 0; i < 12; i++ {
			ev := desktop.Event{Kind: desktop.Key, Keysym: uint32(100 + i/2), Down: i%2 == 0}
			if err = c.Input(ctx, ev); err != nil {
				t.Fatal("input blocked", i, err)
			}
			select {
			case got := <-source.Events():
				if got != ev {
					t.Fatal(got, ev)
				}
			case <-ctx.Done():
				t.Fatal("input not executed before picture released", i)
			}
		}
		close(gate.release)
		out := <-picture
		if out.err != nil || !bytes.Equal(out.frame.Buffer.Pix, pixels.Pix) {
			t.Fatal("picture corrupted", out.err)
		}
		synctest.Wait()
		if len(c.pendingSlots) > pictureWindow {
			t.Fatal("queued control replies not consumed", len(c.pendingSlots))
		}
	})
}
