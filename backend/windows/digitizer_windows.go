//go:build windows

package windows

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"github.com/VaalaCat/go-desktop/backend/internal/control"
	"github.com/VaalaCat/go-desktop/desktop"
)

var (
	pointerUser32  = syscall.NewLazyDLL("user32.dll")
	createPointer  = pointerUser32.NewProc("CreateSyntheticPointerDevice")
	injectPointer  = pointerUser32.NewProc("InjectSyntheticPointerInput")
	destroyPointer = pointerUser32.NewProc("DestroySyntheticPointerDevice")
	pointerMetric  = pointerUser32.NewProc("GetSystemMetrics")
	pointerDPI     = pointerUser32.NewProc("SetThreadDpiAwarenessContext")
)

// The pointer union ABI below is specifically Windows amd64 and arm64.
func digitizerAvailable() bool {
	return unsafe.Sizeof(uintptr(0)) == 8 && createPointer.Find() == nil && injectPointer.Find() == nil && destroyPointer.Find() == nil && pointerMetric.Find() == nil && pointerDPI.Find() == nil
}
func digitizerCaps() desktop.PointerCapabilities {
	if !digitizerAvailable() {
		return desktop.PointerCapabilities{}
	}
	return desktop.PointerCapabilities{MaxTouches: maxSyntheticTouches, TouchPressure: true, Pen: true, PenPressure: true, PenTilt: true, PenHover: true}
}

type winDigitizer struct {
	mu                     sync.Mutex
	layout                 func() (control.Geometry, error)
	size                   image.Point
	touchHandle, penHandle uintptr
	touch                  digitizerTouchState
	pen                    digitizerPenState
	closed                 bool
	geometry               desktop.InputGeometry
	origin                 image.Point
	originKnown            bool
}

func newWinDigitizer(size image.Point, layout func() (control.Geometry, error)) *winDigitizer {
	return &winDigitizer{layout: layout, size: size, geometry: desktop.InputGeometry{Generation: 1, Size: size}, touch: make(digitizerTouchState)}
}
func getPointerMetric(i uintptr) int { r, _, _ := pointerMetric.Call(i); return int(int32(r)) }
func (d *winDigitizer) geometryLocked(ctx context.Context) (desktop.InputGeometry, error) {
	if d.closed || !digitizerAvailable() {
		return desktop.InputGeometry{}, desktop.ErrUnsupportedInput
	}
	if e := ctx.Err(); e != nil {
		return desktop.InputGeometry{}, e
	}
	g, e := d.layout()
	if e != nil {
		d.resetLocked()
		return desktop.InputGeometry{}, fmt.Errorf("%w: %v", desktop.ErrStaleInputGeometry, e)
	}
	// InjectSyntheticPointerInput expects coordinates relative to the virtual
	// screen's top-left; the monitor rectangle itself is global.
	ox, oy := getPointerMetric(76), getPointerMetric(77)
	w, h := getPointerMetric(78), getPointerMetric(79)
	origin := image.Pt(int(g.X)-ox, int(g.Y)-oy)
	if !origin.In(image.Rect(0, 0, w, h)) || !origin.Add(d.size.Sub(image.Pt(1, 1))).In(image.Rect(0, 0, w, h)) {
		d.resetLocked()
		return desktop.InputGeometry{}, desktop.ErrStaleInputGeometry
	}
	if d.originKnown && d.origin != origin {
		d.resetLocked()
		d.geometry.Generation++
	}
	d.origin, d.originKnown = origin, true
	return d.geometry, nil
}

