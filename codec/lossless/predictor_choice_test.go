package lossless

import (
	"math/rand"
	"testing"

	"github.com/VaalaCat/go-desktop/frame"
)

func TestSpatialEntropyChoiceDoesNotRejectTemporalConstant(t *testing.T) {
	a, _ := frame.New(256, 256, 0)
	b := a.Clone()
	for y := 0; y < 256; y++ {
		for x := 0; x < 256; x++ {
			p, q := a.Row(y, x, 1), b.Row(y, x, 1)
			p[0], p[1], p[2], p[3] = byte((x*y)%241), byte((x*17+y*13)%249), byte((x*9+y*7)%250), 255
			q[0], q[1], q[2], q[3] = p[0]+7, p[1]+7, p[2]+7, 255
		}
	}
	if spatialClearlyBetter(a, b, b.Bounds()) {
		t.Fatal("constant temporal difference should not be rejected")
	}
	// Smooth source with independent prior noise strongly favors its spatial predictor.
	rand.New(rand.NewSource(1749)).Read(a.Pix)
	for y := 0; y < 256; y++ {
		for x := 0; x < 256; x++ {
			q := b.Row(y, x, 1)
			q[0], q[1], q[2] = byte(x/4+y/4), byte(x/8+y/8), byte(x/2+y/8)
		}
	}
	if !spatialClearlyBetter(a, b, b.Bounds()) {
		t.Fatal("smooth spatial source not recognized")
	}
}
