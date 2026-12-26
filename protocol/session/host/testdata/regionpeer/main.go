// Test-only peer with prerecorded, real H264 ROI frames and exact UI changes.
package main

import (
	"bytes"
	"context"
	"fmt"
	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/session"
	"github.com/VaalaCat/go-desktop/transport/stdio"
	"image"
	"os"
	"sync"
	"time"
)

var roi = image.Rect(128, 96, 448, 288)
var rich bool

func regionPixel(x, y, seq int) [4]byte {
	if rich {
		xx := (x + seq*8) % 320
		z := uint32(xx)*0x9e3779b9 ^ uint32(y)*0x85ebca6b
		z ^= z >> 16
		z *= 0x7feb352d
		z ^= z >> 15
		z *= 0x846ca68b
		z ^= z >> 16
		v := int(z & 127)
		return [4]byte{byte(v + xx%128), byte(v + (y*2)%128), byte(v + (xx/2+y/3)%128), 255}
	}
	return [4]byte{byte((x + seq*19) ^ y), byte(y*2 + seq*31), byte(x/2 + y/3 + seq*15), 255}
}
func picture(seq int) *frame.Buffer {
	b, _ := frame.New(640, 384, 0)
	for y := 0; y < b.Height; y++ {
		for x := 0; x < b.Width; x++ {
			p := [4]byte{35, 26, 20, 255}
			switch {
			case y < 48:
				p = [4]byte{57, 41, 31, 255}
			case x < 96:
				p = [4]byte{46, 35, 26, 255}
			case x > 470 && y > 96 && y < 288:
				p = [4]byte{70, 54, 38, 255}
			case x >= 128 && x < 448 && y >= 96 && y < 288:
				if seq == 1 {
					p = [4]byte{20, 25, 30, 255}
				} else {
					p = regionPixel(x-128, y-96, seq)
				}
			}
			// exact status indicator outside video, changes each source frame
			if x >= 16 && x < 32 && y >= 12 && y < 28 {
				p = [4]byte{byte(seq * 60), byte(240 - seq*40), 50, 255}
			}
			// fixed geometric UI strips
			if x >= 16 && x < 80 && y >= 72 && y < 320 && y%32 < 8 {
				p = [4]byte{94, 74, 59, 255}
			}
			if x >= 480 && x < 600 && y >= 112 && y < 270 && y%24 < 6 {
				p = [4]byte{153, 130, 92, 255}
			}
			copy(b.Row(y, x, 1), p[:])
		}
	}
	return b
}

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

type encoder struct{ key, delta []byte }

func (e encoder) Encode(_ context.Context, f frame.Frame, reset bool) ([]byte, error) {
	if f.Buffer.Bounds().Size() != roi.Size() {
		return nil, fmt.Errorf("unexpected crop size")
	}
	for y := 0; y < f.Buffer.Height; y++ {
		for x := 0; x < f.Buffer.Width; x++ {
			want := regionPixel(x, y, int(f.Sequence))
			if !bytes.Equal(f.Buffer.Row(y, x, 1), want[:]) {
				return nil, fmt.Errorf("incorrect ROI crop")
			}
		}
	}
	fmt.Fprintln(os.Stderr, "encoded region", f.Sequence)
	if reset {
		return e.key, nil
	}
	return e.delta, nil
}
func (encoder) Close() error { return nil }
func main() {
	if len(os.Args) != 2 && !(len(os.Args) == 3 && (os.Args[2] == "exact" || os.Args[2] == "auto" || os.Args[2] == "rich" || os.Args[2] == "rich-exact")) {
		panic("expected H264 fixture")
	}
	rich = len(os.Args) == 3 && (os.Args[2] == "rich" || os.Args[2] == "rich-exact")
	data, e := os.ReadFile(os.Args[1])
	if e != nil {
		panic(e)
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
		panic("missing delta")
	}
	if e = h264.ValidateStart(key); e != nil {
		panic(e)
	}
	s := &source{idle: make(chan struct{})}
	for i := range s.frames {
		s.frames[i] = frame.Frame{Buffer: picture(i + 1), Sequence: uint64(i + 1), Time: time.Now()}
	}
	q, e := stdio.New(os.Stdin, os.Stdout)
	if e != nil {
		panic(e)
	}
	if len(os.Args) == 3 && (os.Args[2] == "exact" || os.Args[2] == "rich-exact") {
		_ = session.NewServer(s, session.ServerConfig{TrustedStream: true}).ServeConn(context.Background(), q)
		return
	}
	savings := -1.0
	if len(os.Args) == 3 && (os.Args[2] == "auto" || os.Args[2] == "rich") {
		savings = 0
	}
	_ = session.NewServer(s, session.ServerConfig{TrustedStream: true, Hybrid: &session.AdaptiveVideoPolicy{EnterFraction: .8, IdleRepair: 80 * time.Millisecond, Region: &session.RegionVideoPolicy{EnterFrames: 1, MinSavings: savings}}, CPUVideoEncoder: func(_ context.Context, p image.Point) (h264.Encoder, error) {
		if p != roi.Size() {
			return nil, fmt.Errorf("unexpected crop %v", p)
		}
		return encoder{key, delta}, nil
	}}).ServeConn(context.Background(), q)
}
