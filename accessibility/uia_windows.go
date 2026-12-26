//go:build windows

package accessibility

import (
	"context"
	"fmt"
	"math"
	"runtime"
	"strconv"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	ole32          = windows.NewLazySystemDLL("ole32.dll")
	oleaut         = windows.NewLazySystemDLL("oleaut32.dll")
	user32UIA      = windows.NewLazySystemDLL("user32.dll")
	kernelUIA      = windows.NewLazySystemDLL("kernel32.dll")
	coInit         = ole32.NewProc("CoInitializeEx")
	coUninit       = ole32.NewProc("CoUninitialize")
	coCreate       = ole32.NewProc("CoCreateInstance")
	bstrLen        = oleaut.NewProc("SysStringLen")
	bstrFree       = oleaut.NewProc("SysFreeString")
	bstrAlloc      = oleaut.NewProc("SysAllocStringLen")
	isWindowUIA    = user32UIA.NewProc("IsWindow")
	windowPID      = user32UIA.NewProc("GetWindowThreadProcessId")
	openProcessUIA = kernelUIA.NewProc("OpenProcess")
	waitProcess    = kernelUIA.NewProc("WaitForSingleObject")
	closeHandleUIA = kernelUIA.NewProc("CloseHandle")
)

var (
	clsidUIA  = syscall.GUID{Data1: 0xff48dba4, Data2: 0x60ef, Data3: 0x4201, Data4: [8]byte{0xaa, 0x87, 0x54, 0x10, 0x3e, 0xef, 0x59, 0x4e}}
	iidUIA2   = syscall.GUID{Data1: 0x34723aff, Data2: 0x0c9d, Data3: 0x49d0, Data4: [8]byte{0x98, 0x96, 0x7a, 0xb5, 0x2d, 0xf8, 0xcd, 0x8a}}
	iidInvoke = syscall.GUID{Data1: 0xfb377fbe, Data2: 0x8ea6, Data3: 0x46d5, Data4: [8]byte{0x9c, 0x73, 0x64, 0x99, 0x64, 0x2d, 0x30, 0x59}}
	iidValue  = syscall.GUID{Data1: 0xa94cd8b1, Data2: 0x0844, Data3: 0x4cd6, Data4: [8]byte{0x9d, 0x2d, 0x64, 0x05, 0x37, 0xab, 0x39, 0xe9}}
)

const (
	uiaInvokePattern      = 10000
	uiaValuePattern       = 10002
	uiaNoPattern          = 0x80040204 // UIA_E_NOTSUPPORTED
	uiaElementUnavailable = 0x80040201
)

// COM ABI slots verified against Microsoft WinSDK UIAutomationClient.h.
// All interface references are used only on the session's MTA worker.
const (
	uiaCompare               = 3
	uiaElementFromHandle     = 6
	uiaRawWalker             = 16
	uiaSetAutoFocus          = 59
	uiaSetConnectionTimeout  = 61
	uiaSetTransactionTimeout = 63
	elSetFocus               = 3
	elPatternAs              = 14
	elPID                    = 20
	elControl                = 21
	elName                   = 23
	elFocused                = 26
	elFocusable              = 27
	elEnabled                = 28
	elPassword               = 35
	elOffscreen              = 38
	elBounds                 = 43
	walkParent               = 3
	walkFirst                = 4
	walkNext                 = 6
	patternInvoke            = 3
	patternSetValue          = 3
	patternReadOnly          = 5
)

func hresult(op string, r uintptr) error {
	if int32(r) >= 0 {
		return nil
	}
	if uint32(r) == uiaElementUnavailable {
		return ErrStaleElement
	}
	return fmt.Errorf("accessibility: %s HRESULT 0x%08x", op, uint32(r))
}

