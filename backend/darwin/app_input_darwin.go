//go:build darwin && !ios

package darwin

import (
	"context"
	"errors"
	"image"
	"runtime"
	"sync"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/VaalaCat/go-desktop/backend/internal/control"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/aiwaki/makc"
	"github.com/ebitengine/purego"
)

type cgAppPoint struct{ X, Y float64 }
type macAppAPI struct {
	source   func(int32) uintptr
	key      func(uintptr, uint16, bool) uintptr
	mouse    func(uintptr, uint32, cgAppPoint, uint32) uintptr
	wheel    func(uintptr, uint32, uint32, int32, int32, int32) uintptr
	location func(uintptr, cgAppPoint)
	post     func(int32, uintptr)
	flags    func(uintptr, uint64)
	integer  func(uintptr, uint32, int64)
	unicode  func(uintptr, uintptr, *uint16)
	release  func(uintptr)
}

var appAPIOnce = sync.OnceValues(func() (*macAppAPI, error) {
	cg, e := purego.Dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", purego.RTLD_LAZY|purego.RTLD_LOCAL)
	if e != nil {
		return nil, e
	}
	cf, e := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_LAZY|purego.RTLD_LOCAL)
	if e != nil {
		return nil, e
	}
	a := new(macAppAPI)
	for _, v := range []struct {
		h    uintptr
		name string
		dst  any
	}{{cg, "CGEventSourceCreate", &a.source}, {cg, "CGEventCreateKeyboardEvent", &a.key}, {cg, "CGEventCreateMouseEvent", &a.mouse}, {cg, "CGEventCreateScrollWheelEvent2", &a.wheel}, {cg, "CGEventSetLocation", &a.location}, {cg, "CGEventPostToPid", &a.post}, {cg, "CGEventSetFlags", &a.flags}, {cg, "CGEventSetIntegerValueField", &a.integer}, {cg, "CGEventKeyboardSetUnicodeString", &a.unicode}, {cf, "CFRelease", &a.release}} {
		p, e := purego.Dlsym(v.h, v.name)
		if e != nil {
			return nil, e
		}
		purego.RegisterFunc(v.dst, p)
	}
	return a, nil
})

// The physical key constants below are the public Carbon/Quartz virtual
// key positions (ANSI layout), not layout-specific character guesses.
func macVirtualKey(k makc.Key) (uint16, bool) {
	if k >= makc.KeyA && k <= makc.KeyZ {
		return [...]uint16{0, 11, 8, 2, 14, 3, 5, 4, 34, 38, 40, 37, 46, 45, 31, 35, 12, 15, 1, 17, 32, 9, 13, 7, 16, 6}[k-makc.KeyA], true
	}
	if k >= makc.Key0 && k <= makc.Key9 {
		return [...]uint16{29, 18, 19, 20, 21, 23, 22, 26, 28, 25}[k-makc.Key0], true
	}
	if k >= makc.KeyF1 && k <= makc.KeyF12 {
		return [...]uint16{122, 120, 99, 118, 96, 97, 98, 100, 101, 109, 103, 111}[k-makc.KeyF1], true
	}
	v, ok := map[makc.Key]uint16{makc.KeyEnter: 36, makc.KeyEscape: 53, makc.KeyBackspace: 51, makc.KeyTab: 48, makc.KeySpace: 49, makc.KeyMinus: 27, makc.KeyEquals: 24, makc.KeyLeftSquareBracket: 33, makc.KeyRightSquareBracket: 30, makc.KeyBackslash: 42, makc.KeySemicolon: 41, makc.KeySingleQuote: 39, makc.KeyBackQuote: 50, makc.KeyComma: 43, makc.KeyDot: 47, makc.KeySlash: 44, makc.KeyCapsLock: 57, makc.KeyHome: 115, makc.KeyPageUp: 116, makc.KeyDelete: 117, makc.KeyEnd: 119, makc.KeyPageDown: 121, makc.KeyLeft: 123, makc.KeyRight: 124, makc.KeyDown: 125, makc.KeyUp: 126, makc.KeyLeftWindows: 55, makc.KeyRightWindows: 54, makc.KeyLeftShift: 56, makc.KeyRightShift: 60, makc.KeyLeftAlt: 58, makc.KeyRightAlt: 61, makc.KeyLeftControl: 59, makc.KeyRightControl: 62}[k]
	return v, ok
}
func macHIDKey(u desktop.KeyUsage) (uint16, bool) {
	if u >= 4 && u <= 29 {
		return macVirtualKey(makc.KeyA + makc.Key(u-4))
	}
	if u >= 30 && u <= 38 {
		return macVirtualKey(makc.Key1 + makc.Key(u-30))
	}
	if u == 39 {
		return macVirtualKey(makc.Key0)
	}
	if u >= 58 && u <= 69 {
		return macVirtualKey(makc.KeyF1 + makc.Key(u-58))
	}
	v, ok := map[desktop.KeyUsage]uint16{0x28: 36, 0x29: 53, 0x2a: 51, 0x2b: 48, 0x2c: 49, 0x2d: 27, 0x2e: 24, 0x2f: 33, 0x30: 30, 0x31: 42, 0x33: 41, 0x34: 39, 0x35: 50, 0x36: 43, 0x37: 47, 0x38: 44, 0x39: 57, 0x4a: 115, 0x4b: 116, 0x4c: 117, 0x4d: 119, 0x4e: 121, 0x4f: 124, 0x50: 123, 0x51: 125, 0x52: 126, 0xe0: 59, 0xe1: 56, 0xe2: 58, 0xe3: 55, 0xe4: 62, 0xe5: 60, 0xe6: 61, 0xe7: 54}[u]
	return v, ok
}

