//go:build windows && (amd64 || arm64)

package windows

import (
	"context"
	"errors"
	"image"
	"runtime"
	"sync"
	"time"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	w32 "github.com/go-mswin/win32"
	win "golang.org/x/sys/windows"
)

var (
	targetUser32         = win.NewLazySystemDLL("user32.dll")
	targetDWM            = win.NewLazySystemDLL("dwmapi.dll").NewProc("DwmGetWindowAttribute")
	targetScreenToClient = targetUser32.NewProc("ScreenToClient")
	targetChild          = targetUser32.NewProc("ChildWindowFromPointEx")
	targetAncestor       = targetUser32.NewProc("GetAncestor")
	targetGUIInfo        = targetUser32.NewProc("GetGUIThreadInfo")
	targetMapVirtual     = targetUser32.NewProc("MapVirtualKeyW")
	targetMapVirtualEx   = targetUser32.NewProc("MapVirtualKeyExW")
	targetKeyboardLayout = targetUser32.NewProc("GetKeyboardLayout")
)

type targetNativePoint struct{ X, Y int32 }
type targetNativeRect struct{ L, T, R, B int32 }
type targetGUIThreadInfo struct {
	cbSize, flags                             uint32
	active, focus, capture, menu, move, caret uintptr
	rect                                      targetNativeRect
}

func lockTargetDPI() func() {
	runtime.LockOSThread()
	dpi := targetUser32.NewProc("SetThreadDpiAwarenessContext")
	var old uintptr
	if dpi.Find() == nil {
		old, _, _ = dpi.Call(^uintptr(3))
	}
	return func() {
		if old != 0 {
			dpi.Call(old)
		}
		runtime.UnlockOSThread()
	}
}
func targetBounds(hwnd uintptr) (image.Rectangle, error) {
	restore := lockTargetDPI()
	defer restore()
	if !w32.IsWindow(w32.HWND(hwnd)) || !w32.IsWindowVisible(w32.HWND(hwnd)) || w32.IsIconic(w32.HWND(hwnd)) {
		return image.Rectangle{}, desktop.ErrTargetUnavailable
	}
	if targetDWM.Find() == nil {
		var r targetNativeRect
		hr, _, _ := targetDWM.Call(hwnd, 9, uintptr(unsafe.Pointer(&r)), unsafe.Sizeof(r))
		if int32(hr) >= 0 && r.R > r.L && r.B > r.T {
			return image.Rect(int(r.L), int(r.T), int(r.R), int(r.B)), nil
		}
	}
	r, e := w32.GetWindowRect(w32.HWND(hwnd))
	if e != nil {
		return image.Rectangle{}, e
	}
	return image.Rect(int(r.Left), int(r.Top), int(r.Right), int(r.Bottom)), nil
}
func liveWinRecord(r winTargetRecord) (winTargetRecord, error) {
	w := r.window
	w.ClassName = w32.GetClassName(w32.HWND(w.ID))
	owner, e := winOwnerFor(w)
	if e != nil || owner != r.owner {
		return winTargetRecord{}, desktop.ErrTargetUnavailable
	}
	bounds, e := targetBounds(uintptr(w.ID))
	if e != nil {
		return winTargetRecord{}, e
	}
	r.target.Bounds = bounds
	return r, nil
}

// winWindowControl uses ordinary HWND-directed window messages, not hardware
// SendInput, global focus or cursor changes. A message's successful enqueue
// is not a promise that every application toolkit applies it. Callers may
// use semantic tools or a separately authorized display source as needed.
type winWindowControl struct {
	*winWindowSource
	initial         desktop.Target
	muInput         sync.Mutex
	child           uintptr
	buttons, wheels uint8
	point           image.Point
	pressed         map[uint32]uintptr
	physical        map[desktop.KeyUsage]heldWinKey
}

