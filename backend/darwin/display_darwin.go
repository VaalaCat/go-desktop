//go:build darwin && !ios

package darwin

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"math"
	"strconv"
	"sync"

	"github.com/VaalaCat/go-desktop/backend/internal/displaymode"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/ebitengine/purego"
	vd "github.com/go-macos/virtualdisplay"
)

type displayModeAPI struct {
	main                                   func() uint32
	active, vendor, product                func(uint32) uint32
	mirrored                               func(uint32) uint32
	uuid                                   func(uint32) uintptr
	uuidString                             func(uintptr, uintptr) uintptr
	stringCString                          func(uintptr, *byte, int64, uint32) bool
	equal                                  func(uintptr, uintptr) bool
	all                                    func(uint32, uintptr) uintptr
	current                                func(uint32) uintptr
	set                                    func(uint32, uintptr, uintptr) int32
	id                                     func(uintptr) int32
	width, height, pixelWidth, pixelHeight func(uintptr) uint64
	refresh                                func(uintptr) float64
	usable                                 func(uintptr) bool
	count                                  func(uintptr) int64
	at                                     func(uintptr, int64) uintptr
	release                                func(uintptr)
}

var displayModeOnce sync.Once
var displayModeFuncs displayModeAPI
var displayModeErr error

func loadDisplayModes() (displayModeAPI, error) {
	displayModeOnce.Do(func() {
		cg, e := purego.Dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", purego.RTLD_LAZY|purego.RTLD_LOCAL)
		if e != nil {
			displayModeErr = e
			return
		}
		cf, e := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_LAZY|purego.RTLD_LOCAL)
		if e != nil {
			displayModeErr = e
			return
		}
		cs, e := purego.Dlopen("/System/Library/Frameworks/ColorSync.framework/ColorSync", purego.RTLD_LAZY|purego.RTLD_LOCAL)
		if e != nil {
			displayModeErr = e
			return
		}
		a := &displayModeFuncs
		for _, f := range []struct {
			h   uintptr
			n   string
			dst any
		}{
			{cg, "CGMainDisplayID", &a.main}, {cg, "CGDisplayIsActive", &a.active}, {cg, "CGDisplayVendorNumber", &a.vendor}, {cg, "CGDisplayModelNumber", &a.product}, {cg, "CGDisplayIsInMirrorSet", &a.mirrored}, {cs, "CGDisplayCreateUUIDFromDisplayID", &a.uuid}, {cf, "CFEqual", &a.equal}, {cf, "CFUUIDCreateString", &a.uuidString}, {cf, "CFStringGetCString", &a.stringCString},
			{cg, "CGDisplayCopyAllDisplayModes", &a.all}, {cg, "CGDisplayCopyDisplayMode", &a.current}, {cg, "CGDisplaySetDisplayMode", &a.set},
			{cg, "CGDisplayModeGetIODisplayModeID", &a.id}, {cg, "CGDisplayModeGetWidth", &a.width}, {cg, "CGDisplayModeGetHeight", &a.height},
			{cg, "CGDisplayModeGetPixelWidth", &a.pixelWidth}, {cg, "CGDisplayModeGetPixelHeight", &a.pixelHeight}, {cg, "CGDisplayModeGetRefreshRate", &a.refresh},
			{cg, "CGDisplayModeIsUsableForDesktopGUI", &a.usable}, {cf, "CFArrayGetCount", &a.count}, {cf, "CFArrayGetValueAtIndex", &a.at}, {cf, "CFRelease", &a.release},
		} {
			s, e := purego.Dlsym(f.h, f.n)
			if e != nil {
				displayModeErr = fmt.Errorf("darwin: %s: %w", f.n, e)
				return
			}
			purego.RegisterFunc(f.dst, s)
		}
	})
	return displayModeFuncs, displayModeErr
}

func (a displayModeAPI) resolve(id string) (uint32, error) {
	d := a.main()
	if id != "" {
		n, e := strconv.ParseUint(id, 10, 32)
		if e != nil {
			return 0, desktop.ErrDisplayModeUnavailable
		}
		d = uint32(n)
	}
	if d == 0 || a.active(d) == 0 {
		return 0, desktop.ErrDisplayModeUnavailable
	}
	return d, nil
}

