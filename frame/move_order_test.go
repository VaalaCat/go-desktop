package frame

import (
	"image"
	"testing"
)

func TestOrderInPlaceCopies(t *testing.T) {
	r := func(x int) image.Rectangle { return image.Rect(x, 0, x+10, 10) }
	a := CopyRegion{Destination: r(10), Source: image.Pt(0, 0)}
	b := CopyRegion{Destination: r(20), Source: image.Pt(10, 0)}
	c := CopyRegion{Destination: r(30), Source: image.Pt(20, 0)}
	s := OrderInPlaceCopies([]CopyRegion{a, b, c})
	if len(s) != 3 || s[0] != c || s[1] != b || s[2] != a {
		t.Fatal(s)
	}
	cycle := OrderInPlaceCopies([]CopyRegion{{Destination: r(0), Source: image.Pt(10, 0)}, {Destination: r(10), Source: image.Pt(0, 0)}, c})
	if len(cycle) != 1 || cycle[0] != c {
		t.Fatal(cycle)
	}
}