func (c *winWindowControl) validate(ctx context.Context) (desktop.Target, error) {
	cur, e := c.CurrentTarget(ctx)
	if e != nil {
		return desktop.Target{}, e
	}
	r, e := liveWinRecord(c.record)
	if e != nil || !c.stream.Alive() {
		return desktop.Target{}, desktop.ErrTargetUnavailable
	}
	cur.Bounds = r.target.Bounds
	if cur.Bounds.Size() != c.initial.Bounds.Size() || cur.PixelSize != c.initial.PixelSize {
		return desktop.Target{}, desktop.ErrUnsupportedInput
	}
	return cur, nil
}
func rootOf(hwnd uintptr) uintptr { r, _, _ := targetAncestor.Call(hwnd, 2); return r }
func (c *winWindowControl) owns(hwnd uintptr) bool {
	if hwnd == 0 || !c.stream.Alive() {
		return false
	}
	root := uintptr(c.record.window.ID)
	if hwnd != root && rootOf(hwnd) != root {
		return false
	}
	var pid uint32
	tid, e := win.GetWindowThreadProcessId(win.HWND(hwnd), &pid)
	return e == nil && tid != 0 && pid == c.record.owner.pid
}
func (c *winWindowControl) post(ctx context.Context, hwnd uintptr, msg uint32, w, l uintptr) error {
	if _, e := c.validate(ctx); e != nil {
		return e
	}
	if !c.owns(hwnd) {
		return desktop.ErrTargetUnavailable
	}
	if !w32.PostMessage(w32.HWND(hwnd), msg, w32.WPARAM(w), w32.LPARAM(l)) {
		return desktop.ErrUnsupportedInput
	}
	if !c.stream.Alive() {
		return desktop.ErrTargetUnavailable
	}
	return nil
}
func screenClient(hwnd uintptr, p image.Point) (image.Point, bool) {
	n := targetNativePoint{int32(p.X), int32(p.Y)}
	r, _, _ := targetScreenToClient.Call(hwnd, uintptr(unsafe.Pointer(&n)))
	return image.Pt(int(n.X), int(n.Y)), r != 0
}
func clientContains(hwnd uintptr, p image.Point) bool {
	r, e := w32.GetClientRect(w32.HWND(hwnd))
	return e == nil && p.X >= int(r.Left) && p.X < int(r.Right) && p.Y >= int(r.Top) && p.Y < int(r.Bottom)
}
func pointPacked(p image.Point) (uintptr, bool) {
	if p.X < -32768 || p.X > 32767 || p.Y < -32768 || p.Y > 32767 {
		return 0, false
	}
	return uintptr(uint32(uint16(int16(p.X))) | uint32(uint16(int16(p.Y)))<<16), true
}
func (c *winWindowControl) at(global image.Point) (uintptr, image.Point, error) {
	child := uintptr(c.record.window.ID)
	for i := 0; i < 16; i++ {
		p, ok := screenClient(child, global)
		if !ok || !clientContains(child, p) || !c.owns(child) {
			return 0, image.Point{}, desktop.ErrUnsupportedInput
		}
		packed := uintptr(uint64(uint32(int32(p.X))) | uint64(uint32(int32(p.Y)))<<32)
		next, _, _ := targetChild.Call(child, packed, 7)
		if next == 0 || next == child {
			return child, p, nil
		}
		if !c.owns(next) {
			return 0, image.Point{}, desktop.ErrUnsupportedInput
		}
		child = next
	}
	return 0, image.Point{}, desktop.ErrUnsupportedInput
}
func (c *winWindowControl) keyTarget() uintptr {
	root := uintptr(c.record.window.ID)
	if c.owns(c.child) {
		return c.child
	}
	var g targetGUIThreadInfo
	g.cbSize = uint32(unsafe.Sizeof(g))
	ok, _, _ := targetGUIInfo.Call(uintptr(c.record.owner.tid), uintptr(unsafe.Pointer(&g)))
	if ok != 0 && c.owns(g.focus) {
		return g.focus
	}
	return root
}
func xKeysymVK(k uint32) (uint32, bool) {
	if k >= 'a' && k <= 'z' {
		return k - 32, true
	}
	if k >= 'A' && k <= 'Z' || k >= '0' && k <= '9' || k == ' ' {
		return k, true
	}
	if k >= 0xffbe && k <= 0xffc9 {
		return 0x70 + k - 0xffbe, true
	}
	v, ok := map[uint32]uint32{0xff08: 8, 0xff09: 9, 0xff0d: 13, 0xff1b: 27, 0xff50: 36, 0xff51: 37, 0xff52: 38, 0xff53: 39, 0xff54: 40, 0xff55: 33, 0xff56: 34, 0xff57: 35, 0xff63: 45, 0xffff: 46, 0xffe1: 16, 0xffe2: 16, 0xffe3: 17, 0xffe4: 17, 0xffe9: 18, 0xffea: 18, 0xffe5: 20, 0xff61: 44, 0xff13: 19, 0xff7f: 144, 0xff14: 145}[k]
	return v, ok
}
func (c *winWindowControl) key(ctx context.Context, v uint32, down bool) error {
	if c.pressed == nil {
		c.pressed = make(map[uint32]uintptr)
	}
	dest := c.keyTarget()
	if old, ok := c.pressed[v]; ok {
		dest = old
	} else if !down {
		return nil
	}
	scan, _, _ := targetMapVirtual.Call(uintptr(v), 0)
	l := uintptr(1) | (scan&0xff)<<16
	switch v {
	case 33, 34, 35, 36, 37, 38, 39, 40, 45, 46:
		l |= 1 << 24
	}
	msg := uint32(0x100)
	if !down {
		msg = 0x101
		l |= 3 << 30
	} else if _, ok := c.pressed[v]; ok {
		l |= 1 << 30
	}
	if e := c.post(ctx, dest, msg, uintptr(v), l); e != nil {
		return e
	}
	if down {
		c.pressed[v] = dest
	} else {
		delete(c.pressed, v)
	}
	return nil
}

