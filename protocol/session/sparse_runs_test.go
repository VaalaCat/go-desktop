package session

import (
	"bytes"
	"context"
	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/frame"
	"image"
	"net"
	"testing"
	"time"
)

func sparseRunFixture() (*frame.Buffer, *frame.Buffer) {
	a := predictiveRandom(1024, 768, 1749)
	b := a.Clone()
	for y := 1; y < b.Height; y += 2 {
		for x := 7; x < b.Width; x += 100 {
			b.Row(y, x, 1)[2] ^= 255
		}
	}
	return a, b
}
func TestSparseRunsNegotiatedAndLegacy(t *testing.T) {
	a, b := sparseRunFixture()
	for _, disabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "runs", true: "legacy"}[disabled], func(t *testing.T) {
			enc := FrameEncoder{EnableSparse: true, EnableSparseRuns: !disabled}
			dec := FrameDecoder{EnableSparse: true, EnableSparseRuns: !disabled, borrowed: true}
			f1 := frame.PixelFrame{Buffer: a, Sequence: 1}
			f2 := frame.PixelFrame{Buffer: b, Sequence: 2, DamageBase: 1, Damage: []image.Rectangle{b.Bounds()}}
			initial, e := enc.Encode(f1, 0)
			if e != nil {
				t.Fatal(e)
			}
			firstCanvas := applyFrameFixture(t, &dec, initial, a, 1).Buffer
			p, e := enc.encodePrepared(f2, f1, nil, []image.Rectangle{b.Bounds()})
			if e != nil {
				t.Fatal(e)
			}
			mode := byte(frameSparseRuns)
			if disabled {
				mode = frameSparse
			}
			if rectModes(p)[mode] != 1 {
				t.Fatal(rectModes(p))
			}
			// A malformed sparse payload with a valid outer checksum must
			// not modify the in-place borrowed baseline.
			bad := bytes.Clone(p)
			payload := testWireRect(bad, 0).data
			payload[len(payload)-1] ^= 0xff
			reFrameCRC(bad)
			if _, err := dec.Apply(bad); err == nil || !bytes.Equal(dec.last.Buffer.Pix, a.Pix) {
				t.Fatal("corrupt direct sparse packet modified committed pixels", err)
			}
			gotFrame := applyFrameFixture(t, &dec, p, b, 2)
			if gotFrame.Buffer != firstCanvas {
				t.Fatal("single sparse delta unnecessarily allocated another canvas")
			}
			if !disabled {
				old := FrameDecoder{EnableSparse: true}
				applyFrameFixture(t, &old, initial, a, 1)
				if _, e := old.Apply(p); e == nil || old.last.Sequence != 1 || !bytes.Equal(old.last.Buffer.Pix, a.Pix) {
					t.Fatal("old peer accepted new format")
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			src, _ := memory.New(a)
			defer src.Close()
			st, ct := net.Pipe()
			go func() { _ = NewServer(src, ServerConfig{TrustedStream: true}).ServeConn(ctx, st) }()
			cli, e := Connect(ctx, ct, ClientConfig{TrustedStream: true, DisableSparseRuns: disabled})
			if e != nil {
				t.Fatal(e)
			}
			defer cli.Close()
			if cli.Features().Has(FeatureSparseRuns) == disabled {
				t.Fatal("wrong capability")
			}
			got, e := cli.NextFrame(ctx)
			if e != nil || !bytes.Equal(got.Buffer.Pix, a.Pix) {
				t.Fatal(e)
			}
			if e = src.Publish(b); e != nil {
				t.Fatal(e)
			}
			got, e = cli.NextFrame(ctx)
			if e != nil || !bytes.Equal(got.Buffer.Pix, b.Pix) {
				t.Fatal(e)
			}
		})
	}
}
