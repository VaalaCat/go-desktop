package darwin

import (
	"fmt"
	"image"
	"math"
)

// Quartz CGEvent locations and CGDisplayBounds both use the global desktop
// coordinate space. ScreenCaptureKit produces display-oriented pixels, not
// panel-oriented raw scanout. Rotating again would misplace the pointer.
type cursorGeometry struct {
	rotation int
	ready    bool
}

func (g *cursorGeometry) mapPoint(pixels image.Point, x, y, w, h, rotation, px, py float64) (image.Point, float64, float64, error) {
	fail := func(msg string) (image.Point, float64, float64, error) {
		return image.Point{}, 0, 0, fmt.Errorf("darwin: %s", msg)
	}
	for _, v := range []float64{x, y, w, h, rotation, px, py} {
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Abs(v) > 1<<30 {
			return fail("invalid cursor geometry")
		}
	}
	if pixels.X <= 0 || pixels.Y <= 0 || w < 1 || h < 1 {
		return fail("invalid cursor dimensions")
	}
	turn := math.Round(rotation / 90)
	if math.Abs(rotation-turn*90) > 0.001 {
		return fail("unsupported cursor rotation")
	}
	orientation := (int(turn)%4 + 4) % 4
	if g.ready && g.rotation != orientation {
		return fail("display rotation changed; reopen capture")
	}
	xs, ys := float64(pixels.X)/w, float64(pixels.Y)/h
	if math.Abs(xs/ys-1) > 0.02 {
		return fail("cursor scaling differs from captured screen aspect ratio")
	}
	g.ready = true
	g.rotation = orientation
	return image.Pt(int(math.Floor((px-x)*xs)), int(math.Floor((py-y)*ys))), xs, ys, nil
}