// HID keyboard usages map to Set-1 scan codes, then the target GUI thread's
// keyboard layout determines its virtual key. This preserves physical
// position; unsupported usages are not guessed.
type heldWinKey struct {
	dest     uintptr
	vk, scan uint32
	extended bool
}

func hidScan(u desktop.KeyUsage) (uint32, bool, bool) {
	if u >= 0x04 && u <= 0x1d {
		return uint32([]byte{0x1e, 0x30, 0x2e, 0x20, 0x12, 0x21, 0x22, 0x23, 0x17, 0x24, 0x25, 0x26, 0x32, 0x31, 0x18, 0x19, 0x10, 0x13, 0x1f, 0x14, 0x16, 0x2f, 0x11, 0x2d, 0x15, 0x2c}[u-0x04]), false, true
	}
	if u >= 0x1e && u <= 0x27 {
		return uint32(u-0x1e) + 2, false, true
	}
	if u >= 0x3a && u <= 0x43 {
		return uint32(u-0x3a) + 0x3b, false, true
	}
	v, ok := map[desktop.KeyUsage]uint32{0x28: 0x1c, 0x29: 1, 0x2a: 0x0e, 0x2b: 0x0f, 0x2c: 0x39, 0x2d: 0x0c, 0x2e: 0x0d, 0x2f: 0x1a, 0x30: 0x1b, 0x31: 0x2b, 0x33: 0x27, 0x34: 0x28, 0x35: 0x29, 0x36: 0x33, 0x37: 0x34, 0x38: 0x35, 0x39: 0x3a, 0x44: 0x57, 0x45: 0x58, 0x49: 0xe052, 0x4a: 0xe047, 0x4b: 0xe049, 0x4c: 0xe053, 0x4d: 0xe04f, 0x4e: 0xe051, 0x4f: 0xe04d, 0x50: 0xe04b, 0x51: 0xe050, 0x52: 0xe048, 0xe0: 0x1d, 0xe1: 0x2a, 0xe2: 0x38, 0xe3: 0xe05b, 0xe4: 0xe01d, 0xe5: 0x36, 0xe6: 0xe038, 0xe7: 0xe05c}[u]
	return v & 0xff, v >= 0xe000, ok
}
func (c *winWindowControl) sendPhysical(ctx context.Context, k heldWinKey, down, repeat bool) error {
	l := uintptr(1) | uintptr(k.scan&0xff)<<16
	if k.extended {
		l |= 1 << 24
	}
	msg := uint32(0x100)
	if !down {
		msg = 0x101
		l |= 3 << 30
	} else if repeat {
		l |= 1 << 30
	}
	return c.post(ctx, k.dest, msg, uintptr(k.vk), l)
}
func (c *winWindowControl) KeyPhysical(ctx context.Context, u desktop.KeyUsage, down bool) error {
	restore := lockTargetDPI()
	defer restore()
	c.muInput.Lock()
	defer c.muInput.Unlock()
	t, e := c.validate(ctx)
	if e != nil {
		return e
	}
	if !t.Input.PhysicalKeys {
		return desktop.ErrUnsupportedInput
	}
	if c.physical == nil {
		c.physical = make(map[desktop.KeyUsage]heldWinKey)
	}
	k, held := c.physical[u]
	if !held && !down {
		return nil
	}
	if !held {
		scan, extended, ok := hidScan(u)
		if !ok {
			return desktop.ErrUnsupportedInput
		}
		dest := c.keyTarget()
		var pid uint32
		tid, e := win.GetWindowThreadProcessId(win.HWND(dest), &pid)
		if e != nil || pid != c.record.owner.pid {
			return desktop.ErrTargetUnavailable
		}
		layout, _, _ := targetKeyboardLayout.Call(uintptr(tid))
		native := scan
		if extended {
			native |= 0xe000
		}
		vk, _, _ := targetMapVirtualEx.Call(uintptr(native), 3, layout)
		if vk == 0 {
			return desktop.ErrUnsupportedInput
		}
		k = heldWinKey{dest: dest, vk: uint32(vk), scan: scan, extended: extended}
	}
	if e = c.sendPhysical(ctx, k, down, held); e != nil {
		return e
	}
	if down {
		c.physical[u] = k
	} else {
		delete(c.physical, u)
	}
	return nil
}

