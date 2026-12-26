//go:build darwin && !ios

package darwin

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"runtime"
	"sync"
	"time"
	"unsafe"

	cursorbackend "github.com/VaalaCat/go-desktop/backend/internal/cursor"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/ebitengine/purego"
	"github.com/go-macos/objc"
)

// Independent cursor mode is explicitly opt-in: Apple still documents these
// global cursor APIs but has deprecated them in favor of SCK's embedded
// showsCursor. Runtime availability (not macOS version) gates the candidate.
// No private CGS cursor API and no ownership of the application's main loop.
type macCursorAPI struct {
	createEvent func(uintptr) uintptr
	location    func(uintptr) objc.NSPoint
	visible     func() uint32
	release     func(uintptr)
}

var macCursorOnce sync.Once
var macCursorFuncs macCursorAPI
var macCursorErr error

func loadMacCursor() (macCursorAPI, error) {
	macCursorOnce.Do(func() {
		if e := objc.Load(objc.Foundation, objc.AppKit); e != nil {
			macCursorErr = e
			return
		}
		cls := objc.ClassID("NSCursor")
		if cls == 0 || !objc.Send[bool](cls, objc.Sel("respondsToSelector:"), objc.Sel("currentSystemCursor")) {
			macCursorErr = desktop.ErrCursorUnavailable
			return
		}
		cg, e := purego.Dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", purego.RTLD_LAZY|purego.RTLD_LOCAL)
		if e != nil {
			macCursorErr = e
			return
		}
		cf, e := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_LAZY|purego.RTLD_LOCAL)
		if e != nil {
			macCursorErr = e
			return
		}
		for _, f := range []struct {
			handle uintptr
			name   string
			dst    any
		}{
			{cg, "CGEventCreate", &macCursorFuncs.createEvent}, {cg, "CGEventGetLocation", &macCursorFuncs.location}, {cg, "CGCursorIsVisible", &macCursorFuncs.visible}, {cf, "CFRelease", &macCursorFuncs.release},
		} {
			p, e := purego.Dlsym(f.handle, f.name)
			if e != nil {
				macCursorErr = fmt.Errorf("darwin: cursor %s: %w", f.name, e)
				return
			}
			purego.RegisterFunc(f.dst, p)
		}
	})
	return macCursorFuncs, macCursorErr
}
func macCursorAvailable() bool { _, e := loadMacCursor(); return e == nil }

type macCursorSampler struct {
	api                      macCursorAPI
	quartz                   quartzAPI
	display                  uint32
	pixels                   image.Point
	value                    desktop.Cursor
	lastShape                time.Time
	serial                   uint64
	geometry                 cursorGeometry
	shapeScaleX, shapeScaleY float64
}

func newMacCursor(display uint32, pixels image.Point) (*cursorbackend.Poller, error) {
	api, e := loadMacCursor()
	if e != nil {
		return nil, e
	}
	q, e := loadQuartz()
	if e != nil {
		return nil, e
	}
	s := &macCursorSampler{api: api, quartz: q, display: display, pixels: pixels}
	// Explicit capability request must fail before SCK disables its embedded
	// cursor if the global shape API cannot return a current visible cursor.
	if _, e = s.sample(); e != nil {
		return nil, e
	}
	return cursorbackend.New(s.sample), nil
}

func (s *macCursorSampler) sample() (desktop.Cursor, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	g, e := s.quartz.geometry(s.display)
	if e != nil {
		return desktop.Cursor{}, e
	}
	ev := s.api.createEvent(0)
	if ev == 0 {
		return desktop.Cursor{}, desktop.ErrCursorUnavailable
	}
	loc := s.api.location(ev)
	s.api.release(ev)
	position, xs, ys, e := s.geometry.mapPoint(s.pixels, g.X, g.Y, g.W, g.H, g.Rotation, loc.X, loc.Y)
	if e != nil {
		return desktop.Cursor{}, e
	}
	v := s.value
	v.Position = position
	v.Visible = s.api.visible() != 0 && v.Position.In(image.Rectangle{Max: s.pixels})
	if !v.Visible {
		s.value = v
		return v, nil
	}
	// A deprecated system NSCursor has no public change-notification API.
	// Sample its shape at 10 Hz; pointer position stays at 30 Hz. Decode
	// only the tiny cursor (never screenshots). Equal content is reused.
	if v.Shape != nil && xs == s.shapeScaleX && ys == s.shapeScaleY && time.Since(s.lastShape) < 100*time.Millisecond {
		s.value = v
		return v, nil
	}
	shape, hot, e := macCursorShape(xs, ys)
	if e != nil {
		return desktop.Cursor{}, e
	}
	if v.Shape == nil || shape.Bounds() != v.Shape.Bounds() || hot != v.Hotspot || !bytes.Equal(shape.Pix, v.Shape.Pix) {
		s.serial++
		v.Shape = shape
		v.Hotspot = hot
		v.ShapeID = s.serial
	}
	s.lastShape = time.Now()
	s.shapeScaleX, s.shapeScaleY = xs, ys
	s.value = v
	return v, nil
}