func (a displayModeAPI) describe(m uintptr, maxPixels int) (desktop.DisplayMode, bool) {
	w, h := a.width(m), a.height(m)
	pw, ph := a.pixelWidth(m), a.pixelHeight(m)
	if w == 0 || h == 0 || pw == 0 || ph == 0 || w > 65535 || h > 65535 || pw > 65535 || ph > 65535 || pw*ph > uint64(maxPixels) {
		return desktop.DisplayMode{}, false
	}
	r := a.refresh(m)
	hz := 0
	if !math.IsNaN(r) && !math.IsInf(r, 0) && r > 0 && r < 10000 {
		hz = int(math.Round(1000 * r))
	}
	return desktop.DisplayMode{ID: fmt.Sprintf("%d:%dx%d:%dx%d:%d", a.id(m), w, h, pw, ph, hz), PixelSize: image.Pt(int(pw), int(ph)), LogicalSize: image.Pt(int(w), int(h)), RefreshMilliHz: hz}, true
}

func (p *Provider) modeTarget(a displayModeAPI, id string) (uint32, error) {
	display, e := a.resolve(id)
	if e != nil {
		return 0, e
	}
	if p.virtualSlots.busyOrOwns(display) || a.vendor(display) == vd.DefaultVendorID && a.product(display) == vd.DefaultProductID {
		return 0, fmt.Errorf("%w: private CGVirtualDisplay modes cannot be changed safely; close the owned display and create another size", desktop.ErrUnsupportedDisplayMode)
	}
	return display, nil
}

func (p *Provider) DisplayModes(ctx context.Context, id string) ([]desktop.DisplayMode, error) {
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	if e := requireCapture(); e != nil {
		return nil, e
	}
	a, e := loadDisplayModes()
	if e != nil {
		return nil, e
	}
	d, e := p.modeTarget(a, id)
	if e != nil {
		return nil, e
	}
	cur := a.current(d)
	if cur == 0 {
		return nil, desktop.ErrDisplayModeUnavailable
	}
	defer a.release(cur)
	current, _ := a.describe(cur, p.opt.MaxPixels)
	all := a.all(d, 0)
	if all == 0 {
		return nil, desktop.ErrUnsupportedDisplayMode
	}
	defer a.release(all)
	n := a.count(all)
	if n <= 0 || n > 65536 {
		return nil, desktop.ErrUnsupportedDisplayMode
	}
	out := make([]desktop.DisplayMode, 0, int(n))
	seen := make(map[string]bool)
	for i := int64(0); i < n; i++ {
		if e := ctx.Err(); e != nil {
			return nil, e
		}
		m := a.at(all, i)
		if m == 0 || !a.usable(m) {
			continue
		}
		desc, ok := a.describe(m, p.opt.MaxPixels)
		if !ok || seen[desc.ID] {
			continue
		}
		desc.Current = desc.ID == current.ID
		seen[desc.ID] = true
		out = append(out, desc)
	}
	return out, nil
}
func (p *Provider) SetDisplayMode(ctx context.Context, id, modeID string) error {
	if !p.opt.AllowResize {
		return desktop.ErrUnsupportedDisplayMode
	}
	if e := ctx.Err(); e != nil {
		return e
	}
	if e := requireCapture(); e != nil {
		return e
	}
	a, e := loadDisplayModes()
	if e != nil {
		return e
	}
	p.displayModeMu.Lock()
	defer p.displayModeMu.Unlock()
	d, e := p.modeTarget(a, id)
	if e != nil {
		return e
	}
	if a.mirrored(d) != 0 {
		return desktop.ErrUnsupportedDisplayMode
	}
	identity := a.uuid(d)
	if identity == 0 {
		return desktop.ErrDisplayModeUnavailable
	}
	defer a.release(identity)
	cur := a.current(d)
	if cur == 0 {
		return desktop.ErrDisplayModeUnavailable
	}
	defer a.release(cur)
	before, ok := a.describe(cur, math.MaxInt)
	if !ok || modeID == "" {
		return desktop.ErrDisplayModeUnavailable
	}
	if before.ID == modeID {
		return nil
	}
	all := a.all(d, 0)
	if all == 0 {
		return desktop.ErrUnsupportedDisplayMode
	}
	defer a.release(all)
	n := a.count(all)
	if n <= 0 || n > 65536 {
		return desktop.ErrUnsupportedDisplayMode
	}
	for i := int64(0); i < n; i++ {
		if e := ctx.Err(); e != nil {
			return e
		}
		m := a.at(all, i)
		if m == 0 || !a.usable(m) {
			continue
		}
		desc, ok := a.describe(m, p.opt.MaxPixels)
		if !ok || desc.ID != modeID {
			continue
		}
		// Session-only public API. Check display identity again after enumeration.
		if err := ctx.Err(); err != nil {
			return err
		}
		sameTarget := func() bool {
			if a.active(d) == 0 || a.mirrored(d) != 0 {
				return false
			}
			now := a.uuid(d)
			if now == 0 {
				return false
			}
			defer a.release(now)
			return a.equal(now, identity)
		}
		if !sameTarget() {
			return desktop.ErrDisplayModeUnavailable
		}
		if status := a.set(d, m, 0); status != 0 {
			return fmt.Errorf("darwin: CGDisplaySetDisplayMode returned %d", status)
		}
		return displaymode.Confirm(ctx, modeID, before.ID, func(context.Context) (string, error) {
			if !sameTarget() {
				return "", desktop.ErrDisplayModeUnavailable
			}
			now := a.current(d)
			if now == 0 {
				return "", nil
			}
			defer a.release(now)
			desc, _ := a.describe(now, math.MaxInt)
			return desc.ID, nil
		}, func(context.Context) error {
			if !sameTarget() {
				return desktop.ErrDisplayModeUnavailable
			}
			if r := a.set(d, cur, 0); r != 0 {
				return fmt.Errorf("darwin: rollback returned %d", r)
			}
			return nil
		})

	}
	return desktop.ErrDisplayModeUnavailable
}
func (p *Provider) canResize(ctx context.Context) bool {
	if !p.opt.AllowResize {
		return false
	}
	displays, e := p.ListDisplays(ctx)
	if e != nil {
		return false
	}
	a, e := loadDisplayModes()
	if e != nil {
		return false
	}
	for _, d := range displays {
		if d.Virtual {
			continue
		}
		id, e := a.resolve(d.ID)
		if e != nil || a.mirrored(id) != 0 {
			continue
		}
		modes, e := p.DisplayModes(ctx, d.ID)
		if e == nil {
			for _, m := range modes {
				if !m.Current {
					return true
				}
			}
		}
	}
	return false
}