func (c *winWindowControl) mouseMask(buttons uint8) uintptr {
	m := uintptr(0)
	if buttons&1 != 0 {
		m |= 1
	}
	if buttons&2 != 0 {
		m |= 16
	}
	if buttons&4 != 0 {
		m |= 2
	}
	_, shift := c.pressed[16]
	_, ls := c.physical[desktop.KeyUsageLeftShift]
	_, rs := c.physical[desktop.KeyUsageRightShift]
	if shift || ls || rs {
		m |= 4
	}
	_, control := c.pressed[17]
	_, lc := c.physical[desktop.KeyUsageLeftControl]
	_, rc := c.physical[desktop.KeyUsageRightControl]
	if control || lc || rc {
		m |= 8
	}
	return m
}
func (c *winWindowControl) pointer(ctx context.Context, t desktop.Target, e desktop.Event) error {
	if !t.Input.Pointer || t.Bounds.Size() != t.PixelSize || !e.Position.In(image.Rectangle{Max: t.PixelSize}) {
		return desktop.ErrUnsupportedInput
	}
	global := t.Bounds.Min.Add(e.Position)
	child, local, err := c.at(global)
	if err != nil {
		return err
	}
	// Maintain the selected child only while a button is synthetically held.
	// Never acquire native global mouse capture or alter system focus.
	if c.buttons&7 != 0 && c.owns(c.child) {
		child = c.child
		var ok bool
		local, ok = screenClient(child, global)
		if !ok {
			return desktop.ErrUnsupportedInput
		}
	}
	lp, ok := pointPacked(local)
	if !ok {
		return desktop.ErrUnsupportedInput
	}
	c.point = local
	if err = c.post(ctx, child, 0x200, c.mouseMask(c.buttons), lp); err != nil {
		return err
	}
	want := e.Buttons & 7
	for _, b := range []struct {
		bit      uint8
		down, up uint32
	}{{1, 0x201, 0x202}, {2, 0x207, 0x208}, {4, 0x204, 0x205}} {
		old, on := c.buttons&b.bit != 0, want&b.bit != 0
		if old == on {
			continue
		}
		msg := b.up
		next := c.buttons &^ b.bit
		if on {
			msg = b.down
			next = c.buttons | b.bit
		}
		if err = c.post(ctx, child, msg, c.mouseMask(next), lp); err != nil {
			return err
		}
		c.buttons = next
		c.child = child
	}
	edges := e.Buttons & 0x78 &^ c.wheels
	c.wheels = e.Buttons & 0x78
	for _, w := range []struct {
		bit   uint8
		msg   uint32
		delta int16
	}{{8, 0x20a, 120}, {16, 0x20a, -120}, {32, 0x20e, -120}, {64, 0x20e, 120}} {
		if edges&w.bit != 0 {
			screen, ok := pointPacked(global)
			if !ok {
				return desktop.ErrUnsupportedInput
			}
			if err = c.post(ctx, child, w.msg, c.mouseMask(c.buttons)|uintptr(uint16(w.delta))<<16, screen); err != nil {
				return err
			}
		}
	}
	return nil
}
func (c *winWindowControl) Input(ctx context.Context, e desktop.Event) error {
	restore := lockTargetDPI()
	defer restore()
	c.muInput.Lock()
	defer c.muInput.Unlock()
	t, err := c.validate(ctx)
	if err != nil {
		return err
	}
	switch e.Kind {
	case desktop.Pointer:
		return c.pointer(ctx, t, e)
	case desktop.Scroll:
		return c.scroll(ctx, t, e)
	case desktop.Key:
		if !t.Input.Keys {
			return desktop.ErrUnsupportedInput
		}
		v, ok := xKeysymVK(e.Keysym)
		if !ok {
			return desktop.ErrUnsupportedInput
		}
		return c.key(ctx, v, e.Down)
	default:
		return desktop.ErrUnsupportedInput
	}
}
func (c *winWindowControl) TypeText(ctx context.Context, text string) error {
	restore := lockTargetDPI()
	defer restore()
	c.muInput.Lock()
	defer c.muInput.Unlock()
	t, e := c.validate(ctx)
	if e != nil {
		return e
	}
	if len(c.pressed) > 0 || len(c.physical) > 0 {
		return desktop.ErrControlBusy
	}
	if !t.Input.Text || len(text) > 64*1024 || !utf8.ValidString(text) {
		return desktop.ErrUnsupportedInput
	}
	units := utf16.Encode([]rune(text))
	for _, u := range units {
		if u == 0 {
			return desktop.ErrUnsupportedInput
		}
	}
	dest := c.keyTarget()
	for _, u := range units {
		if u == 0 {
			return desktop.ErrUnsupportedInput
		}
		if e = c.post(ctx, dest, 0x102, uintptr(u), 1); e != nil {
			return e
		}
	}
	return nil
}
func (c *winWindowControl) ResetInput(ctx context.Context) error {
	restore := lockTargetDPI()
	defer restore()
	c.muInput.Lock()
	defer c.muInput.Unlock()
	if !c.stream.Alive() {
		c.buttons = 0
		c.wheels = 0
		clear(c.pressed)
		clear(c.physical)
		return nil
	}
	var errs []error
	for usage, held := range c.physical {
		errs = append(errs, c.sendPhysical(ctx, held, false, true))
		delete(c.physical, usage)
	}
	for v := range c.pressed {
		errs = append(errs, c.key(ctx, v, false))
		delete(c.pressed, v)
	}
	if lp, ok := pointPacked(c.point); ok && c.owns(c.child) {
		for _, b := range []struct {
			bit uint8
			msg uint32
		}{{1, 0x202}, {2, 0x208}, {4, 0x205}} {
			if c.buttons&b.bit != 0 {
				c.buttons &^= b.bit
				errs = append(errs, c.post(ctx, c.child, b.msg, c.mouseMask(c.buttons), lp))
			}
		}
	}
	c.buttons = 0
	c.wheels = 0
	return errors.Join(errs...)
}
func (c *winWindowControl) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	_ = c.ResetInput(ctx)
	return c.winWindowSource.Close()
}

