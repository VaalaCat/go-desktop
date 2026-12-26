// Test-only real Session endpoint. Emits two pre-recorded Annex-B access
// units with illustrative surface leases; this is not hardware encoding.
package main

import (
	"context"
	"errors"
	"fmt"
	"image"
	"os"
	"sync/atomic"

	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/session"
	"github.com/VaalaCat/go-desktop/transport/stdio"
)

type source struct {
	s   *frame.Surface
	seq atomic.Uint64
}

func (s *source) Snapshot(context.Context) (frame.Frame, <-chan struct{}, error) {
	return frame.Frame{}, nil, errors.New("CPU fixture trap")
}
func (s *source) SnapshotSurface(context.Context) (frame.SurfaceFrame, <-chan struct{}, error) {
	b, e := s.s.Retain()
	return frame.SurfaceFrame{Surface: b, Sequence: s.seq.Add(1)}, nil, e
}

type encoder struct{ key, delta []byte }

func (e encoder) EncodeSurface(_ context.Context, f frame.SurfaceFrame, reset bool) ([]byte, error) {
	fmt.Fprintln(os.Stderr, "encoded packet", f.Sequence)
	if reset {
		return e.key, nil
	}
	return e.delta, nil
}
func (encoder) Close() error { return nil }
func split(data []byte) ([]byte, []byte, error) {
	for i := 0; i+4 < len(data); i++ {
		k := i
		if data[k] != 0 || data[k+1] != 0 {
			continue
		}
		k += 2
		if data[k] == 0 {
			k++
		}
		if data[k] == 1 && k+1 < len(data) && data[k+1]&31 == 1 {
			return data[:i], data[i:], nil
		}
	}
	return nil, nil, errors.New("fixture has no delta NAL")
}
func main() {
	if len(os.Args) != 2 {
		panic("expected fixture path")
	}
	data, e := os.ReadFile(os.Args[1])
	if e != nil {
		panic(e)
	}
	key, delta, e := split(data)
	if e != nil {
		panic(e)
	}
	if e = h264.ValidateStart(key); e != nil {
		panic(e)
	}
	s, e := frame.NewSurface(frame.SurfaceDesc{Kind: frame.SurfaceCVPixelBuffer, Size: image.Pt(320, 180), Format: frame.SurfaceNV12}, 42, nil, func() {})
	if e != nil {
		panic(e)
	}
	defer s.Close()
	conn, e := stdio.New(os.Stdin, os.Stdout)
	if e != nil {
		panic(e)
	}
	_ = session.NewServer(&source{s: s}, session.ServerConfig{TrustedStream: true, NativeVideoOnly: true, VideoEncoder: func(context.Context, image.Point) (h264.SurfaceEncoder, error) { return encoder{key, delta}, nil }}).ServeConn(context.Background(), conn)
}