var _ desktop.DisplayModeManager = (*Provider)(nil)

func (a displayModeAPI) stableID(id uint32) (string, error) {
	u := a.uuid(id)
	if u == 0 {
		return "", desktop.ErrDisplayModeUnavailable
	}
	defer a.release(u)
	str := a.uuidString(0, u)
	if str == 0 {
		return "", desktop.ErrDisplayModeUnavailable
	}
	defer a.release(str)
	var b [64]byte
	if !a.stringCString(str, &b[0], int64(len(b)), 0x08000100) {
		return "", desktop.ErrDisplayModeUnavailable
	}
	n := bytes.IndexByte(b[:], 0)
	if n <= 0 {
		return "", desktop.ErrDisplayModeUnavailable
	}
	return string(b[:n]), nil
}
func (p *Provider) ResolveDisplay(ctx context.Context, id, identity string) (string, string, error) {
	if e := ctx.Err(); e != nil {
		return "", "", e
	}
	a, e := loadDisplayModes()
	if e != nil {
		return "", "", e
	}
	if identity == "" {
		d, e := a.resolve(id)
		if e != nil {
			return "", "", e
		}
		key, e := a.stableID(d)
		if e != nil {
			return "", "", e
		}
		return strconv.FormatUint(uint64(d), 10), key, nil
	}
	displays, e := p.ListDisplays(ctx)
	if e != nil {
		return "", "", e
	}
	for _, d := range displays {
		n, e := a.resolve(d.ID)
		if e != nil {
			continue
		}
		k, e := a.stableID(n)
		if e == nil && k == identity {
			return d.ID, k, nil
		}
	}
	return "", "", desktop.ErrDisplayModeUnavailable
}

func (p *Provider) ModeChangesEnabled() bool { return p.opt.AllowResize }

var _ desktop.DisplayModeReopener = (*Provider)(nil)