// macAppDriver routes only to the explicitly granted application PID through
// public CGEventPostToPid. It does not warp the user's cursor, post to HID,
// change focus or install hooks. Same-PID sibling windows are not independent
// input seats; the app may select its own focused control. Therefore this
// driver may never back a single-window authorization.
type macAppDriver struct {
	api      *macAppAPI
	source   uintptr
	person   macProcessIdentity
	validate func(context.Context) error
	pos      image.Point
	buttons  uint8
	held     map[uint16]bool
	flags    uint64
}

func (d *macAppDriver) send(ctx context.Context, event uintptr) error {
	if event == 0 {
		return desktop.ErrUnsupportedInput
	}
	defer d.api.release(event)
	if e := ctx.Err(); e != nil {
		return e
	}
	if e := d.validate(ctx); e != nil {
		return e
	}
	d.api.flags(event, d.flags)
	d.api.post(d.person.pid, event)
	return nil
}
func modifier(code uint16) uint64 {
	switch code {
	case 56, 60:
		return 1 << 17
	case 59, 62:
		return 1 << 18
	case 58, 61:
		return 1 << 19
	case 54, 55:
		return 1 << 20
	}
	return 0
}
func (d *macAppDriver) key(ctx context.Context, code uint16, down bool) error {
	before := d.flags
	if d.held == nil {
		d.held = make(map[uint16]bool)
	}
	old := d.held[code]
	if down {
		d.held[code] = true
	} else {
		delete(d.held, code)
	}
	d.flags = 0
	for k := range d.held {
		d.flags |= modifier(k)
	}
	event := d.api.key(d.source, code, down)
	e := d.send(ctx, event)
	if e != nil {
		d.flags = before
		if old {
			d.held[code] = true
		} else {
			delete(d.held, code)
		}
	}
	return e
}
func (d *macAppDriver) PressKey(ctx context.Context, k makc.Key) error {
	v, ok := macVirtualKey(k)
	if !ok {
		return desktop.ErrUnsupportedInput
	}
	return d.key(ctx, v, true)
}
func (d *macAppDriver) ReleaseKey(ctx context.Context, k makc.Key) error {
	v, ok := macVirtualKey(k)
	if !ok {
		return desktop.ErrUnsupportedInput
	}
	return d.key(ctx, v, false)
}
func (d *macAppDriver) Physical(ctx context.Context, u desktop.KeyUsage, down bool) error {
	v, ok := macHIDKey(u)
	if !ok {
		return desktop.ErrUnsupportedInput
	}
	return d.key(ctx, v, down)
}
func (d *macAppDriver) Text(ctx context.Context, text string) error {
	if !utf8.ValidString(text) || len(text) > 65536 {
		return desktop.ErrUnsupportedInput
	}
	for _, r := range text {
		units := utf16.Encode([]rune{r})
		for _, down := range []bool{true, false} {
			ev := d.api.key(d.source, 0, down)
			if ev == 0 {
				return desktop.ErrUnsupportedInput
			}
			d.api.unicode(ev, uintptr(len(units)), &units[0])
			runtime.KeepAlive(units)
			if e := d.send(ctx, ev); e != nil {
				return e
			}
		}
	}
	return nil
}
func (d *macAppDriver) Move(ctx context.Context, p image.Point) error {
	kind, button := uint32(5), uint32(0)
	if d.buttons&1 != 0 {
		kind = 6
	} else if d.buttons&4 != 0 {
		kind, button = 7, 1
	} else if d.buttons&2 != 0 {
		kind, button = 27, 2
	}
	ev := d.api.mouse(d.source, kind, cgAppPoint{float64(p.X), float64(p.Y)}, button)
	if e := d.send(ctx, ev); e != nil {
		return e
	}
	d.pos = p
	return nil
}
func (d *macAppDriver) mouseButton(ctx context.Context, b makc.MouseButton, down bool) error {
	var bit uint8
	var kind, button uint32
	switch b {
	case makc.ButtonLeft:
		bit = 1
		kind = 1
		button = 0
	case makc.ButtonRight:
		bit = 4
		kind = 3
		button = 1
	case makc.ButtonMiddle:
		bit = 2
		kind = 25
		button = 2
	default:
		return desktop.ErrUnsupportedInput
	}
	if !down {
		kind++
	}
	ev := d.api.mouse(d.source, kind, cgAppPoint{float64(d.pos.X), float64(d.pos.Y)}, button)
	if ev == 0 {
		return desktop.ErrUnsupportedInput
	}
	d.api.integer(ev, 1, 1)
	if e := d.send(ctx, ev); e != nil {
		return e
	}
	if down {
		d.buttons |= bit
	} else {
		d.buttons &^= bit
	}
	return nil
}
func (d *macAppDriver) PressButton(ctx context.Context, b makc.MouseButton) error {
	return d.mouseButton(ctx, b, true)
}
func (d *macAppDriver) ReleaseButton(ctx context.Context, b makc.MouseButton) error {
	return d.mouseButton(ctx, b, false)
}
func (d *macAppDriver) Wheel(ctx context.Context, n int) error {
	return d.send(ctx, d.api.wheel(d.source, 1, 1, int32(n), 0, 0))
}
func (d *macAppDriver) HWheel(ctx context.Context, n int) error {
	return d.send(ctx, d.api.wheel(d.source, 1, 2, 0, -int32(n), 0))
}

