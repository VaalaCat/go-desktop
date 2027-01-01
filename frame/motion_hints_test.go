package frame

import (
	"image"
	"testing"
)

func TestViewportProjectsOnlyIntegerMotion(t *testing.T) {
	v, e := NewScaledViewport(image.Pt(1920, 1080), 100, image.Pt(1280, 720))
	if e != nil {
		t.Fatal(e)
	}
	m := NewMotionHints(4, []image.Point{{Y: 12}, {Y: 13}, {X: -9, Y: 3}, {Y: 12}})
	out := v.ProjectMotion(m, 9)
	if out.Base != 9 || len(out.Vectors) != 2 || out.Vectors[0] != image.Pt(0, 8) || out.Vectors[1] != image.Pt(-6, 2) {
		t.Fatal(out)
	}
	if len(out.Since(8)) != 0 || len(out.Since(9)) != 2 {
		t.Fatal("wrong base accepted")
	}
}