//go:uintptrescapes
func uiaCall(obj uintptr, slot int, args ...uintptr) uintptr {
	if obj == 0 {
		return 0x80004003
	}
	vt := *(*uintptr)(unsafe.Pointer(obj))
	fn := *(*uintptr)(unsafe.Pointer(vt + uintptr(slot)*unsafe.Sizeof(uintptr(0))))
	argv := make([]uintptr, 1, len(args)+1)
	argv[0] = obj
	argv = append(argv, args...)
	r, _, _ := syscall.SyscallN(fn, argv...)
	return r
}
func uiaRelease(p uintptr) {
	if p != 0 {
		uiaCall(p, 2)
	}
}

type winUIADriver struct {
	o                            UIAOptions
	auto, walker, scope, process uintptr
}

func (d *winUIADriver) close() {
	for _, p := range []uintptr{d.scope, d.walker, d.auto} {
		uiaRelease(p)
	}
	if d.process != 0 {
		closeHandleUIA.Call(d.process)
	}
}
func (d *winUIADriver) root() uintptr     { return d.scope }
func (d *winUIADriver) release(p uintptr) { uiaRelease(p) }

func (d *winUIADriver) validWindow() error {
	if r, _, _ := isWindowUIA.Call(d.o.HWND); r == 0 {
		return ErrStaleElement
	}
	var pid uint32
	if r, _, _ := windowPID.Call(d.o.HWND, uintptr(unsafe.Pointer(&pid))); r == 0 || pid != d.o.PID {
		return ErrStaleElement
	}
	if d.process != 0 {
		// Hold a handle to the originally selected process to rule out PID reuse.
		if r, _, _ := waitProcess.Call(d.process, 0); r != 258 {
			return ErrStaleElement
		}
	}
	return nil
}
func (d *winUIADriver) elementFromWindow() (uintptr, error) {
	var out uintptr
	err := hresult("ElementFromHandle", uiaCall(d.auto, uiaElementFromHandle, d.o.HWND, uintptr(unsafe.Pointer(&out))))
	if err != nil {
		uiaRelease(out)
		return 0, err
	}
	if out == 0 {
		return 0, ErrStaleElement
	}
	return out, nil
}
func (d *winUIADriver) validateRoot() error {
	if err := d.validWindow(); err != nil {
		return err
	}
	p, err := d.elementFromWindow()
	if err != nil {
		return err
	}
	defer uiaRelease(p)
	pid, err := d.pid(p)
	if err != nil || pid != d.o.PID {
		return ErrStaleElement
	}
	eq, err := d.equal(p, d.scope)
	if err != nil {
		return err
	}
	if !eq {
		return ErrStaleElement
	}
	return nil
}
func (d *winUIADriver) equal(a, b uintptr) (bool, error) {
	var v int32
	err := hresult("CompareElements", uiaCall(d.auto, uiaCompare, a, b, uintptr(unsafe.Pointer(&v))))
	return v != 0, err
}
func (d *winUIADriver) pid(p uintptr) (uint32, error) {
	v, err := uiaInt(p, elPID)
	return uint32(v), err
}
func uiaInt(p uintptr, slot int) (int32, error) {
	var v int32
	err := hresult("UIA current property", uiaCall(p, slot, uintptr(unsafe.Pointer(&v))))
	return v, err
}
func uiaBool(p uintptr, slot int) (bool, error) { v, e := uiaInt(p, slot); return v != 0, e }
func uiaName(p uintptr) (string, error) {
	var b uintptr
	err := hresult("CurrentName", uiaCall(p, elName, uintptr(unsafe.Pointer(&b))))
	if b != 0 {
		defer bstrFree.Call(b)
	}
	if err != nil || b == 0 {
		return "", err
	}
	n, _, _ := bstrLen.Call(b)
	if n > 16384 {
		return "", ErrLimit
	}
	return string(utf16.Decode(unsafe.Slice((*uint16)(unsafe.Pointer(b)), int(n)))), nil
}
func (d *winUIADriver) walk(p uintptr, slot int) (uintptr, error) {
	var out uintptr
	if err := hresult("UIA tree walker", uiaCall(d.walker, slot, p, uintptr(unsafe.Pointer(&out)))); err != nil {
		uiaRelease(out)
		return 0, err
	}
	return out, nil
}
func (d *winUIADriver) first(p uintptr) (uintptr, error)  { return d.walk(p, walkFirst) }
func (d *winUIADriver) next(p uintptr) (uintptr, error)   { return d.walk(p, walkNext) }
func (d *winUIADriver) parent(p uintptr) (uintptr, error) { return d.walk(p, walkParent) }
func (d *winUIADriver) protected(p uintptr) (bool, error) { return uiaBool(p, elPassword) }