// Physical pixel coordinates must not be virtualized for a mixed-DPI
// multi-monitor desktop. Keep the awareness context on the owning thread
// for monitor queries and injection; always restore it.
func physicalPointerThread() (func(), error) {
	if !digitizerAvailable() {
		return nil, desktop.ErrUnsupportedInput
	}
	runtime.LockOSThread()
	previous, _, e := pointerDPI.Call(^uintptr(3)) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2
	if previous == 0 {
		runtime.UnlockOSThread()
		return nil, fmt.Errorf("windows: digitizer DPI context: %w", e)
	}
	return func() { pointerDPI.Call(previous); runtime.UnlockOSThread() }, nil
}
func (d *winDigitizer) Geometry(ctx context.Context) (desktop.InputGeometry, error) {
	restore, e := physicalPointerThread()
	if e != nil {
		return desktop.InputGeometry{}, e
	}
	defer restore()
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.geometryLocked(ctx)
}
func digitizerFailure(op string, e error) error {
	if errors.Is(e, syscall.ERROR_ACCESS_DENIED) || errors.Is(e, syscall.Errno(1314)) {
		return fmt.Errorf("windows: %s digitizer: %w: %v", op, desktop.ErrPermissionRequired, e)
	}
	return fmt.Errorf("windows: %s digitizer: %w", op, e)
}
func newPointerDevice(typ, count uintptr) (uintptr, error) {
	r, _, e := createPointer.Call(typ, count, 3) // POINTER_FEEDBACK_NONE
	if r == 0 {
		return 0, digitizerFailure("create", e)
	}
	return r, nil
}

// POINTER_TYPE_INFO = UINT32 type, alignment padding, then the 144-byte
// POINTER_TOUCH_INFO union arm. POINTER_INFO is 96 bytes on Windows 64-bit.
const pointerInfoSize = 152

type pointerRecord struct {
	_    [0]uint64
	data [pointerInfoSize]byte
}

var _ [pointerInfoSize - int(unsafe.Sizeof(pointerRecord{}))]byte
var _ [int(unsafe.Sizeof(pointerRecord{})) - pointerInfoSize]byte

func u32(b []byte, at int, v uint32) { binary.LittleEndian.PutUint32(b[at:at+4], v) }
func pointerRecordBase(typ, id, flags uint32, pt image.Point) pointerRecord {
	var b pointerRecord
	u32(b.data[:], 0, typ)
	u32(b.data[:], 8, typ)
	u32(b.data[:], 12, id)
	u32(b.data[:], 20, flags)
	u32(b.data[:], 40, uint32(int32(pt.X)))
	u32(b.data[:], 44, uint32(int32(pt.Y)))
	return b
}
func touchRecord(c digitizerContact) pointerRecord {
	b := pointerRecordBase(pointerTouch, c.slot, c.flags, c.point)
	if c.hasPressure {
		u32(b.data[:], 108, 4) // TOUCH_MASK_PRESSURE
		u32(b.data[:], 148, uint32(c.pressure)*1024/65535)
	}
	return b
}
func penRecord(p desktop.PenEvent, flags uint32, pt image.Point) pointerRecord {
	b := pointerRecordBase(pointerPen, 1, flags, pt)
	var penFlags, mask uint32
	if p.Barrel {
		penFlags |= 1
	}
	if p.Eraser {
		penFlags |= 2 | 4
	}
	if p.HasPressure {
		mask |= 1
		u32(b.data[:], 112, uint32(p.Pressure)*1024/65535)
	}
	if p.HasTilt {
		mask |= 4 | 8
		u32(b.data[:], 120, uint32(int32(p.TiltX)))
		u32(b.data[:], 124, uint32(int32(p.TiltY)))
	}
	u32(b.data[:], 104, penFlags)
	u32(b.data[:], 108, mask)
	return b
}
func sendPointers(h uintptr, records []pointerRecord) error {
	if len(records) == 0 {
		return nil
	}
	r, _, e := injectPointer.Call(h, uintptr(unsafe.Pointer(&records[0])), uintptr(len(records)))
	runtime.KeepAlive(records)
	if r == 0 {
		return digitizerFailure("inject", e)
	}
	return nil
}
func (d *winDigitizer) Touch(ctx context.Context, f desktop.TouchFrame) error {
	if e := f.Validate(); e != nil {
		return e
	}
	restore, e := physicalPointerThread()
	if e != nil {
		return e
	}
	defer restore()
	d.mu.Lock()
	defer d.mu.Unlock()
	g, e := d.geometryLocked(ctx)
	if e != nil {
		return e
	}
	if g != f.Geometry {
		return desktop.ErrStaleInputGeometry
	}
	next, plan, e := d.touch.plan(f.Contacts, d.origin)
	if e != nil {
		return e
	}
	if d.touchHandle == 0 {
		d.touchHandle, e = newPointerDevice(pointerTouch, maxSyntheticTouches)
		if e != nil {
			return e
		}
	}
	var records [maxSyntheticTouches]pointerRecord
	for i, c := range plan {
		records[i] = touchRecord(c)
	}
	if e = sendPointers(d.touchHandle, records[:len(plan)]); e != nil {
		// On an uncertain injection failure destroy the affected virtual
		// device instead of reusing a possibly invalid native pointer state.
		d.resetLocked()
		return e
	}
	d.touch = next
	return nil
}
func (d *winDigitizer) Pen(ctx context.Context, p desktop.PenEvent) error {
	if e := p.Validate(); e != nil {
		return e
	}
	restore, e := physicalPointerThread()
	if e != nil {
		return e
	}
	defer restore()
	d.mu.Lock()
	defer d.mu.Unlock()
	g, e := d.geometryLocked(ctx)
	if e != nil {
		return e
	}
	if g != p.Geometry {
		return desktop.ErrStaleInputGeometry
	}
	next, flags, pt, e := d.pen.plan(p, d.origin)
	if e != nil {
		return e
	}
	if d.penHandle == 0 {
		d.penHandle, e = newPointerDevice(pointerPen, 1)
		if e != nil {
			return e
		}
	}
	if e = sendPointers(d.penHandle, []pointerRecord{penRecord(p, flags, pt)}); e != nil {
		d.resetLocked()
		return e
	}
	d.pen = next
	return nil
}

