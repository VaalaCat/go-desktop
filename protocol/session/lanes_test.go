package session

import (
	"bytes"
	"context"
	"errors"
	"math/rand"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

type laneDesktop struct {
	*memory.Desktop
}

func (d laneDesktop) Input(ctx context.Context, ev desktop.Event) error {
	if ev.Keysym == 777 {
		return errors.New("fixture refused input")
	}
	return d.Desktop.Input(ctx, ev)
}

// A bounded 32-call control credit window used to fill when a large
// downstream picture prevented acknowledgments. Exercise substantially more
// transitions before releasing the picture, including a remote refusal.
func TestPictureLaneControlAcknowledgmentsWhileBlocked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		pixels, _ := frame.New(320, 180, 0)
		rng := rand.New(rand.NewSource(172))
		rng.Read(pixels.Pix)
		for i := 3; i < len(pixels.Pix); i += 4 {
			pixels.Pix[i] = 255
		}
		source, _ := memory.NewOwned(pixels)
		defer source.Close()
		a, b := net.Pipe()
		pa, pb := net.Pipe()
		gate := &pictureGateConn{Conn: pa, entered: make(chan struct{}), release: make(chan struct{}), done: make(chan struct{})}
		done := make(chan error, 1)
		go func() {
			done <- NewServer(laneDesktop{source}, ServerConfig{TrustedStream: true, AllowInput: true}).ServeLanes(ctx, Lanes{Control: a, Picture: gate})
		}()
		defer func() { cancel(); gate.Close(); a.Close(); <-done }()
		c, err := ConnectLanes(ctx, Lanes{Control: b, Picture: pb}, ClientConfig{TrustedStream: true, Requested: FeatureFrames | FeatureInput})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if !c.Features().Has(FeaturePictureLane) {
			t.Fatal("picture lane was not negotiated")
		}
		type result struct {
			f   frame.Frame
			err error
		}
		got := make(chan result, 1)
		go func() { f, e := c.NextFrame(ctx); got <- result{f, e} }()
		select {
		case <-gate.entered:
		case <-ctx.Done():
			t.Fatal("picture did not block")
		}
		for i := 0; i < 96; i++ {
			ev := desktop.Event{Kind: desktop.Key, Keysym: uint32(100 + i/2), Down: i%2 == 0}
			if e := c.Input(ctx, ev); e != nil {
				t.Fatal("input blocked", i, e)
			}
			select {
			case in := <-source.Events():
				if in != ev {
					t.Fatal(in, ev)
				}
			case <-ctx.Done():
				t.Fatal("input was not executed", i)
			}
		}
		if e := c.Input(ctx, desktop.Event{Kind: desktop.Key, Keysym: 777, Down: true}); e != nil {
			t.Fatal(e)
		}
		select {
		case e := <-c.InputErrors():
			if e == nil || !bytes.Contains([]byte(e.Error()), []byte("fixture refused")) {
				t.Fatal(e)
			}
		case <-ctx.Done():
			t.Fatal("asynchronous refusal blocked by picture")
		}
		synctest.Wait()
		if n := len(c.pendingSlots); n != pictureWindow {
			t.Fatalf("expected only %d pending pictures, got %d", pictureWindow, n)
		}
		select {
		case <-got:
			t.Fatal("picture completed before release")
		default:
		}
		close(gate.release)
		r := <-got
		if r.err != nil || !bytes.Equal(r.f.Buffer.Pix, pixels.Pix) {
			t.Fatal("corrupt first frame", r.err)
		}
		next := pixels.Clone()
		next.Pix[0] ^= 0xff
		if err := source.PublishOwned(next); err != nil {
			t.Fatal(err)
		}
		f, err := c.NextFrame(ctx)
		if err != nil || !bytes.Equal(f.Buffer.Pix, next.Pix) {
			t.Fatal("corrupt exact delta", err)
		}
	})
}

func TestPictureLaneFallsBackWithoutBothOffers(t *testing.T) {
	for _, serverOffers := range []bool{false, true} {
		t.Run(map[bool]string{false: "clientOnly", true: "serverOnly"}[serverOffers], func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			base, _ := frame.New(32, 24, 0)
			source, _ := memory.New(base)
			defer source.Close()
			a, b := net.Pipe()
			extra, unused := net.Pipe()
			defer unused.Close()
			serverLanes, clientLanes := Lanes{Control: a}, Lanes{Control: b}
			if serverOffers {
				serverLanes.Picture = extra
			} else {
				clientLanes.Picture = extra
			}
			done := make(chan error, 1)
			go func() { done <- NewServer(source, ServerConfig{TrustedStream: true}).ServeLanes(ctx, serverLanes) }()
			defer func() { cancel(); a.Close(); <-done }()
			c, e := ConnectLanes(ctx, clientLanes, ClientConfig{TrustedStream: true})
			if e != nil {
				t.Fatal(e)
			}
			defer c.Close()
			if c.Features().Has(FeaturePictureLane) {
				t.Fatal("unilateral offer accepted")
			}
			f, e := c.NextFrame(ctx)
			if e != nil || !bytes.Equal(base.Pix, f.Buffer.Pix) {
				t.Fatal(e)
			}
			var p [1]byte
			if _, e := unused.Read(p[:]); e == nil {
				t.Fatal("unused lane remained open")
			}
		})
	}
}

