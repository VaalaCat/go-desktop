//go:build windows

package main

import (
	"fmt"
	"runtime"
	"syscall"
	"unsafe"
)

type appWndClass struct {
	size, style                                                        uint32
	proc                                                               uintptr
	clsExtra, wndExtra                                                 int32
	instance, icon, cursor, background, menuName, className, smallIcon uintptr
}

func ownedAppFixture(title, color string) error {
	if color != "red" && color != "green" {
		return fmt.Errorf("invalid fixture color")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	u := syscall.NewLazyDLL("user32.dll")
	g := syscall.NewLazyDLL("gdi32.dll")
	k := syscall.NewLazyDLL("kernel32.dll")
	get := u.NewProc
	if dpi := get("SetThreadDpiAwarenessContext"); dpi.Find() == nil {
		old, _, _ := dpi.Call(^uintptr(3))
		if old != 0 {
			defer dpi.Call(old)
		}
	}
	hinst, _, _ := k.NewProc("GetModuleHandleW").Call(0)
	name, _ := syscall.UTF16PtrFromString(title)
	class, _ := syscall.UTF16PtrFromString("GoDesktopOwnedAppFixture")
	rgb := uintptr(0x1414e6)
	if color == "green" {
		rgb = 0x14cc14
	}
	brush, _, _ := g.NewProc("CreateSolidBrush").Call(rgb)
	if brush == 0 {
		return fmt.Errorf("fixture brush")
	}
	defer g.NewProc("DeleteObject").Call(brush)
	cb := syscall.NewCallback(func(h uintptr, m uint32, wp, lp uintptr) uintptr {
		switch m {
		case 0x100:
			fmt.Println("KEY")
		case 0x201:
			fmt.Println("POINTER")
		case 2:
			get("PostQuitMessage").Call(0)
			return 0
		}
		r, _, _ := get("DefWindowProcW").Call(h, uintptr(m), wp, lp)
		return r
	})
	wc := appWndClass{size: uint32(unsafe.Sizeof(appWndClass{})), proc: cb, instance: hinst, background: brush, className: uintptr(unsafe.Pointer(class))}
	if atom, _, e := get("RegisterClassExW").Call(uintptr(unsafe.Pointer(&wc))); atom == 0 {
		return fmt.Errorf("fixture register: %w", e)
	}
	defer get("UnregisterClassW").Call(uintptr(unsafe.Pointer(class)), hinst)
	hwnd, _, e := get("CreateWindowExW").Call(0, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(name)), 0x10cf0000, 120, 120, 360, 260, 0, 0, hinst, 0)
	if hwnd == 0 {
		return fmt.Errorf("fixture create: %w", e)
	}
	defer get("DestroyWindow").Call(hwnd)
	get("ShowWindow").Call(hwnd, 5)
	get("SetForegroundWindow").Call(hwnd)
	get("UpdateWindow").Call(hwnd)
	runtime.KeepAlive(name)
	runtime.KeepAlive(class)
	fmt.Println("READY")
	var msg struct {
		HWND           uintptr
		Message        uint32
		WParam, LParam uintptr
		Time           uint32
		X, Y           int32
		Private        uint32
	}
	for {
		r, _, _ := get("GetMessageW").Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		get("TranslateMessage").Call(uintptr(unsafe.Pointer(&msg)))
		get("DispatchMessageW").Call(uintptr(unsafe.Pointer(&msg)))
	}
	return nil
}
func foregroundWitness() (string, bool) {
	u := syscall.NewLazyDLL("user32.dll")
	hwnd, _, _ := u.NewProc("GetForegroundWindow").Call()
	var p struct{ X, Y int32 }
	ok, _, _ := u.NewProc("GetCursorPos").Call(uintptr(unsafe.Pointer(&p)))
	return fmt.Sprintf("%d:%d:%d", hwnd, p.X, p.Y), hwnd != 0 && ok != 0
}
