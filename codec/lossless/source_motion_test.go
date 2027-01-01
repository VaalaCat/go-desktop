package lossless

import (
	"bytes"
	"github.com/VaalaCat/go-desktop/frame"
	"image"
	"math/rand/v2"
	"testing"
)

func TestSourceMotionIsVerifiedAndRepairsRemainExact(t *testing.T) {
	a, _ := frame.New(640, 480, 0)
	rng := rand.New(rand.NewPCG(123, 456))
	for i := 0; i < len(a.Pix); i += 4 {
		v := rng.Uint32()
		a.Pix[i], a.Pix[i+1], a.Pix[i+2], a.Pix[i+3] = byte(v), byte(v>>8), byte(v>>16), 255
	}
	b := a.Clone()
	for y := 0; y < 468; y++ {
		copy(b.Row(y, 0, 640), a.Row(y+12, 0, 640))
	}
	for y := 468; y < 480; y++ {
		for i := 0; i < 640; i++ {
			copy(b.Row(y, i, 1), []byte{11, 24, 33, 255})
		}
	}
	var p DeltaPlanner
	d := p.PlanWithMotionHints(a, b, nil, 256, true, true, []image.Point{{Y: 12}})
	if !d.Prepared || len(d.Copies) == 0 {
		t.Fatal("valid source motion ignored")
	}
	out := a.Clone()
	for _, c := range d.Copies {
		r := c.Destination
		for y := 0; y < r.Dy(); y++ {
			copy(out.Row(r.Min.Y+y, r.Min.X, r.Dx()), a.Row(c.Source.Y+y, c.Source.X, r.Dx()))
		}
	}
	for _, r := range d.Repairs {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			copy(out.Row(y, r.Min.X, r.Dx()), b.Row(y, r.Min.X, r.Dx()))
		}
	}
	if !bytes.Equal(out.Pix, b.Pix) {
		t.Fatal("motion plan lost exact pixels")
	}
	if d := PlanSourceMotion(a, b, nil, 256, []image.Point{{Y: 13}}); d.Prepared {
		t.Fatal("wrong native offset was accepted")
	}
}

func BenchmarkSourceMotionScroll(b *testing.B) {
	a, _ := frame.New(1920, 1080, 0)
	rng := rand.New(rand.NewPCG(217, 980))
	for i := 0; i < len(a.Pix); i += 4 {
		v := rng.Uint32()
		a.Pix[i], a.Pix[i+1], a.Pix[i+2], a.Pix[i+3] = byte(v), byte(v>>8), byte(v>>16), 255
	}
	z := a.Clone()
	for y := 0; y < a.Height-13; y++ {
		copy(z.Row(y, 0, a.Width), a.Row(y+13, 0, a.Width))
	}
	for _, tc := range []struct {
		name         string
		native, warm bool
	}{{"inferred-cold", false, false}, {"inferred-warm", false, true}, {"native-vector", true, false}} {
		b.Run(tc.name, func(b *testing.B) {
			var plan DeltaPlanner
			var vectors []image.Point
			if tc.native {
				vectors = []image.Point{{Y: 13}}
			}
			b.ReportAllocs()
			for b.Loop() {
				if !tc.warm {
					plan.Reset()
				}
				d := plan.PlanWithMotionHints(a, z, nil, 256, true, true, vectors)
				if !d.Prepared || len(d.Copies) == 0 {
					b.Fatal("did not reuse motion")
				}
			}
		})
	}
}