func TestPictureLaneRejectsMismatchedBinding(t *testing.T) {
	a, b := net.Pipe()
	pa, pb := net.Pipe()
	defer a.Close()
	defer b.Close()
	defer pa.Close()
	defer pb.Close()
	sa, sb := &stream{ReadWriteCloser: a, limit: MaxControlBytes}, &stream{ReadWriteCloser: b, limit: MaxControlBytes}
	sp, cp := &stream{ReadWriteCloser: pa, limit: MaxControlBytes}, &stream{ReadWriteCloser: pb, limit: MaxControlBytes}
	done := make(chan error, 1)
	go func() { _, err := bindServerPicture(sa, sp); done <- err }()
	if e := sb.send(bindPicture, 0, make([]byte, laneNonceBytes)); e != nil {
		t.Fatal(e)
	}
	if e := cp.send(bindPicture, 0, bytes.Repeat([]byte{1}, laneNonceBytes)); e != nil {
		t.Fatal(e)
	}
	if e := <-done; !errors.Is(e, ErrProtocol) {
		t.Fatal(e)
	}
}

func TestPictureLaneLossClosesIdleSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	base, _ := frame.New(32, 24, 0)
	source, _ := memory.New(base)
	defer source.Close()
	a, b := net.Pipe()
	pa, pb := net.Pipe()
	defer a.Close()
	defer b.Close()
	defer pa.Close()
	defer pb.Close()
	done := make(chan error, 1)
	go func() {
		done <- NewServer(source, ServerConfig{TrustedStream: true}).ServeLanes(ctx, Lanes{Control: a, Picture: pa})
	}()
	c, e := ConnectLanes(ctx, Lanes{Control: b, Picture: pb}, ClientConfig{TrustedStream: true})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	pa.Close()
	select {
	case <-c.done:
	case <-ctx.Done():
		t.Fatal("client did not detect lane loss")
	}
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("server did not terminate idle session")
	}
}

// Same fixture and credit limit on the original single-stream path. Verify
// the deliberate tradeoff: the queue is bounded, and credit recovers when
// downstream picture congestion clears without replaying input.
func TestSingleLaneControlCreditRecoversAfterPicture(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pixels, _ := frame.New(320, 180, 0)
	r := rand.New(rand.NewSource(172))
	r.Read(pixels.Pix)
	for i := 3; i < len(pixels.Pix); i += 4 {
		pixels.Pix[i] = 255
	}
	src, _ := memory.NewOwned(pixels)
	defer src.Close()
	a, b := net.Pipe()
	gate := &pictureGateConn{Conn: a, entered: make(chan struct{}), release: make(chan struct{}), done: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		done <- NewServer(src, ServerConfig{TrustedStream: true, AllowInput: true}).ServeConn(ctx, gate)
	}()
	defer func() { cancel(); gate.Close(); <-done }()
	c, e := Connect(ctx, b, ClientConfig{TrustedStream: true, Requested: FeatureFrames | FeatureInput})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	got := make(chan error, 1)
	go func() {
		f, e := c.NextFrame(ctx)
		if e == nil && !bytes.Equal(f.Buffer.Pix, pixels.Pix) {
			e = ErrProtocol
		}
		got <- e
	}()
	select {
	case <-gate.entered:
	case <-ctx.Done():
		t.Fatal("picture did not block")
	}
	for i := 0; i < maxPendingCalls-pictureWindow; i++ {
		v := desktop.Event{Kind: desktop.Key, Keysym: uint32(100 + i/2), Down: i%2 == 0}
		if e := c.Input(ctx, v); e != nil {
			t.Fatal(i, e)
		}
		if in := <-src.Events(); in != v {
			t.Fatal(in, v)
		}
	}
	short, stop := context.WithTimeout(ctx, 100*time.Millisecond)
	v := desktop.Event{Kind: desktop.Key, Keysym: 700, Down: true}
	if err := c.Input(short, v); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("expected bounded blocked credit", err)
	}
	stop()
	select {
	case in := <-src.Events():
		t.Fatal("timed out input executed", in)
	default:
	}
	close(gate.release)
	if e := <-got; e != nil {
		t.Fatal(e)
	}
	if e := c.Input(ctx, v); e != nil {
		t.Fatal("control did not recover", e)
	}
	if in := <-src.Events(); in != v {
		t.Fatal(in, v)
	}
}