func pattern(p uintptr, id int, iid *syscall.GUID) (uintptr, error) {
	var out uintptr
	r := uiaCall(p, elPatternAs, uintptr(id), uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out)))
	if int32(r) < 0 {
		uiaRelease(out)
		// Unsupported patterns are not advertised. Do not hide stale element.
		if uint32(r) == uiaNoPattern || uint32(r) == 0x80004002 {
			return 0, nil
		}
		return 0, hresult("GetCurrentPatternAs", r)
	}
	return out, nil
}

var uiaRoles = []string{
	"button", "calendar", "check-box", "combo-box", "edit", "hyperlink", "image", "list-item", "list", "menu", "menu-bar", "menu-item", "progress-bar", "radio-button", "scroll-bar", "slider", "spinner", "status-bar", "tab", "tab-item", "text", "tool-bar", "tool-tip", "tree", "tree-item", "custom", "group", "thumb", "data-grid", "data-item", "document", "split-button", "window", "pane", "header", "header-item", "table", "title-bar", "separator", "semantic-zoom", "app-bar",
}

func uiaRole(n int32) string {
	if n >= 50000 && int(n-50000) < len(uiaRoles) {
		return uiaRoles[n-50000]
	}
	return "uia-control-" + strconv.FormatInt(int64(n), 10)
}

func (d *winUIADriver) read(p uintptr) (Element, error) {
	var e Element
	var err error
	role, err := uiaInt(p, elControl)
	if err != nil {
		return e, err
	}
	e.Role = uiaRole(role)
	if e.State.Protected, err = d.protected(p); err != nil {
		return e, err
	}
	// Never ask UIA for Value/TextPattern, descriptions or protected names.
	if !e.State.Protected {
		if e.Name, err = uiaName(p); err != nil {
			return e, err
		}
	}
	off, err := uiaBool(p, elOffscreen)
	if err != nil {
		return e, err
	}
	e.State.Visible, e.State.Showing = !off, !off
	if e.State.Enabled, err = uiaBool(p, elEnabled); err != nil {
		return e, err
	}
	if e.State.Focusable, err = uiaBool(p, elFocusable); err != nil {
		return e, err
	}
	if e.State.Focused, err = uiaBool(p, elFocused); err != nil {
		return e, err
	}
	var rect struct{ Left, Top, Right, Bottom int32 }
	if err = hresult("CurrentBoundingRectangle", uiaCall(p, elBounds, uintptr(unsafe.Pointer(&rect)))); err == nil {
		w, h := int64(rect.Right)-int64(rect.Left), int64(rect.Bottom)-int64(rect.Top)
		if w > 0 && h > 0 && w <= math.MaxInt32 && h <= math.MaxInt32 {
			e.Bounds = &Bounds{rect.Left, rect.Top, int32(w), int32(h)}
		}
	} else if err == ErrStaleElement {
		return e, err
	}
	if e.State.Protected {
		return e, nil
	}
	invoke, err := pattern(p, uiaInvokePattern, &iidInvoke)
	if err != nil {
		return e, err
	}
	if invoke != 0 {
		uiaRelease(invoke)
		if e.State.Enabled {
			e.Actions = append(e.Actions, ActionDescriptor{Kind: Invoke, Name: "invoke"})
		}
	}
	value, err := pattern(p, uiaValuePattern, &iidValue)
	if err != nil {
		return e, err
	}
	if value != 0 {
		readOnly, err := uiaBool(value, patternReadOnly)
		uiaRelease(value)
		if err == ErrStaleElement {
			return e, err
		}
		e.State.Editable = err == nil && !readOnly
		if e.State.Editable && e.State.Enabled {
			e.Actions = append(e.Actions, ActionDescriptor{Kind: SetText})
		}
	}
	if e.State.Focusable && e.State.Enabled {
		e.Actions = append(e.Actions, ActionDescriptor{Kind: Focus})
	}
	return e, nil
}

