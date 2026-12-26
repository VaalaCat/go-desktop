package darwin

import (
	"fmt"
	"image"
	"math"

	"github.com/VaalaCat/go-desktop/backend/internal/control"
)

type inputDisplayState struct {
	geometry control.Geometry
	pixels   image.Point
	identity [3]uint32
}

func displayQuarterTurn(rotation float64) (int, bool) {
	if math.IsNaN(rotation) || math.IsInf(rotation, 0) || math.Abs(rotation) > 3600 {
		return 0, false
	}
	n := math.Round(rotation / 90)
	return (int(n)%4 + 4) % 4, math.Abs(rotation-90*n) < 0.001
}
func validateInputDisplay(initial, now inputDisplayState, captured image.Point) (control.Geometry, error) {
	a, b := initial.geometry, now.geometry
	x, xok := displayQuarterTurn(a.Rotation)
	y, yok := displayQuarterTurn(b.Rotation)
	if !a.Valid() || !b.Valid() || !xok || !yok || x != y || initial.identity != now.identity ||
		captured.X <= 0 || captured.Y <= 0 || initial.pixels != captured || now.pixels != captured ||
		math.Abs(a.W-b.W) > 0.01 || math.Abs(a.H-b.H) > 0.01 ||
		math.Abs(float64(captured.X)/float64(captured.Y)/(b.W/b.H)-1) > 0.02 {
		return control.Geometry{}, fmt.Errorf("darwin: display identity, rotation or capture geometry changed/unsupported; reopen capture")
	}
	// SCK has already normalized the desktop orientation. The common
	// controller maps pixels to global display points; do not rotate again.
	b.Rotation = 0
	return b, nil
}
