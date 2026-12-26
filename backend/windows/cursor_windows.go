//go:build windows

package windows

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"runtime"
	"time"
	"unsafe"

	cursorbackend "github.com/VaalaCat/go-desktop/backend/internal/cursor"
	"github.com/VaalaCat/go-desktop/desktop"
	sc "github.com/go-mswin/screencapture"
	"github.com/go-mswin/win32"
)

// Use Win32 GetCursorInfo/GetIconInfo on an explicitly requested cursor-free
// GDI capture. DXGI desktop duplication may already contain a software pointer;
// this Win32 query is not paired to DXGI's pointer metadata, so never attach it
// to a DXGI stream (which could render a second cursor).
var (
	cursorGetInfo      = win32.User32.NewProc("GetCursorInfo")
	cursorGetIcon      = win32.User32.NewProc("GetIconInfo")
	cursorSetThreadDPI = win32.User32.NewProc("SetThreadDpiAwarenessContext")
	cursorGetDC        = win32.User32.NewProc("GetDC")
	cursorReleaseDC    = win32.User32.NewProc("ReleaseDC")
	cursorGetObject    = win32.Gdi32.NewProc("GetObjectW")
	cursorGetDIBits    = win32.Gdi32.NewProc("GetDIBits")
	cursorDeleteObject = win32.Gdi32.NewProc("DeleteObject")
)

type cursorInfo struct {
	Size, Flags uint32
	Handle      uintptr
	Position    win32.Point
}
type cursorBitmap struct {
	Type, Width, Height, WidthBytes int32
	Planes, BitsPixel               uint16
	Bits                            uintptr
}

func winCursorAvailable() bool {
	return cursorGetInfo.Find() == nil && cursorGetIcon.Find() == nil && cursorSetThreadDPI.Find() == nil && cursorGetDC.Find() == nil && cursorReleaseDC.Find() == nil && cursorGetObject.Find() == nil && cursorGetDIBits.Find() == nil && cursorDeleteObject.Find() == nil
}

type winCursorSampler struct {
	display     sc.Display
	value       desktop.Cursor
	lastHandle  uintptr
	lastShape   time.Time
	serial      uint64
	unsupported bool
}

func newWinCursor(d sc.Display) (*cursorbackend.Poller, error) {
	if !winCursorAvailable() {
		return nil, desktop.ErrCursorUnavailable
	}
	if d.Bounds.W != d.PixelWidth || d.Bounds.H != d.PixelHeight || (d.Rotation != sc.RotationIdentity && d.Rotation != sc.RotationUnspecified) {
		return nil, fmt.Errorf("windows: independent cursor only supported for unrotated native pixel GDI capture")
	}
	s := &winCursorSampler{display: d}
	if _, e := s.sample(); e != nil {
		return nil, e
	}
	return cursorbackend.New(s.sample), nil
}