// macAppControl wraps only a previously authorized child capture and uses
// a private process-scoped event source. App authorization is checked by
// the router and again before posting, independently of capture geometry.
type macAppControl struct {
	*macWindowSource
	controller *control.Controller
	driver     *macAppDriver
	app        desktop.TargetRef
	initial    desktop.Target
	once       sync.Once
	closeErr   error
}

func (p *Provider) appMember(app, child desktop.TargetRef) (macTargetRecord, bool) {
	p.windowTargets.mu.Lock()
	defer p.windowTargets.mu.Unlock()
	var targets []desktop.Target
	var picked macTargetRecord
	for _, r := range p.windowTargets.records {
		targets = append(targets, r.target)
		if r.target.Ref == child {
			picked = r
		}
	}
	if picked.target.Ref != child {
		return macTargetRecord{}, false
	}
	for _, g := range desktop.GroupApplications(targets) {
		if g.Ref == app && g.ID == picked.target.AppID {
			return picked, true
		}
	}
	return macTargetRecord{}, false
}
func macGeometry(t desktop.Target) control.Geometry {
	return control.Geometry{X: float64(t.Bounds.Min.X), Y: float64(t.Bounds.Min.Y), W: float64(t.Bounds.Dx()), H: float64(t.Bounds.Dy())}
}
func (p *Provider) OpenApplicationTarget(ctx context.Context, app, child desktop.TargetRef) (desktop.Desktop, error) {
	if !p.opt.AllowInput {
		return nil, desktop.ErrUnsupportedInput
	}
	q, e := loadQuartz()
	if e != nil || !q.axTrusted() {
		return nil, desktop.ErrPermissionRequired
	}
	if app.Kind != desktop.TargetApp || child.Kind != desktop.TargetWindow {
		return nil, desktop.ErrTargetDenied
	}
	if _, e = p.ListTargets(ctx); e != nil {
		return nil, e
	}
	r, ok := p.appMember(app, child)
	if !ok {
		return nil, desktop.ErrTargetDenied
	}
	src, e := p.OpenTarget(ctx, child)
	if e != nil {
		return nil, e
	}
	var s *macWindowSource
	switch v := src.(type) {
	case *macWindowSource:
		s = v
	case *macWindowNativeSource:
		s = v.macWindowSource
	default:
		src.Close()
		return nil, desktop.ErrUnsupportedTarget
	}
	api, e := appAPIOnce()
	if e != nil {
		s.Close()
		return nil, e
	}
	eventSource := api.source(-1)
	if eventSource == 0 {
		s.Close()
		return nil, desktop.ErrUnsupportedInput
	}
	t, e := s.CurrentTarget(ctx)
	if e != nil {
		api.release(eventSource)
		s.Close()
		return nil, e
	}
	c := &macAppControl{macWindowSource: s, app: app, initial: t}
	d := &macAppDriver{api: api, source: eventSource, person: r.owner}
	d.validate = func(ctx context.Context) error {
		if !q.axTrusted() {
			return desktop.ErrPermissionRequired
		}
		if e := s.check(ctx); e != nil {
			return e
		}
		person, e := macProcess(r.owner.pid)
		if e != nil || person != r.owner {
			return desktop.ErrTargetUnavailable
		}
		if _, ok := p.appMember(app, child); !ok {
			return desktop.ErrTargetDenied
		}
		return nil
	}
	c.driver = d
	layout := func() (control.Geometry, error) {
		rec, ok := p.appMember(app, child)
		if !ok {
			return control.Geometry{}, desktop.ErrTargetDenied
		}
		if e := d.validate(context.Background()); e != nil {
			return control.Geometry{}, e
		}
		return macGeometry(rec.target), nil
	}
	c.controller = control.NewController(d, t.PixelSize, macGeometry(t), layout)
	if p.opt.NativeSurfaces {
		return &macAppNativeControl{c}, nil
	}
	return c, nil
}
func (c *macAppControl) CurrentTarget(ctx context.Context) (desktop.Target, error) {
	t, e := c.macWindowSource.CurrentTarget(ctx)
	if e != nil {
		return t, e
	}
	if e = c.driver.validate(ctx); e != nil {
		return desktop.Target{}, e
	}
	t.Input = desktop.TargetInputCapabilities{Pointer: true, Keys: true, PhysicalKeys: true, Text: true}
	t.InputScope = desktop.InputScopeApplication
	return t, nil
}
func (c *macAppControl) Input(ctx context.Context, e desktop.Event) error {
	if err := c.driver.validate(ctx); err != nil {
		return err
	}
	return c.controller.Input(ctx, e)
}
func (c *macAppControl) KeyPhysical(ctx context.Context, u desktop.KeyUsage, down bool) error {
	return c.controller.KeyPhysical(ctx, u, down)
}
func (c *macAppControl) TypeText(ctx context.Context, text string) error {
	return c.controller.TypeText(ctx, text)
}
func (c *macAppControl) ResetInput(ctx context.Context) error { return c.controller.ResetInput(ctx) }
func (c *macAppControl) Close() error {
	c.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		reset := c.controller.Shutdown(ctx)
		c.driver.api.release(c.driver.source)
		c.closeErr = errors.Join(reset, c.macWindowSource.Close())
	})
	return c.closeErr
}

