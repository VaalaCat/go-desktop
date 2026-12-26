//go:build windows

package accessibility

import (
	"context"
	"os"
	"runtime"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// Deliberately opt-in: creates only our disposable native fixture, does not
// enumerate existing windows or inspect unrelated applications.
func TestUIALiveFixture(t *testing.T) {
	if os.Getenv("GO_DESKTOP_TEST_UIA") != "1" {
		t.Skip("set GO_DESKTOP_TEST_UIA=1 on interactive Windows")
	}
	type fixture struct {
		root, edit, password uintptr
		thread               uint32
	}
	var (
		create     = user32UIA.NewProc("CreateWindowExW")
		destroy    = user32UIA.NewProc("DestroyWindow")
		getMessage = user32UIA.NewProc("GetMessageW")
		translate  = user32UIA.NewProc("TranslateMessage")
		dispatch   = user32UIA.NewProc("DispatchMessageW")
		postThread = user32UIA.NewProc("PostThreadMessageW")
		threadID   = kernelUIA.NewProc("GetCurrentThreadId")
		getText    = user32UIA.NewProc("GetWindowTextW")
	)
	makeWindow := func(class, name string, style uintptr, parent uintptr, x, y, w, h uintptr) uintptr {
		c, _ := syscall.UTF16PtrFromString(class)
		n, _ := syscall.UTF16PtrFromString(name)
		p, _, _ := create.Call(0, uintptr(unsafe.Pointer(c)), uintptr(unsafe.Pointer(n)), style, x, y, w, h, parent, 0, 0, 0)
		return p
	}
	ready := make(chan fixture, 1)
	done := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(done)
		tid, _, _ := threadID.Call()
		f := fixture{thread: uint32(tid)}
		// WS_OVERLAPPEDWINDOW|WS_VISIBLE, then visible WS_CHILD controls.
		f.root = makeWindow("STATIC", "go-desktop UIA fixture", 0x10CF0000, 0, 100, 100, 320, 180)
		if f.root == 0 {
			ready <- f
			return
		}
		defer destroy.Call(f.root)
		f.edit = makeWindow("EDIT", "fixture initial", 0x50810080, f.root, 12, 12, 260, 26)
		f.password = makeWindow("EDIT", "fixture-secret", 0x508100A0, f.root, 12, 46, 260, 26)
		_ = makeWindow("BUTTON", "Fixture button", 0x50010000, f.root, 12, 80, 120, 32)
		ready <- f
		type msg struct {
			hwnd           uintptr
			message        uint32
			wParam, lParam uintptr
			time           uint32
			x, y           int32
			private        uint32
		}
		var m msg
		for {
			r, _, _ := getMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(r) <= 0 {
				return
			}
			translate.Call(uintptr(unsafe.Pointer(&m)))
			dispatch.Call(uintptr(unsafe.Pointer(&m)))
		}
	}()
	f := <-ready
	if f.root == 0 {
		t.Fatal("create fixture window failed")
	}
	defer func() {
		postThread.Call(uintptr(f.thread), 0x0012, 0, 0)
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("fixture teardown timeout")
		}
	}()
	if f.edit == 0 || f.password == 0 {
		t.Fatal("create fixture controls failed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	s, err := OpenUIA(ctx, UIAOptions{Enable: true, AllowActions: true, HWND: f.root, PID: uint32(os.Getpid()), Limits: Limits{MaxNodes: 64, MaxDepth: 8, Timeout: 10 * time.Second}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	tree, err := s.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var edit ElementRef
	protected := false
	for _, e := range tree.Elements {
		if e.State.Protected {
			protected = true
			if e.Name != "" || len(e.Actions) != 0 {
				t.Fatal("password metadata leaked")
			}
		}
		if !e.State.Protected && e.Role == "edit" {
			for _, a := range e.Actions {
				if a.Kind == SetText {
					edit = e.Ref
				}
			}
		}
	}
	if !protected || edit == "" {
		t.Fatalf("fixture password/edit pattern not exposed: %+v", tree)
	}
	if err = s.Perform(ctx, edit, Action{Kind: SetText, Text: "go-desktop 中文"}); err != nil {
		t.Fatal(err)
	}
	var got [128]uint16
	getText.Call(f.edit, uintptr(unsafe.Pointer(&got[0])), uintptr(len(got)))
	if value := syscall.UTF16ToString(got[:]); value != "go-desktop 中文" {
		t.Fatalf("native SetValue did not update fixture edit: %q", value)
	}
	t.Log("native scoped UIA snapshot, protected password omission, and semantic Unicode SetValue succeeded")
}
