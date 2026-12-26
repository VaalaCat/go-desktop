package frame

import (
	"image"
	"testing"
)

func TestDiffRectsConservative(t *testing.T) {
	a, _ := New(192, 130, 0)
	b := a.Clone()
	for y := 11; y < 112; y++ {
		for x := 19; x < 151; x++ {
			b.Row(y, x, 1)[1] = 1
		}
	}
	for _, hints := range [][]image.Rectangle{nil, {image.Rect(0, 0, 192, 130)}, {image.Rect(19, 11, 151, 112), image.Rect(20, 12, 70, 80)}} {
		rs := DiffRects(a, b, hints, 256)
		if len(rs) != 1 || rs[0] != image.Rect(19, 11, 151, 112) {
			t.Fatalf("unexpected %v", rs)
		}
	}
	if rs := DiffRects(b, b, nil, 256); rs == nil || len(rs) != 0 {
		t.Fatalf("unchanged %v", rs)
	}
	b.Row(129, 191, 1)[3] = 7
	if rs := DiffRects(a, b, nil, 1); rs != nil {
		t.Fatalf("limit %v", rs)
	}
}
