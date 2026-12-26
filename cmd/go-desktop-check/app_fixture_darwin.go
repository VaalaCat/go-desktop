//go:build darwin && !ios

package main

import (
	"fmt"
	"github.com/ebitengine/purego"
	"github.com/go-macos/objc"
	"os"
	"runtime"
)

// AppKit requires the process main thread. Only the disposable child mode
// reserves it; the ordinary diagnostic remains unchanged.
func init() {
	if len(os.Args) > 1 && os.Args[1] == "--owned-app-fixture" {
		runtime.LockOSThread()
	}
}

type appProbeRect struct{ X, Y, W, H float64 }
type appProbePoint struct{ X, Y float64 }

func ownedAppFixture(title, color string) error {
	if color != "red" && color != "green" {
		return fmt.Errorf("invalid fixture color")
	}
	if e := objc.Load(objc.Foundation, objc.AppKit); e != nil {
		return e
	}
	app := objc.ClassID("NSApplication").Send(objc.Sel("sharedApplication"))
	app.Send(objc.Sel("setActivationPolicy:"), 0)
	win := objc.ClassID("NSWindow").Send(objc.Sel("alloc"))
	win = objc.Send[objc.ID](win, objc.Sel("initWithContentRect:styleMask:backing:defer:"), appProbeRect{120, 120, 360, 260}, uint64(3), uint64(2), false)
	if win == 0 {
		return fmt.Errorf("fixture window creation failed")
	}
	win.Send(objc.Sel("setReleasedWhenClosed:"), false)
	win.Send(objc.Sel("setTitle:"), objc.NSString(title))
	r, g := 0.9, 0.08
	if color == "green" {
		r, g = 0.08, 0.8
	}
	nativeColor := objc.ClassID("NSColor").Send(objc.Sel("colorWithSRGBRed:green:blue:alpha:"), r, g, 0.08, 1.0)
	win.Send(objc.Sel("setBackgroundColor:"), nativeColor)
	// Witness actual native event delivery, not just successful API return.
	block := objc.NewBlock(func(_ objc.Block, event objc.ID) objc.ID {
		kind := objc.Send[uint64](event, objc.Sel("type"))
		if kind == 10 {
			fmt.Println("KEY")
		}
		if kind == 1 {
			fmt.Println("POINTER")
		}
		return event
	})
	defer block.Release()
	monitor := objc.ClassID("NSEvent").Send(objc.Sel("addLocalMonitorForEventsMatchingMask:handler:"), uint64((1<<10)|(1<<1)), block)
	defer objc.ClassID("NSEvent").Send(objc.Sel("removeMonitor:"), monitor)
	win.Send(objc.Sel("makeKeyAndOrderFront:"), objc.ID(0))
	app.Send(objc.Sel("activateIgnoringOtherApps:"), true)
	win.Send(objc.Sel("display"))
	fmt.Println("READY")
	app.Send(objc.Sel("run"))
	return nil
}
func foregroundWitness() (string, bool) {
	if e := objc.Load(objc.Foundation, objc.AppKit); e != nil {
		return "", false
	}
	var pid int32
	objc.AutoreleasePool(func() {
		app := objc.ClassID("NSWorkspace").Send(objc.Sel("sharedWorkspace")).Send(objc.Sel("frontmostApplication"))
		if app != 0 {
			pid = objc.Send[int32](app, objc.Sel("processIdentifier"))
		}
	})
	if pid <= 0 {
		return "", false
	}
	cg, e := purego.Dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", purego.RTLD_LAZY|purego.RTLD_LOCAL)
	if e != nil {
		return "", false
	}
	defer purego.Dlclose(cg)
	cf, e := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_LAZY|purego.RTLD_LOCAL)
	if e != nil {
		return "", false
	}
	defer purego.Dlclose(cf)
	var create func(uintptr) uintptr
	var loc func(uintptr) appProbePoint
	var release func(uintptr)
	for _, v := range []struct {
		h uintptr
		n string
		p any
	}{{cg, "CGEventCreate", &create}, {cg, "CGEventGetLocation", &loc}, {cf, "CFRelease", &release}} {
		sym, e := purego.Dlsym(v.h, v.n)
		if e != nil {
			return "", false
		}
		purego.RegisterFunc(v.p, sym)
	}
	ev := create(0)
	if ev == 0 {
		return "", false
	}
	p := loc(ev)
	release(ev)
	return fmt.Sprintf("%d:%.0f:%.0f", pid, p.X, p.Y), true
}
