//go:build linux && !android

package x11

import (
	"image"
	"testing"
)

func TestChooseViewportDamageReads(t *testing.T) {
	bounds := image.Rect(0, 0, 1920, 1080)
	hints := []image.Rectangle{image.Rect(64, 64, 1856, 1016), image.Rect(0, 0, 12, 12)}
	union := hints[0].Union(hints[1])
	if got := chooseDamageReads(hints, bounds, union, false); len(got) != 2 {
		t.Fatal(got)
	}
	if got := chooseDamageReads(hints, bounds, union, true); got != nil {
		t.Fatal("avoid unnecessary TCP path when MIT-SHM available", got)
	}
}
