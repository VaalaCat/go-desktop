//go:build windows

package main

import (
	"bufio"
	"context"
	"fmt"
	"image"
	"runtime"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/VaalaCat/go-desktop/desktop"
)

// A private native EDIT window replaces terminal raw-byte reads. Windows
// consoles can signal readiness for non-key records while ReadFile blocks
// waiting for text, and not all terminal hosts implement VT mouse reports.
// No shell, clipboard paste or global keyboard hook is used.
func autoInput(ctx context.Context, _ *bufio.Reader, d desktop.Desktop, r *report) error {
	sink, ok := d.(desktop.InputSink)
	k, kok := d.(desktop.PhysicalKeySink)
	t, tok := d.(desktop.TextSink)
	if !ok || !kok || !tok {
		r.Input = "unsupported native input interface"
		return nil
	}
	var screen desktop.Display
	for _, lists := range []listing{r.Active, r.Before} {
		for _, v := range lists.Displays {
			if v.ID == r.DisplayID {
				screen = v
				break
			}
		}
		if screen.ID != "" {
			break
		}
	}
	if screen.Bounds.Empty() || screen.Bounds.Size() != screen.PixelSize || screen.Bounds.Dx() < 300 || screen.Bounds.Dy() < 200 {
		r.Input = "not tested: native fixture requires validated pixel coordinates"
		return nil
	}
	u := syscall.NewLazyDLL("user32.dll")
	get := u.NewProc
	// All window calls occur on the owning thread. The injection goroutine
	// never reads the HWND's text synchronously, so deadlines remain bounded.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if dpi := get("SetThreadDpiAwarenessContext"); dpi.Find() == nil {
		if previous, _, _ := dpi.Call(^uintptr(3)); previous != 0 {
			defer dpi.Call(previous)
		}
	}
	name, _ := syscall.UTF16PtrFromString("go-desktop native input test (temporary)")
	class, _ := syscall.UTF16PtrFromString("EDIT")
	x, y := screen.Bounds.Min.X+80, screen.Bounds.Min.Y+80
	w, h := min(screen.Bounds.Dx()-100, 480), min(screen.Bounds.Dy()-100, 180)
	hwnd, _, err := get("CreateWindowExW").Call(0, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(name)), 0x10cf0004, uintptr(x), uintptr(y), uintptr(w), uintptr(h), 0, 0, 0, 0)
	if hwnd == 0 {
		r.Input = "not tested: fixture window creation unavailable"
		return fmt.Errorf("input fixture: %w", err)
	}
	defer get("DestroyWindow").Call(hwnd)
	// Remove the initial title text before typing, leaving a private blank
	// edit control. The visible window itself contains only fixture data.
	empty, _ := syscall.UTF16PtrFromString("")
	get("SetWindowTextW").Call(hwnd, uintptr(unsafe.Pointer(empty)))
	get("SetForegroundWindow").Call(hwnd)
	get("SetFocus").Call(hwnd)
	type point struct{ X, Y int32 }
	pt := point{int32(w / 2), int32(h / 3)}
	if v, _, _ := get("ClientToScreen").Call(hwnd, uintptr(unsafe.Pointer(&pt))); v == 0 {
		return fmt.Errorf("input fixture client coordinates unavailable")
	}
	p := image.Pt(int(pt.X), int(pt.Y)).Sub(screen.Bounds.Min)
	if !p.In(image.Rectangle{Max: screen.PixelSize}) {
		r.Input = "not tested: fixture lies outside selected display"
		return nil
	}
	// Observe actual click and physical scan key messages at the fixture
	// itself. Subclassing a Unicode EDIT window retains normal WM_CHAR
	// handling for surrogate pairs and international input.
	var clicks atomic.Uint32
	var physical atomic.Bool
	var shiftPressed, shiftReleased atomic.Bool
	observer := newDigitizerObserver(get("GetPointerType"), get("GetPointerPenInfo"))
	var old uintptr
	callback := syscall.NewCallback(func(h uintptr, msg uint32, wp, lp uintptr) uintptr {
		observer.observe(msg, wp)
		if msg == 0x0202 {
			clicks.Add(1)
		} // WM_LBUTTONUP
		if (lp>>16)&0xff == 0x2a {
			if msg == 0x0100 {
				shiftPressed.Store(true)
			}
			if msg == 0x0101 {
				shiftReleased.Store(true)
			}
		}
		if msg == 0x0100 && (lp>>16)&0xff == 0x1e {
			physical.Store(true)
		}
		v, _, _ := get("CallWindowProcW").Call(old, h, uintptr(msg), wp, lp)
		return v
	})
	setProc := get("SetWindowLongPtrW")
	if setProc.Find() != nil {
		return fmt.Errorf("input fixture: window subclass API unavailable")
	}
	old, _, err = setProc.Call(hwnd, ^uintptr(3), callback) // GWLP_WNDPROC = -4
	if old == 0 {
		return fmt.Errorf("input fixture subclass: %w", err)
	}
	defer setProc.Call(hwnd, ^uintptr(3), old)
	foreground := func() bool {
		v, _, _ := get("GetForegroundWindow").Call()
		return v == hwnd
	}
	topmost := func() bool {
		packed := uintptr(uint64(uint32(pt.X)) | uint64(uint32(pt.Y))<<32)
		v, _, _ := get("WindowFromPoint").Call(packed)
		return v == hwnd
	}
	if !foreground() || !topmost() {
		r.Input = "not tested: private fixture cannot acquire foreground focus"
		return nil
	}
	var msg struct {
		HWND           uintptr
		Message        uint32
		WParam, LParam uintptr
		Time           uint32
		X, Y           int32
		Private        uint32
	}
	pump := func() {
		for i := 0; i < 64; i++ {
			v, _, _ := get("PeekMessageW").Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0, 1)
			if v == 0 {
				return
			}
			get("TranslateMessage").Call(uintptr(unsafe.Pointer(&msg)))
			get("DispatchMessageW").Call(uintptr(unsafe.Pointer(&msg)))
		}
	}
	// Native calls from SDK return before the fixture pump receives events;
	// phase barriers verify each signal before another injection.
	wait := func(match func() bool) error {
		deadline := time.NewTimer(3 * time.Second)
		defer deadline.Stop()
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			pump()
			if !foreground() {
				return fmt.Errorf("input fixture lost foreground focus")
			}
			if match() {
				return nil
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-deadline.C:
				return fmt.Errorf("input fixture observation timeout")
			case <-ticker.C:
			}
		}
	}
	defer func() {
		if reset, ok := d.(desktop.InputResetter); ok {
			c, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			_ = reset.ResetInput(c)
		}
	}()
	original := autoCursor(ctx, d)
	defer func() {
		if original.Shape != nil && original.Position.In(image.Rectangle{Max: screen.PixelSize}) {
			cur := point{}
			get("GetCursorPos").Call(uintptr(unsafe.Pointer(&cur)))
			if cur == pt {
				rc, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				_ = sink.Input(rc, desktop.Event{Kind: desktop.Pointer, Position: original.Position})
			}
		}
	}()
	if e := sink.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: p}); e != nil {
		return e
	}
	if !topmost() {
		r.Input = "not tested: fixture obscured before click"
		return nil
	}
	if e := sink.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: p, Buttons: 1}); e != nil {
		return e
	}
	if e := sink.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: p}); e != nil {
		return e
	}
	if e := wait(func() bool { return clicks.Load() != 0 }); e != nil {
		r.Input = "FAIL native fixture click not observed"
		return e
	}
	r.Input = "PASS native Win32 fixture observed SDK pointer click"
	if !foreground() {
		return fmt.Errorf("input fixture lost focus")
	}
	if e := k.KeyPhysical(ctx, desktop.KeyUsageA, true); e != nil {
		return e
	}
	if e := k.KeyPhysical(ctx, desktop.KeyUsageA, false); e != nil {
		return e
	}
	if e := wait(physical.Load); e != nil {
		r.NativeInput = "FAIL physical scancode not observed"
		return e
	}
	// Verify reset releases the SDK-owned modifier before text; never
	// release a modifier not pressed by this fixture.
	if reset, ok := d.(desktop.InputResetter); ok {
		if e := k.KeyPhysical(ctx, desktop.KeyUsageLeftShift, true); e != nil {
			return e
		}
		if e := wait(shiftPressed.Load); e != nil {
			return e
		}
		if e := reset.ResetInput(ctx); e != nil {
			return e
		}
		if e := wait(shiftReleased.Load); e != nil {
			r.NativeInput = "FAIL modifier reset not observed"
			return e
		}
	}
	// Physical A depends on active layout; verify scan independently, then
	// clear fixture-only text and assert Unicode exactly, including non-BMP.
	get("SetWindowTextW").Call(hwnd, uintptr(unsafe.Pointer(empty)))
	want := "ABC 中文 🐈"
	if !foreground() {
		return fmt.Errorf("input fixture lost focus")
	}
	if e := t.TypeText(ctx, want); e != nil {
		return e
	}
	if e := wait(func() bool {
		buf := make([]uint16, 256)
		n, _, _ := get("GetWindowTextW").Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		return n < uintptr(len(buf)) && string(utf16.Decode(buf[:n])) == want
	}); e != nil {
		r.NativeInput = "FAIL native UTF-16 text not observed"
		return e
	}
	r.NativeInput = "PASS native EDIT observed physical HID A scancode + modifier reset + exact UTF-16 Chinese and supplementary character"
	return autoDigitizer(ctx, d, r, observer, p, screen, wait, foreground, func(q image.Point) bool {
		g := q.Add(screen.Bounds.Min)
		packed := uintptr(uint64(uint32(g.X)) | uint64(uint32(g.Y))<<32)
		v, _, _ := get("WindowFromPoint").Call(packed)
		return v == hwnd
	})
}
