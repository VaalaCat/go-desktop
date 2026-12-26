package session

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"math/rand"
	"net"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/codec/lossless"
	"github.com/VaalaCat/go-desktop/frame"
)

func predictiveRandom(w, h int, seed int64) *frame.Buffer {
	b, _ := frame.New(w, h, 0)
	rand.New(rand.NewSource(seed)).Read(b.Pix)
	for i := 3; i < len(b.Pix); i += 4 {
		b.Pix[i] = 255
	}
	return b
}
func predictiveCopy(dst, src *frame.Buffer, d image.Rectangle, p image.Point) {
	for y := 0; y < d.Dy(); y++ {
		copy(dst.Row(d.Min.Y+y, d.Min.X, d.Dx()), src.Row(p.Y+y, p.X, d.Dx()))
	}
}

// Setup a prior full anchor, then its current scrolling baseline. The
// second newly exposed strip exists elsewhere in the seed, or is novel;
// a pure vertical motion must not be excluded from the retained dictionary.
func predictiveFixture(kind string, w, h int) (anchor, previous, current *frame.Buffer) {
	anchor = predictiveRandom(w, h, 1749)
	previous = anchor.Clone()
	current = predictiveRandom(w, h, 1750)
	switch kind {
	case "seed-scroll", "novel-scroll":
		predictiveCopy(previous, anchor, image.Rect(0, 0, w, h-13), image.Pt(0, 13))
		novel := predictiveRandom(w, 13, 1751)
		predictiveCopy(previous, novel, image.Rect(0, h-13, w, h), image.Point{})
		predictiveCopy(current, previous, image.Rect(0, 0, w, h-13), image.Pt(0, 13))
		if kind == "seed-scroll" {
			predictiveCopy(current, anchor, image.Rect(0, h-13, w, h), image.Pt(0, 31))
		}
	case "mixed":
		left := image.Rect(0, 0, w/2, h-13)
		right := image.Rect(w/2+17, 9, w, h)
		predictiveCopy(current, previous, left, image.Pt(0, 13))
		predictiveCopy(current, previous, right, right.Min.Sub(image.Pt(17, 9)))
	case "temporal":
		current = previous.Clone()
		for y := 0; y < h; y++ {
			row := current.Row(y, 0, w)
			for x := 0; x < w; x++ {
				d := byte(x/64 + y/64 + 7)
				for c := 0; c < 3; c++ {
					row[x*4+c] += d
				}
			}
		}
	}
	return
}
func predictiveEncoder() FrameEncoder {
	return FrameEncoder{EnableGradient: true, EnableCopy: true, EnableFill: true, EnableSparse: true, EnablePalette: true, EnableRankPalette: true, EnableTextAtlas: true, EnableResidualANS: true, EnableTemporalANS: true}
}
func predictiveDecoder() FrameDecoder {
	return FrameDecoder{EnableGradient: true, EnableCopy: true, EnableFill: true, EnableSparse: true, EnablePalette: true, EnableRankPalette: true, EnableAnchor: true, EnableTextAtlas: true, EnableResidualANS: true, EnableTemporalANS: true}
}
func predictiveDelta(enc FrameEncoder, p, c frame.PixelFrame) ([]byte, error) {
	d := lossless.PlanDelta(p.Buffer, c.Buffer, nil, maxFrameRects, true, true)
	if d.Damage != nil {
		c.DamageBase, c.Damage = p.Sequence, d.Damage
	}
	if d.Prepared {
		return enc.encodePrepared(c, p, d.Copies, d.Repairs)
	}
	return enc.EncodeAgainst(c, p)
}
func TestPredictiveExactAndNegotiated(t *testing.T) {
	for _, kind := range []string{"seed-scroll", "novel-scroll", "mixed", "temporal", "dense"} {
		t.Run(kind, func(t *testing.T) {
			a, p, c := predictiveFixture(kind, 800, 400)
			fa := frame.PixelFrame{Buffer: a, Sequence: 1}
			fp := frame.PixelFrame{Buffer: p, Sequence: 2}
			fc := frame.PixelFrame{Buffer: c, Sequence: 3}
			enc := predictiveEncoder()
			dec := predictiveDecoder()
			dec.borrowed = true
			initial, e := enc.Encode(fa, 0)
			if e != nil {
				t.Fatal(e)
			}
			enc.commitAnchor(fa, initial)
			applyFrameFixture(t, &dec, initial, a, 1)
			delta, e := predictiveDelta(enc, fa, fp)
			if e != nil {
				t.Fatal(e)
			}
			enc.commitAnchor(fp, delta)
			applyFrameFixture(t, &dec, delta, p, 2)
			packet, e := predictiveDelta(enc, fp, fc)
			if e != nil {
				t.Fatal(e)
			}
			if kind == "seed-scroll" {
				pos, ok := anchorModeIndex(packet)
				if !ok {
					t.Fatal("expected shifted anchor", len(packet))
				}
				part := testWireRect(packet, pos)
				data := part.data
				_, _ = takeVar(&data, ^uint64(0))
				source, _, ok := readMoveCoordinates(data, part.r)
				if !ok || source.Y != 31 {
					t.Fatal("wrong seed source")
				}
				if len(packet) > 256 {
					t.Fatal("anchor bytes", len(packet))
				}
			}
			if kind == "novel-scroll" {
				if _, ok := anchorModeIndex(packet); ok {
					t.Fatal("novel strip used anchor")
				}
			}
			if kind == "temporal" {
				modes := rectModes(packet)
				if modes[frameTemporalANS] == 0 {
					t.Fatal("temporal predictor not selected", modes, len(packet))
				}
				// Rewind an incompatible decoder to the same prior frame.
				old := predictiveDecoder()
				old.EnableTemporalANS = false
				applyFrameFixture(t, &old, initial, a, 1)
				applyFrameFixture(t, &old, delta, p, 2)
				if _, e = old.Apply(packet); e == nil {
					t.Fatal("unnegotiated temporal mode accepted")
				}
				if old.last.Sequence != 2 || !bytes.Equal(old.last.Buffer.Pix, p.Pix) {
					t.Fatal("failed decode mutated baseline")
				}
				bad := bytes.Clone(packet)
				// Temporal entropy packet starts with a variant selector. Corrupt
				// that selector but retain CRC, exercising the codec parser.
				part := testWireRect(bad, 0)
				if part.mode != frameTemporalANS {
					t.Fatal("fixture mode", part.mode)
				}
				binary.LittleEndian.PutUint32(part.data, ^uint32(0))
				reFrameCRC(bad)
				if _, e = dec.Apply(bad); e == nil || dec.last.Sequence != 2 || !bytes.Equal(dec.last.Buffer.Pix, p.Pix) {
					t.Fatal("malformed temporal accepted or baseline modified")
				}
			}
			applyFrameFixture(t, &dec, packet, c, 3)
			t.Logf("bytes=%d modes=%v", len(packet), rectModes(packet))
		})
	}
}

