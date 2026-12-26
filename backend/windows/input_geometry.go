package windows

import (
	"fmt"
	"image"
	"strings"

	"github.com/VaalaCat/go-desktop/backend/internal/control"
)

type inputMonitorState struct {
	geometry         control.Geometry
	id               uint64
	name             string
	pixels           image.Point
	orientation      uint32
	orientationKnown bool
}

func validateInputMonitor(initial, now inputMonitorState, captured image.Point, rotatedNormalized bool) (control.Geometry, error) {
	a, b := initial.geometry, now.geometry
	if !a.Valid() || !b.Valid() || initial.id != now.id || !strings.EqualFold(initial.name, now.name) ||
		initial.orientation != now.orientation || initial.orientationKnown != now.orientationKnown || initial.orientation > 3 ||
		captured.X <= 0 || captured.Y <= 0 || initial.pixels != captured || now.pixels != captured ||
		a.W != float64(captured.X) || a.H != float64(captured.Y) || b.W != a.W || b.H != a.H ||
		(initial.orientation != 0 && (!rotatedNormalized || !initial.orientationKnown)) {
		return control.Geometry{}, fmt.Errorf("windows: monitor identity, orientation or capture dimensions changed/unsupported; reopen capture")
	}
	b.Rotation = 0
	return b, nil
}