// Best-effort native end frames precede destroying our own virtual devices.
// Do not inject at new coordinates if the mapping is stale.
func (d *winDigitizer) resetLocked() {
	if d.touchHandle != 0 {
		destroyPointer.Call(d.touchHandle)
		d.touchHandle = 0
	}
	if d.penHandle != 0 {
		destroyPointer.Call(d.penHandle)
		d.penHandle = 0
	}
	clear(d.touch)
	d.pen = digitizerPenState{}
}
func (d *winDigitizer) Reset(ctx context.Context, close bool) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	var e error
	if d.touchHandle != 0 || d.penHandle != 0 {
		restore, threadErr := physicalPointerThread()
		if threadErr != nil {
			d.resetLocked()
			d.closed = close || d.closed
			return threadErr
		}
		defer restore()
		// Mapping is checked before releasing; it may destroy devices itself.
		_, e = d.geometryLocked(ctx)
		if e == nil {
			if d.touchHandle != 0 {
				var records [maxSyntheticTouches]pointerRecord
				i := 0
				for _, c := range d.touch {
					c.flags = pointerUp | pointerCanceled
					records[i] = touchRecord(c)
					i++
				}
				e = sendPointers(d.touchHandle, records[:i])
			}
			if d.penHandle != 0 && d.pen.active {
				flags := uint32(pointerUpdate | pointerCanceled)
				if d.pen.down {
					flags = pointerUp | pointerCanceled
				}
				e = errors.Join(e, sendPointers(d.penHandle, []pointerRecord{penRecord(d.pen.event, flags, d.pen.point)}))
			}
		}
	}
	d.resetLocked()
	d.closed = close || d.closed
	return e
}

func (d *controlled) PointerCapabilities() desktop.PointerCapabilities { return digitizerCaps() }
func (d *controlled) InputGeometry(ctx context.Context) (desktop.InputGeometry, error) {
	return d.digitizer.Geometry(ctx)
}
func (d *controlled) Touch(ctx context.Context, f desktop.TouchFrame) error {
	return d.digitizer.Touch(ctx, f)
}
func (d *controlled) Pen(ctx context.Context, p desktop.PenEvent) error {
	return d.digitizer.Pen(ctx, p)
}
