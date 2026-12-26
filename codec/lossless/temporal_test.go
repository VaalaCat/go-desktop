package lossless

import (
	"bytes"
	"image"
	"math/rand"
	"testing"

	"github.com/VaalaCat/go-desktop/frame"
)

func TestTemporalANSRoundTripAndMalformed(t *testing.T) {
	prev, _ := frame.New(160, 96, 0)
	rng := rand.New(rand.NewSource(7))
	rng.Read(prev.Pix)
	cur := prev.Clone()
	r := image.Rect(3, 5, 153, 91)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		row := cur.Row(y, r.Min.X, r.Dx())
		for i := 0; i < len(row); i += 4 {
			d := byte(i/4 + y + 7)
			row[i] += d
			row[i+1] += d
			row[i+2] += d
			row[i+3] = 255
		}
	}
	if !TemporalANSLikely(prev, cur, r) {
		t.Fatal("sample missed correlated motion")
	}
	packet, err := EncodeTemporalANS(prev, cur, r)
	if err != nil || len(packet) == 0 || len(packet) > 512 {
		t.Fatal(len(packet), err)
	}
	dst := prev.Clone()
	if err = DecodeTemporalANS(dst, prev, r, packet); err != nil || !bytes.Equal(dst.Pix, cur.Pix) {
		t.Fatal(err)
	}
	if err = DecodeTemporalANS(dst, prev, r, packet[:len(packet)-1]); err == nil || !bytes.Equal(dst.Pix, cur.Pix) {
		t.Fatal("bad packet accepted or mutated output")
	}
	cur.Row(8, 8, 1)[3] = 0
	if p, err := EncodeTemporalANS(prev, cur, r); err != nil || p != nil {
		t.Fatal("nonopaque source accepted", err)
	}
	random := prev.Clone()
	rng.Read(random.Pix)
	if TemporalANSLikely(prev, random, r) {
		t.Fatal("random scene scored likely")
	}
}

func TestTemporalANSEntropyVariants(t *testing.T) {
	prev, _ := frame.New(128, 96, 0)
	rng := rand.New(rand.NewSource(8))
	rng.Read(prev.Pix)
	cur := prev.Clone()
	r := cur.Bounds()
	for y := 0; y < r.Dy(); y++ {
		row := cur.Row(y, 0, r.Dx())
		for i := 0; i < len(row); i += 4 {
			d := byte(rng.Intn(3) + 7)
			row[i] += d
			row[i+1] += d
			row[i+2] += d
			row[i+3] = 255
		}
	}
	p, err := EncodeTemporalANS(prev, cur, r)
	if err != nil || len(p) < 2 || p[0] != 0 {
		t.Fatal("expected ANS variant", len(p), err)
	}
	dst := prev.Clone()
	if err = DecodeTemporalANS(dst, prev, r, p); err != nil || !bytes.Equal(dst.Pix, cur.Pix) {
		t.Fatal(err)
	}
	for _, bad := range [][]byte{{1, 0, 0}, {1, 128}, {1, 1, 0}, {1, 0, 2, 3}, {1, 255, 255, 255, 255, 127, 0}, {2, 1, 2}} {
		if err = DecodeTemporalANS(dst, prev, r, bad); err == nil || !bytes.Equal(dst.Pix, cur.Pix) {
			t.Fatalf("bad temporal packet %v: %v", bad, err)
		}
	}
}