func rectModes(packet []byte) map[byte]int {
	_, parts := testWireParts(packet)
	m := map[byte]int{}
	for _, p := range parts {
		m[p.mode]++
	}
	return m
}

func TestTemporalANSOverSessionAndOptOut(t *testing.T) {
	for _, disabled := range []bool{false, true} {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		a, _, z := predictiveFixture("temporal", 640, 360)
		src, _ := memory.New(a)
		st, ct := net.Pipe()
		go func() { _ = NewServer(src, ServerConfig{TrustedStream: true}).ServeConn(ctx, st) }()
		cli, e := Connect(ctx, ct, ClientConfig{TrustedStream: true, DisableTemporalANS: disabled, DisableAnchorSpans: disabled})
		if e != nil {
			cancel()
			t.Fatal(e)
		}
		if cli.Features().Has(FeatureTemporalANS) == disabled || cli.Features().Has(FeatureAnchorSpans) == disabled {
			t.Fatal("incorrect feature negotiation")
		}
		got, e := cli.NextFrame(ctx)
		if e != nil || !bytes.Equal(got.Buffer.Pix, a.Pix) {
			t.Fatal(e)
		}
		if e = src.Publish(z); e != nil {
			t.Fatal(e)
		}
		got, e = cli.NextFrame(ctx)
		if e != nil || !bytes.Equal(got.Buffer.Pix, z.Pix) {
			t.Fatal(e)
		}
		cli.Close()
		src.Close()
		cancel()
	}
}

func BenchmarkPredictiveUpdate1080p(b *testing.B) {
	for _, kind := range []string{"seed-scroll", "novel-scroll", "mixed", "temporal", "dense"} {
		b.Run(kind, func(b *testing.B) {
			a, p, c := predictiveFixture(kind, 1920, 1080)
			fa := frame.PixelFrame{Buffer: a, Sequence: 1}
			fp := frame.PixelFrame{Buffer: p, Sequence: 2}
			fc := frame.PixelFrame{Buffer: c, Sequence: 3}
			enc := predictiveEncoder()
			initial, e := enc.Encode(fa, 0)
			if e != nil {
				b.Fatal(e)
			}
			enc.commitAnchor(fa, initial)
			delta, e := predictiveDelta(enc, fa, fp)
			if e != nil {
				b.Fatal(e)
			}
			enc.commitAnchor(fp, delta)
			packet, e := predictiveDelta(enc, fp, fc)
			if e != nil {
				b.Fatal(e)
			}
			dec := predictiveDecoder()
			for _, p := range [][]byte{initial, delta, packet} {
				if _, e = dec.Apply(p); e != nil {
					b.Fatal(e)
				}
			}
			if !bytes.Equal(dec.last.Buffer.Pix, c.Pix) {
				b.Fatal("not exact")
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				p, e := predictiveDelta(enc, fp, fc)
				if e != nil {
					b.Fatal(e)
				}
				if len(p) != len(packet) {
					b.Fatal("non-deterministic wire bytes")
				}
			}
			b.ReportMetric(float64(len(packet)), "wire-B/update")
		})
	}
}
