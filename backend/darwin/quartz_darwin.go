//go:build darwin && !ios

package darwin

import (
	"fmt"
	"github.com/VaalaCat/go-desktop/backend/internal/control"
	"github.com/ebitengine/purego"
	"image"
	"sync"
)

// CoreGraphics coordinates are global display points. Re-read them on pointer
// events so moving a monitor doesn't send input to its old screen location.
// Public APIs only; the virtual-display creation path is separate and opt-in.
type cgRect struct{ X, Y, W, H float64 }
type quartzAPI struct {
	bounds                  func(uint32) cgRect
	active                  func(uint32) uint32
	rotation                func(uint32) float64
	pixelWidth, pixelHeight func(uint32) uintptr
	vendor, product, serial func(uint32) uint32
	axTrusted               func() bool
}

var quartzOnce sync.Once
var quartz quartzAPI
var quartzErr error

func loadQuartz() (quartzAPI, error) {
	quartzOnce.Do(func() {
		cg, e := purego.Dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", purego.RTLD_LAZY|purego.RTLD_LOCAL)
		if e != nil {
			quartzErr = e
			return
		}
		as, e := purego.Dlopen("/System/Library/Frameworks/ApplicationServices.framework/ApplicationServices", purego.RTLD_LAZY|purego.RTLD_LOCAL)
		if e != nil {
			quartzErr = e
			return
		}
		for _, f := range []struct {
			handle uintptr
			name   string
			dst    any
		}{
			{cg, "CGDisplayBounds", &quartz.bounds}, {cg, "CGDisplayIsActive", &quartz.active}, {cg, "CGDisplayRotation", &quartz.rotation}, {cg, "CGDisplayPixelsWide", &quartz.pixelWidth}, {cg, "CGDisplayPixelsHigh", &quartz.pixelHeight}, {cg, "CGDisplayVendorNumber", &quartz.vendor}, {cg, "CGDisplayModelNumber", &quartz.product}, {cg, "CGDisplaySerialNumber", &quartz.serial}, {as, "AXIsProcessTrusted", &quartz.axTrusted},
		} {
			sym, e := purego.Dlsym(f.handle, f.name)
			if e != nil {
				quartzErr = fmt.Errorf("darwin: %s: %w", f.name, e)
				return
			}
			purego.RegisterFunc(f.dst, sym)
		}
	})
	return quartz, quartzErr
}
func (q quartzAPI) geometry(id uint32) (control.Geometry, error) {
	if q.active(id) == 0 {
		return control.Geometry{}, fmt.Errorf("darwin: display %d is no longer active", id)
	}
	r := q.bounds(id)
	g := control.Geometry{X: r.X, Y: r.Y, W: r.W, H: r.H, Rotation: q.rotation(id)}
	if !g.Valid() {
		return control.Geometry{}, fmt.Errorf("darwin: invalid display %d geometry", id)
	}
	return g, nil
}

func (q quartzAPI) inputState(id uint32) (inputDisplayState, error) {
	g, e := q.geometry(id)
	if e != nil {
		return inputDisplayState{}, e
	}
	state := inputDisplayState{geometry: g, pixels: image.Pt(int(q.pixelWidth(id)), int(q.pixelHeight(id))), identity: [3]uint32{q.vendor(id), q.product(id), q.serial(id)}}
	// Reject a mixed geometry snapshot during a display reconfiguration.
	again, e := q.geometry(id)
	if e != nil || again != g {
		return inputDisplayState{}, fmt.Errorf("darwin: display changed during input geometry query")
	}
	return state, nil
}
func (q quartzAPI) inputLayout(id uint32, size image.Point) (control.Geometry, func() (control.Geometry, error), error) {
	start, e := q.inputState(id)
	if e != nil {
		return control.Geometry{}, nil, e
	}
	initial, e := validateInputDisplay(start, start, size)
	if e != nil {
		return control.Geometry{}, nil, e
	}
	layout := func() (control.Geometry, error) {
		now, e := q.inputState(id)
		if e != nil {
			return control.Geometry{}, e
		}
		return validateInputDisplay(start, now, size)
	}
	return initial, layout, nil
}