func (d *winUIADriver) perform(ctx context.Context, p uintptr, action Action) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Recheck security-sensitive state immediately before using a pattern.
	protected, err := d.protected(p)
	if err != nil {
		return err
	}
	if protected {
		return ErrRejected
	}
	enabled, err := uiaBool(p, elEnabled)
	if err != nil {
		return err
	}
	if !enabled {
		return ErrRejected
	}
	switch action.Kind {
	case Focus:
		focusable, err := uiaBool(p, elFocusable)
		if err != nil {
			return err
		}
		if !focusable {
			return ErrRejected
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return hresult("SetFocus", uiaCall(p, elSetFocus))
	case Invoke:
		pat, err := pattern(p, uiaInvokePattern, &iidInvoke)
		if err != nil {
			return err
		}
		if pat == 0 {
			return ErrUnsupported
		}
		defer uiaRelease(pat)
		if err := ctx.Err(); err != nil {
			return err
		}
		return hresult("Invoke", uiaCall(pat, patternInvoke))
	case SetText:
		pat, err := pattern(p, uiaValuePattern, &iidValue)
		if err != nil {
			return err
		}
		if pat == 0 {
			return ErrUnsupported
		}
		defer uiaRelease(pat)
		ro, err := uiaBool(pat, patternReadOnly)
		if err != nil {
			return err
		}
		if ro {
			return ErrRejected
		}
		text, err := syscall.UTF16FromString(action.Text)
		if err != nil {
			return ErrRejected
		}
		b, _, _ := bstrAlloc.Call(uintptr(unsafe.Pointer(&text[0])), uintptr(len(text)-1))
		if b == 0 {
			return ErrRejected
		}
		defer bstrFree.Call(b)
		if err := ctx.Err(); err != nil {
			return err
		}
		return hresult("SetValue", uiaCall(pat, patternSetValue, b))
	default:
		return ErrUnsupported
	}
}

func createWinUIA(o UIAOptions) (*winUIADriver, error) {
	d := &winUIADriver{o: o}
	fail := func(err error) (*winUIADriver, error) { d.close(); return nil, err }
	if err := d.validWindow(); err != nil {
		return fail(err)
	}
	// SYNCHRONIZE | PROCESS_QUERY_LIMITED_INFORMATION, non-inheritable.
	d.process, _, _ = openProcessUIA.Call(0x00101000, 0, uintptr(o.PID))
	if d.process == 0 {
		return fail(ErrPermission)
	}
	if err := d.validWindow(); err != nil {
		return fail(err)
	}
	r, _, _ := coCreate.Call(uintptr(unsafe.Pointer(&clsidUIA)), 0, 1, uintptr(unsafe.Pointer(&iidUIA2)), uintptr(unsafe.Pointer(&d.auto)))
	if err := hresult("CoCreateInstance IUIAutomation2", r); err != nil {
		return fail(err)
	}
	// Explicitly require timeout-capable IUIAutomation2. No hidden focus
	// when querying or invoking unrelated patterns.
	ms := uintptr(max(1, o.Limits.Timeout.Milliseconds()))
	for _, opt := range []struct {
		slot int
		v    uintptr
	}{{uiaSetAutoFocus, 0}, {uiaSetConnectionTimeout, ms}, {uiaSetTransactionTimeout, ms}} {
		if err := hresult("IUIAutomation2 configuration", uiaCall(d.auto, opt.slot, opt.v)); err != nil {
			return fail(err)
		}
	}
	if err := hresult("get_RawViewWalker", uiaCall(d.auto, uiaRawWalker, uintptr(unsafe.Pointer(&d.walker)))); err != nil || d.walker == 0 {
		if err == nil {
			err = ErrUnsupported
		}
		return fail(err)
	}
	var err error
	d.scope, err = d.elementFromWindow()
	if err != nil {
		return fail(err)
	}
	if err = d.validateRoot(); err != nil {
		return fail(err)
	}
	return d, nil
}

