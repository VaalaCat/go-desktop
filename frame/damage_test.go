package frame

import (
	"image"
	"testing"
)

func TestDamageTrailBoundedAndImmutable(t *testing.T) {
	var trail []DamageSpan
	r := []image.Rectangle{image.Rect(1, 2, 3, 4)}
	for seq := uint64(2); seq <= 25; seq++ {
		trail = ExtendDamageTrail(trail, seq-1, seq, r)
		if len(trail) > maxDamageSpans {
			t.Fatal("history unbounded")
		}
	}
	r[0] = image.Rect(9, 9, 10, 10)
	f := PixelFrame{Sequence: 25, DamageBase: 24, Damage: []image.Rectangle{image.Rect(1, 2, 3, 4)}, DamageTrail: trail}
	if _, ok := f.DamageSince(1); ok {
		t.Fatal("expired history accepted")
	}
	hints, ok := f.DamageSince(22)
	if !ok || len(hints) != 3 || hints[0] != image.Rect(1, 2, 3, 4) {
		t.Fatalf("bad immutable cumulative damage: %v %t", hints, ok)
	}
	if next := ExtendDamageTrail(trail, 25, 26, nil); next != nil {
		t.Fatal("unknown damage didn't break history")
	}
	if next := ExtendDamageTrail(trail, 25, 26, make([]image.Rectangle, maxDamageRects+1)); next != nil {
		t.Fatal("oversized metadata accepted")
	}
}

func TestDamageTrailRejectsGap(t *testing.T) {
	r := []image.Rectangle{image.Rect(1, 1, 2, 2)}
	f := PixelFrame{Sequence: 4, DamageBase: 3, Damage: r, DamageTrail: []DamageSpan{{Base: 1, Sequence: 2, Rects: r}, {Base: 3, Sequence: 4, Rects: r}}}
	if _, ok := f.DamageSince(1); ok {
		t.Fatal("gap accepted")
	}
	if _, ok := f.DamageSince(3); !ok {
		t.Fatal("direct hint lost")
	}
}
