//go:build windows

package windows

import (
	"fmt"
	"image"
	"syscall"

	"github.com/VaalaCat/go-desktop/backend/internal/control"
	sc "github.com/go-mswin/screencapture"
)

func readInputMonitor(d sc.Display) (inputMonitorState, error) {
	// The Win32 monitor rectangle and SendInput use arranged global
	// desktop pixels, not the raw panel texture orientation.
	g, e := monitorGeometry(d.ID, d.DeviceName, sc.RotationIdentity)
	if e != nil {
		return inputMonitorState{}, e
	}
	name, e := syscall.UTF16PtrFromString(d.DeviceName)
	if e != nil {
		return inputMonitorState{}, e
	}
	mode, ok := enumModes(name, dmCurrent)
	if !ok {
		return inputMonitorState{}, fmt.Errorf("windows: cannot verify current display mode for input")
	}
	const dmDisplayOrientation = 0x80
	state := inputMonitorState{geometry: g, id: d.ID, name: d.DeviceName, pixels: image.Pt(int(mode.Width), int(mode.Height)), orientation: mode.Orientation, orientationKnown: mode.Fields&dmDisplayOrientation != 0}
	again, e := monitorGeometry(d.ID, d.DeviceName, sc.RotationIdentity)
	modeAgain, ok := enumModes(name, dmCurrent)
	if e != nil || again != g || !ok || modeAgain.Orientation != mode.Orientation || modeAgain.Width != mode.Width || modeAgain.Height != mode.Height || modeAgain.Fields&dmDisplayOrientation != mode.Fields&dmDisplayOrientation {
		return inputMonitorState{}, fmt.Errorf("windows: monitor changed during input geometry query")
	}
	return state, nil
}
func inputMonitorLayout(d sc.Display, size image.Point, rotatedNormalized bool) (control.Geometry, func() (control.Geometry, error), error) {
	initial, e := readInputMonitor(d)
	if e != nil {
		return control.Geometry{}, nil, e
	}
	rotated := d.Rotation >= sc.Rotation90 && d.Rotation <= sc.Rotation270
	// Native mode orientation and DXGI output orientation must both
	// identify a rotated generation. Their angular conventions differ;
	// compare the same native DEVMODE value on every later validation.
	if rotated && (!rotatedNormalized || !initial.orientationKnown || initial.orientation == 0) || !rotated && initial.orientation != 0 {
		return control.Geometry{}, nil, fmt.Errorf("windows: unverified display rotation for input")
	}
	g, e := validateInputMonitor(initial, initial, size, rotatedNormalized)
	if e != nil {
		return control.Geometry{}, nil, e
	}
	layout := func() (control.Geometry, error) {
		now, e := readInputMonitor(d)
		if e != nil {
			return control.Geometry{}, e
		}
		return validateInputMonitor(initial, now, size, rotatedNormalized)
	}
	return g, layout, nil
}
