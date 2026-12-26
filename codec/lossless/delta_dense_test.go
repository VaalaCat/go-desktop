package lossless

import (
	"image"
	"math/rand"
	"testing"

	"github.com/VaalaCat/go-desktop/frame"
)

func TestDensePlanIsConservative(t *testing.T) {
	a, _ := frame.New(1024, 768, 0)
	b := a.Clone()
	rng := rand.New(rand.NewSource(24))
	rng.Read(b.Pix)
	// A few unchanged regions must not turn the sampled density into
	// a claim of an exact pixel match or lose changes outside samples.
	for y := 50; y < 80; y++ {
		copy(b.Row(y, 40, 40), a.Row(y, 40, 40))
	}
	p := PlanDelta(a, b, nil, 256, true, true)
	if !p.Prepared || len(p.Copies) != 0 || len(p.Damage) != 1 || p.Damage[0] != b.Bounds() || len(p.Repairs) != 1 || p.Repairs[0] != b.Bounds() {
		t.Fatalf("dense conservative plan: %+v", p)
	}
	// Valid tiny native hints still restrict comparison.
	c := a.Clone()
	c.Row(700, 800, 1)[0] ^= 1
	h := image.Rect(800, 700, 801, 701)
	p = PlanDelta(a, c, []image.Rectangle{h}, 256, true, true)
	if len(p.Damage) != 1 || p.Damage[0] != h {
		t.Fatal("dense route ignored exact hint", p)
	}
}