type winWindowNativeControl struct{ *winWindowControl }

func (c *winWindowNativeControl) SnapshotSurface(ctx context.Context) (frame.SurfaceFrame, <-chan struct{}, error) {
	return (&winWindowNativeSource{c.winWindowSource}).SnapshotSurface(ctx)
}
func (c *winWindowNativeControl) VisualSnapshot(ctx context.Context) (frame.PixelFrame, frame.SurfaceFrame, <-chan struct{}, error) {
	return (&winWindowNativeSource{c.winWindowSource}).VisualSnapshot(ctx)
}

var _ desktop.InputSink = (*winWindowControl)(nil)
var _ desktop.TextSink = (*winWindowControl)(nil)
var _ desktop.PhysicalKeySink = (*winWindowControl)(nil)
var _ desktop.InputResetter = (*winWindowControl)(nil)
var _ frame.SurfaceSource = (*winWindowNativeControl)(nil)

func (c *winWindowControl) ScrollCapabilities() desktop.ScrollUnit { return desktop.ScrollWheel120 }
func (c *winWindowControl) scroll(ctx context.Context, t desktop.Target, e desktop.Event) error {
	if err := e.ValidateScroll(); err != nil {
		return err
	}
	if e.ScrollUnit != desktop.ScrollWheel120 || !t.Input.Pointer || t.Bounds.Size() != t.PixelSize || !e.Position.In(image.Rectangle{Max: t.PixelSize}) {
		return desktop.ErrUnsupportedInput
	}
	global := t.Bounds.Min.Add(e.Position)
	child, _, err := c.at(global)
	if err != nil {
		return err
	}
	if c.buttons&7 != 0 && c.owns(c.child) {
		child = c.child
	}
	screen, ok := pointPacked(global)
	if !ok {
		return desktop.ErrUnsupportedInput
	}
	for _, axis := range []struct {
		msg   uint32
		delta int32
	}{{0x20a, -e.ScrollY}, {0x20e, e.ScrollX}} {
		if axis.delta != 0 {
			if err := c.post(ctx, child, axis.msg, c.mouseMask(c.buttons)|uintptr(uint16(int16(axis.delta)))<<16, screen); err != nil {
				return err
			}
		}
	}
	return nil
}
