package control

import (
	"fmt"
	"image"
	"math"
)

type Geometry struct{ X, Y, W, H, Rotation float64 }

func (g Geometry) Valid() bool {
	for _, v := range []float64{g.X, g.Y, g.W, g.H, g.Rotation} {
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Abs(v) > 1<<30 {
			return false
		}
	}
	return g.W >= 1 && g.H >= 1
}

// RFB input coordinates are framebuffer pixels; Quartz posts global points.
// Mapping uses the actual captured dimensions, not a guessed Retina factor.
func mapPoint(p image.Point, size image.Point, g Geometry) (image.Point, error) {
	if !g.Valid() || math.Abs(g.Rotation) > 0.001 || size.X <= 0 || size.Y <= 0 || !p.In(image.Rectangle{Max: size}) {
		return image.Point{}, fmt.Errorf("desktop control: invalid or rotated display geometry")
	}
	x := math.Floor(g.X + (float64(p.X)+0.5)*g.W/float64(size.X))
	y := math.Floor(g.Y + (float64(p.Y)+0.5)*g.H/float64(size.Y))
	return image.Pt(int(x), int(y)), nil
}
