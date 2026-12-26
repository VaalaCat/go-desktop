// Actual Session stdio fixture with deterministic CPU snapshots and two
// externally encoded H264 access units. This is a test-only codec injection,
// not a production software encoder nor evidence of native hardware.
package main

import (
	"context"
	"fmt"
	"image"
	"os"
	"sync"
	"time"

	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/session"
	"github.com/VaalaCat/go-desktop/transport/stdio"
)

var colors = [3][4]byte{{20, 40, 60, 255}, {20, 70, 120, 255}, {110, 35, 175, 255}}

type source struct {
	mu     sync.Mutex
	frames [3]frame.Frame
	count  int
	idle   chan struct{}
}

func (s *source) Snapshot(ctx context.Context) (frame.Frame, <-chan struct{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return frame.Frame{}, nil, err
	}
	i := min(s.count, 2)
	s.count++
	return s.frames[i], s.idle, nil
}

type encoder struct {
	key, delta []byte
	retained   bool
}

func (e encoder) Encode(_ context.Context, f frame.Frame, reset bool) ([]byte, error) {
	want := colors[min(int(f.Sequence)-1, 2)]
	if e.retained && f.Sequence == 3 {
		want = [4]byte{0, 0, 0, 255}
	}
	p := f.Buffer.Row(0, 0, 1)
	for i := 0; i < 4; i++ {
		if p[i] != want[i] {
			return nil, fmt.Errorf("unexpected source pixels")
		}
	}
	fmt.Fprintln(os.Stderr, "encoded packet", f.Sequence)
	if reset {
		return e.key, nil
	}
	return e.delta, nil
}
func (encoder) Close() error { return nil }
func main() {
	if len(os.Args) != 2 && len(os.Args) != 3 {
		panic("expected H264 fixture [retained]")
	}
	retained := len(os.Args) == 3 && os.Args[2] == "retained"
	data, err := os.ReadFile(os.Args[1])
	if err != nil {
		panic(err)
	}
	var key, delta []byte
	for i := 0; i+4 < len(data); i++ {
		if data[i] == 0 && data[i+1] == 0 {
			j := i + 2
			if data[j] == 0 {
				j++
			}
			if data[j] == 1 && data[j+1]&31 == 1 {
				key, delta = data[:i], data[i:]
				break
			}
		}
	}
	if len(delta) == 0 {
		panic("fixture lacks delta")
	}
	if err = h264.ValidateStart(key); err != nil {
		panic(err)
	}
	s := &source{idle: make(chan struct{})}
	for i, c := range colors {
		b, _ := frame.New(320, 180, 0)
		for j := 0; j < len(b.Pix); j += 4 {
			copy(b.Pix[j:j+4], c[:])
		}
		if retained && (i == 0 || i == 2) {
			for y := 0; y < b.Height; y++ {
				for x := 0; x < b.Width; x++ {
					p := b.Row(y, x, 1)
					p[0] = byte(x*7 + y*3)
					p[1] = byte(x/3 ^ y)
					p[2] = byte(x + y*11)
					p[3] = 255
				}
			}
			if i == 2 {
				b.Row(5, 6, 1)[0] ^= 77
			}
		}
		s.frames[i] = frame.Frame{Buffer: b, Sequence: uint64(i + 1), Time: time.Now()}
	}
	conn, err := stdio.New(os.Stdin, os.Stdout)
	if err != nil {
		panic(err)
	}
	_ = session.NewServer(s, session.ServerConfig{TrustedStream: true, Hybrid: &session.AdaptiveVideoPolicy{EnterFrames: 1, IdleRepair: 80 * time.Millisecond}, CPUVideoEncoder: func(context.Context, image.Point) (h264.Encoder, error) {
		return encoder{key: key, delta: delta, retained: retained}, nil
	}}).ServeConn(context.Background(), conn)
}
