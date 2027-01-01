//go:build darwin && !ios

package control

import (
	"context"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/ebitengine/purego"
	"sync"
)

type scrollAPI struct {
	create  func(uintptr, uint32, uint32, int32, int32, int32) uintptr
	post    func(uint32, uintptr)
	release func(uintptr)
}

var pixelScrollAPI = sync.OnceValues(func() (*scrollAPI, error) {
	cg, err := purego.Dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", purego.RTLD_LAZY|purego.RTLD_LOCAL)
	if err != nil {
		return nil, err
	}
	cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_LAZY|purego.RTLD_LOCAL)
	if err != nil {
		return nil, err
	}
	a := new(scrollAPI)
	for _, f := range []struct {
		handle uintptr
		name   string
		fn     any
	}{
		{cg, "CGEventCreateScrollWheelEvent2", &a.create}, {cg, "CGEventPost", &a.post}, {cf, "CFRelease", &a.release},
	} {
		sym, err := purego.Dlsym(f.handle, f.name)
		if err != nil {
			return nil, err
		}
		purego.RegisterFunc(f.fn, sym)
	}
	return a, nil
})

func (d MAKCDriver) ScrollCapabilities() desktop.ScrollUnit {
	if _, err := pixelScrollAPI(); err != nil {
		return 0
	}
	return desktop.ScrollPixels
}
func (d MAKCDriver) PreciseScroll(ctx context.Context, e desktop.Event) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if e.ScrollUnit != desktop.ScrollPixels {
		return desktop.ErrUnsupportedInput
	}
	if e.ScrollX == 0 && e.ScrollY == 0 {
		return nil
	}
	a, err := pixelScrollAPI()
	if err != nil {
		return err
	}
	// Unit 0 is kCGScrollEventUnitPixel; positive Quartz axes scroll up/left.
	ev := a.create(0, 0, 2, -e.ScrollY, -e.ScrollX, 0)
	if ev == 0 {
		return desktop.ErrUnsupportedInput
	}
	defer a.release(ev)
	a.post(0, ev) // kCGHIDEventTap
	return nil
}