type uiaReply struct {
	tree Tree
	err  error
}
type uiaRequest struct {
	ctx    context.Context
	action *Action
	ref    ElementRef
	reply  chan uiaReply
}
type winUIASession struct {
	o          UIAOptions
	ops        chan uiaRequest
	stop, done chan struct{}
	once       sync.Once
}

func openUIA(ctx context.Context, o UIAOptions) (Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s := &winUIASession{o: o, ops: make(chan uiaRequest), stop: make(chan struct{}), done: make(chan struct{})}
	ready := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(s.done)
		r, _, _ := coInit.Call(0, 0) // COINIT_MULTITHREADED
		if err := hresult("CoInitializeEx MTA", r); err != nil {
			ready <- err
			return
		}
		defer coUninit.Call()
		d, err := createWinUIA(o)
		if err != nil {
			ready <- err
			return
		}
		scope := uiaScope{d: d, o: o}
		defer scope.close()
		ready <- nil
		timer := time.NewTimer(time.Hour)
		timer.Stop()
		defer timer.Stop()
		var expiry <-chan time.Time
		for {
			select {
			case <-s.stop:
				return
			case <-expiry:
				scope.clear()
				expiry = nil
			case req := <-s.ops:
				var res uiaReply
				select {
				case <-s.stop:
					req.reply <- uiaReply{err: errUIAClosed}
					return
				default:
				}
				if req.action == nil {
					res.tree, res.err = scope.snapshot(req.ctx)
				} else {
					res.err = scope.perform(req.ctx, req.ref, *req.action)
				}
				timer.Stop()
				expiry = nil
				if !scope.expires.IsZero() {
					timer.Reset(time.Until(scope.expires))
					expiry = timer.C
				}
				req.reply <- res
			}
		}
	}()
	timer := time.NewTimer(o.Limits.Timeout)
	defer timer.Stop()
	select {
	case err := <-ready:
		if err != nil {
			<-s.done
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			_ = s.Close()
			return nil, err
		}
		return s, nil
	case <-ctx.Done():
		s.once.Do(func() { close(s.stop) })
		return nil, ctx.Err()
	case <-timer.C:
		s.once.Do(func() { close(s.stop) })
		return nil, context.DeadlineExceeded
	}
}

func (s *winUIASession) Capabilities() Capabilities {
	select {
	case <-s.stop:
		return Capabilities{}
	case <-s.done:
		return Capabilities{}
	default:
		return Capabilities{Inspect: true, Actions: s.o.AllowActions}
	}
}
func (s *winUIASession) Close() error { s.once.Do(func() { close(s.stop) }); <-s.done; return nil }
func (s *winUIASession) request(ctx context.Context, a *Action, r ElementRef) uiaReply {
	ctx, cancel := context.WithTimeout(ctx, s.o.Limits.Timeout)
	defer cancel()
	q := uiaRequest{ctx: ctx, action: a, ref: r, reply: make(chan uiaReply, 1)}
	select {
	case <-ctx.Done():
		return uiaReply{err: ctx.Err()}
	case <-s.stop:
		return uiaReply{err: errUIAClosed}
	case <-s.done:
		return uiaReply{err: errUIAClosed}
	case s.ops <- q:
	}
	// Once accepted, wait for native completion. In-flight COM provider calls
	// cannot be safely force-cancelled; especially writes must never return a
	// timeout while a still-running action might execute behind the caller.
	return <-q.reply
}
func (s *winUIASession) Snapshot(ctx context.Context) (Tree, error) {
	r := s.request(ctx, nil, "")
	return r.tree, r.err
}
func (s *winUIASession) Perform(ctx context.Context, ref ElementRef, a Action) error {
	return s.request(ctx, &a, ref).err
}