type macAppNativeControl struct{ *macAppControl }

func (c *macAppNativeControl) SnapshotSurface(ctx context.Context) (frame.SurfaceFrame, <-chan struct{}, error) {
	return (&macWindowNativeSource{c.macWindowSource}).SnapshotSurface(ctx)
}
func (c *macAppNativeControl) VisualSnapshot(ctx context.Context) (frame.PixelFrame, frame.SurfaceFrame, <-chan struct{}, error) {
	return (&macWindowNativeSource{c.macWindowSource}).VisualSnapshot(ctx)
}

var _ control.Driver = (*macAppDriver)(nil)
var _ desktop.InputSink = (*macAppControl)(nil)
var _ desktop.PhysicalKeySink = (*macAppControl)(nil)
var _ desktop.TextSink = (*macAppControl)(nil)
var _ desktop.ApplicationTargetProvider = (*Provider)(nil)

func (c *macAppControl) ScrollCapabilities() desktop.ScrollUnit {
	return c.controller.ScrollCapabilities()
}
func (d *macAppDriver) ScrollCapabilities() desktop.ScrollUnit { return desktop.ScrollPixels }
func (d *macAppDriver) PreciseScroll(ctx context.Context, e desktop.Event) error {
	if e.ScrollUnit != desktop.ScrollPixels {
		return desktop.ErrUnsupportedInput
	}
	if e.ScrollX == 0 && e.ScrollY == 0 {
		return nil
	}
	ev := d.api.wheel(d.source, 0, 2, -e.ScrollY, -e.ScrollX, 0)
	if ev == 0 {
		return desktop.ErrUnsupportedInput
	}
	d.api.location(ev, cgAppPoint{float64(d.pos.X), float64(d.pos.Y)})
	return d.send(ctx, ev)
}