func macCursorShape(xs, ys float64) (out *image.NRGBA, hot image.Point, e error) {
	objc.AutoreleasePool(func() {
		cur := objc.ClassID("NSCursor").Send(objc.Sel("currentSystemCursor"))
		if cur == 0 {
			e = desktop.ErrCursorUnavailable
			return
		}
		im := cur.Send(objc.Sel("image"))
		if im == 0 {
			e = desktop.ErrCursorUnavailable
			return
		}
		size := objc.Send[objc.NSSize](im, objc.Sel("size"))
		h := objc.Send[objc.NSPoint](cur, objc.Sel("hotSpot"))
		w, hh := int(math.Round(size.Width*xs)), int(math.Round(size.Height*ys))
		if w <= 0 || hh <= 0 || w > desktop.MaxCursorDimension || hh > desktop.MaxCursorDimension {
			e = fmt.Errorf("darwin: invalid cursor dimensions")
			return
		}
		hot = image.Pt(int(math.Round(h.X*xs)), int(math.Round(h.Y*ys)))
		if !hot.In(image.Rect(0, 0, w, hh)) {
			e = fmt.Errorf("darwin: cursor hotspot outside image")
			return
		}
		tiff := im.Send(objc.Sel("TIFFRepresentation"))
		if tiff == 0 {
			e = desktop.ErrCursorUnavailable
			return
		}
		rep := objc.ClassID("NSBitmapImageRep").Send(objc.Sel("imageRepWithData:"), tiff)
		if rep == 0 {
			e = desktop.ErrCursorUnavailable
			return
		}
		// NSBitmapImageFileTypePNG=4. NSData bytes are copied before the
		// autorelease pool drains and the Go decoder sees the sample.
		data := rep.Send(objc.Sel("representationUsingType:properties:"), uint64(4), objc.ID(0))
		if data == 0 {
			e = desktop.ErrCursorUnavailable
			return
		}
		n := objc.Msg0(data, objc.Sel("length"))
		if n == 0 || n > 2<<20 {
			e = fmt.Errorf("darwin: cursor PNG size invalid")
			return
		}
		b := make([]byte, int(n))
		objc.Msg2(data, objc.Sel("getBytes:length:"), uintptr(unsafe.Pointer(&b[0])), n)
		runtime.KeepAlive(b)
		cfg, err := png.DecodeConfig(bytes.NewReader(b))
		if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > desktop.MaxCursorDimension || cfg.Height > desktop.MaxCursorDimension {
			e = fmt.Errorf("darwin: invalid cursor PNG")
			return
		}
		src, err := png.Decode(bytes.NewReader(b))
		if err != nil {
			e = err
			return
		}
		r := src.Bounds()
		out = image.NewNRGBA(image.Rect(0, 0, w, hh))
		// Represent the native shape in the selected monitor's pixel scale,
		// even when NSImage provides a Retina or non-Retina representation.
		for yy := 0; yy < hh; yy++ {
			for xx := 0; xx < w; xx++ {
				q := color.NRGBAModel.Convert(src.At(r.Min.X+xx*r.Dx()/w, r.Min.Y+yy*r.Dy()/hh)).(color.NRGBA)
				out.SetNRGBA(xx, yy, q)
			}
		}
	})
	return out, hot, e
}

func (d *captured) CursorSnapshot(ctx context.Context) (desktop.Cursor, <-chan struct{}, error) {
	return d.cursor.Snapshot(ctx)
}

var _ desktop.CursorSource = (*captured)(nil)