func (s *winCursorSampler) sample() (desktop.Cursor, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	// A library cannot assume its host process's DPI context. Temporarily
	// match the native-pixel monitor/capture coordinate system, then restore.
	prior, _, e := cursorSetThreadDPI.Call(win32.DPIAwarenessPerMonitorV2)
	if prior == 0 {
		return desktop.Cursor{}, fmt.Errorf("windows: cursor DPI context: %w", e)
	}
	defer cursorSetThreadDPI.Call(prior)
	g, e := monitorGeometry(s.display.ID, s.display.DeviceName, s.display.Rotation)
	if e != nil {
		return desktop.Cursor{}, e
	}
	if g.W != float64(s.display.PixelWidth) || g.H != float64(s.display.PixelHeight) || g.Rotation != 0 ||
		g.X != float64(s.display.Bounds.X) || g.Y != float64(s.display.Bounds.Y) {
		return desktop.Cursor{}, fmt.Errorf("windows: cursor monitor geometry changed; reopen")
	}
	var ci cursorInfo
	ci.Size = uint32(unsafe.Sizeof(ci))
	ok, _, e := cursorGetInfo.Call(uintptr(unsafe.Pointer(&ci)))
	if ok == 0 {
		return desktop.Cursor{}, fmt.Errorf("windows: GetCursorInfo: %w", e)
	}
	v := s.value
	v.Position = image.Pt(int(ci.Position.X)-s.display.Bounds.X, int(ci.Position.Y)-s.display.Bounds.Y)
	v.Visible = ci.Flags&1 != 0 && ci.Handle != 0 && v.Position.In(image.Rect(0, 0, s.display.PixelWidth, s.display.PixelHeight))
	if !v.Visible {
		s.value = v
		return v, nil
	}
	// HCURSOR normally changes when the shape changes. Occasionally re-read
	// for handle reuse/animated cursors; no screen image is read here.
	if (v.Shape != nil || s.unsupported) && ci.Handle == s.lastHandle && time.Since(s.lastShape) < 100*time.Millisecond {
		if s.unsupported {
			v.Visible = false
		}
		s.value = v
		return v, nil
	}
	shape, hot, e := winCursorShape(ci.Handle)
	if errors.Is(e, cursorbackend.ErrXORCursor) {
		// Exact destination inversion cannot be represented by this contract.
		// Keep the stream running, but hide unsupported pointer shapes until
		// the next supported native cursor arrives.
		s.lastHandle = ci.Handle
		s.lastShape = time.Now()
		s.unsupported = true
		v.Visible = false
		v.Shape = nil
		s.value = v
		return v, nil
	}
	if e != nil {
		return desktop.Cursor{}, e
	}
	if v.Shape == nil || shape.Bounds() != v.Shape.Bounds() || hot != v.Hotspot || !bytes.Equal(shape.Pix, v.Shape.Pix) {
		s.serial++
		v.Shape = shape
		v.Hotspot = hot
		v.ShapeID = s.serial
	}
	s.lastHandle = ci.Handle
	s.lastShape = time.Now()
	s.unsupported = false
	s.value = v
	return v, nil
}
func winCursorShape(handle uintptr) (*image.NRGBA, image.Point, error) {
	var icon win32.IconInfo
	ok, _, e := cursorGetIcon.Call(handle, uintptr(unsafe.Pointer(&icon)))
	if ok == 0 {
		return nil, image.Point{}, fmt.Errorf("windows: GetIconInfo: %w", e)
	}
	// Only these copied bitmaps belong to us; the HCURSOR is system-owned.
	if icon.HbmColor != 0 {
		defer cursorDeleteObject.Call(uintptr(icon.HbmColor))
	}
	if icon.HbmMask != 0 {
		defer cursorDeleteObject.Call(uintptr(icon.HbmMask))
	}
	mask, w, mh, e := cursorBitmapPixels(uintptr(icon.HbmMask))
	if e != nil {
		return nil, image.Point{}, e
	}
	h := mh
	var pix []byte
	if icon.HbmColor != 0 {
		var pw, ph int
		pix, pw, ph, e = cursorBitmapPixels(uintptr(icon.HbmColor))
		if e != nil {
			return nil, image.Point{}, e
		}
		if pw != w || ph != h {
			return nil, image.Point{}, desktop.ErrCursorUnavailable
		}
	} else {
		if mh%2 != 0 {
			return nil, image.Point{}, desktop.ErrCursorUnavailable
		}
		h = mh / 2
	}
	hot := image.Pt(int(icon.XHotspot), int(icon.YHotspot))
	if !hot.In(image.Rect(0, 0, w, h)) {
		return nil, image.Point{}, desktop.ErrCursorUnavailable
	}
	shape, e := cursorbackend.Win32Shape(pix, mask, w, h)
	return shape, hot, e
}
func cursorBitmapPixels(handle uintptr) ([]byte, int, int, error) {
	if handle == 0 {
		return nil, 0, 0, desktop.ErrCursorUnavailable
	}
	var b cursorBitmap
	n, _, e := cursorGetObject.Call(handle, unsafe.Sizeof(b), uintptr(unsafe.Pointer(&b)))
	if n != unsafe.Sizeof(b) {
		return nil, 0, 0, fmt.Errorf("windows: cursor GetObject: %w", e)
	}
	w, h := int(b.Width), int(b.Height)
	if w <= 0 || h <= 0 || w > desktop.MaxCursorDimension || h > 2*desktop.MaxCursorDimension {
		return nil, 0, 0, desktop.ErrCursorUnavailable
	}
	dc, _, e := cursorGetDC.Call(0)
	if dc == 0 {
		return nil, 0, 0, fmt.Errorf("windows: cursor GetDC: %w", e)
	}
	defer cursorReleaseDC.Call(0, dc)
	info := win32.BitmapInfoHeader{BiSize: uint32(unsafe.Sizeof(win32.BitmapInfoHeader{})), BiWidth: int32(w), BiHeight: -int32(h), BiPlanes: 1, BiBitCount: 32}
	pix := make([]byte, w*h*4)
	n, _, e = cursorGetDIBits.Call(dc, handle, 0, uintptr(h), uintptr(unsafe.Pointer(&pix[0])), uintptr(unsafe.Pointer(&info)), 0)
	runtime.KeepAlive(pix)
	if n != uintptr(h) {
		return nil, 0, 0, fmt.Errorf("windows: cursor GetDIBits: %w", e)
	}
	return pix, w, h, nil
}
func (d *captured) CursorSnapshot(ctx context.Context) (desktop.Cursor, <-chan struct{}, error) {
	if c, ok := d.gpu.(desktop.CursorSource); ok {
		return c.CursorSnapshot(ctx)
	}
	if c, ok := d.cpu.(desktop.CursorSource); ok {
		return c.CursorSnapshot(ctx)
	}
	return d.cursor.Snapshot(ctx)
}

var _ desktop.CursorSource = (*captured)(nil)
