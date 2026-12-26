//go:build windows

package windows

import (
	"context"
	"fmt"
	"image"
	"math"
	"runtime"
	"strconv"
	"syscall"
	"unsafe"

	"github.com/VaalaCat/go-desktop/backend/internal/displaymode"
	"github.com/VaalaCat/go-desktop/desktop"
	sc "github.com/go-mswin/screencapture"
	"github.com/go-mswin/win32"
)

var enumDisplaySettings = win32.User32.NewProc("EnumDisplaySettingsExW")
var changeDisplaySettings = win32.User32.NewProc("ChangeDisplaySettingsExW")

// DEVMODEW display union (POINTL, orientation and fixed output). All fields
// use Windows ABI sizes, not Go native int; layout is 220 bytes on both
// Windows AMD64 and ARM64.
type displayDevMode struct {
	DeviceName                                                                                                                                  [32]uint16
	SpecVersion, DriverVersion, Size, DriverExtra                                                                                               uint16
	Fields                                                                                                                                      uint32
	X, Y                                                                                                                                        int32
	Orientation, FixedOutput                                                                                                                    uint32
	Color, Duplex, YResolution, TTOption, Collate                                                                                               int16
	FormName                                                                                                                                    [32]uint16
	LogPixels                                                                                                                                   uint16
	BitsPerPel, Width, Height, Flags, Frequency, ICMMethod, ICMIntent, MediaType, DitherType, Reserved1, Reserved2, PanningWidth, PanningHeight uint32
}

var _ [220 - unsafe.Sizeof(displayDevMode{})]byte
var _ [unsafe.Sizeof(displayDevMode{}) - 220]byte

const (
	dmCurrent      = ^uint32(0)
	dmBitsPerPel   = 0x40000
	dmWidth        = 0x80000
	dmHeight       = 0x100000
	dmDisplayFlags = 0x200000
	dmFrequency    = 0x400000
	cdsTest        = 0x2
)

func resolveDisplay(ctx context.Context, id string) (sc.Display, error) {
	ds, e := sc.Displays(ctx)
	if e != nil {
		return sc.Display{}, e
	}
	for _, d := range ds {
		if id == "" && d.Primary || id == strconv.FormatUint(d.ID, 10) {
			return d, nil
		}
	}
	return sc.Display{}, desktop.ErrDisplayModeUnavailable
}
func enumModes(name *uint16, index uint32) (displayDevMode, bool) {
	m := displayDevMode{Size: uint16(unsafe.Sizeof(displayDevMode{}))}
	ok, _, _ := enumDisplaySettings.Call(uintptr(unsafe.Pointer(name)), uintptr(index), uintptr(unsafe.Pointer(&m)), 0)
	runtime.KeepAlive(name)
	return m, ok != 0
}
func describeMode(m displayDevMode, maxPixels int) (desktop.DisplayMode, bool) {
	if m.Width == 0 || m.Height == 0 || m.Width > 65535 || m.Height > 65535 || uint64(m.Width)*uint64(m.Height) > uint64(maxPixels) {
		return desktop.DisplayMode{}, false
	}
	rate := 0
	if m.Frequency > 1 && m.Frequency < 10000 {
		rate = int(m.Frequency) * 1000
	}
	return desktop.DisplayMode{ID: fmt.Sprintf("%dx%d:%d:%d:%d:%d", m.Width, m.Height, m.Frequency, m.BitsPerPel, m.Flags, m.Orientation), PixelSize: image.Pt(int(m.Width), int(m.Height)), RefreshMilliHz: rate}, true
}
func modeCompatible(m, current displayDevMode) bool {
	return m.BitsPerPel == current.BitsPerPel && m.Orientation == current.Orientation
}
func (p *Provider) DisplayModes(ctx context.Context, id string) ([]desktop.DisplayMode, error) {
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	if enumDisplaySettings.Find() != nil {
		return nil, desktop.ErrUnsupportedDisplayMode
	}
	d, e := resolveDisplay(ctx, id)
	if e != nil {
		return nil, e
	}
	name, e := syscall.UTF16PtrFromString(d.DeviceName)
	if e != nil {
		return nil, e
	}
	current, ok := enumModes(name, dmCurrent)
	if !ok {
		return nil, desktop.ErrDisplayModeUnavailable
	}
	cur, _ := describeMode(current, p.opt.MaxPixels)
	var out []desktop.DisplayMode
	seen := make(map[string]bool)
	for i := uint32(0); i < 65536; i++ {
		if e := ctx.Err(); e != nil {
			return nil, e
		}
		m, ok := enumModes(name, i)
		if !ok {
			break
		}
		if !modeCompatible(m, current) {
			continue
		}
		desc, ok := describeMode(m, p.opt.MaxPixels)
		if !ok || seen[desc.ID] {
			continue
		}
		desc.Current = desc.ID == cur.ID
		seen[desc.ID] = true
		out = append(out, desc)
	}
	return out, nil
}
func applyMode(name *uint16, m displayDevMode, flags uintptr) int32 {
	// Change just the mode dimensions/rate. Keep output position and
	// orientation untouched. No registry flag, so no persistent mode write.
	m.Fields = dmBitsPerPel | dmWidth | dmHeight | dmDisplayFlags
	if m.Frequency > 1 {
		m.Fields |= dmFrequency
	}
	r, _, _ := changeDisplaySettings.Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&m)), 0, flags, 0)
	runtime.KeepAlive(name)
	return int32(r)
}
func (p *Provider) SetDisplayMode(ctx context.Context, id, modeID string) error {
	if !p.opt.AllowResize {
		return desktop.ErrUnsupportedDisplayMode
	}
	if enumDisplaySettings.Find() != nil || changeDisplaySettings.Find() != nil {
		return desktop.ErrUnsupportedDisplayMode
	}
	virtualTopologyMu.Lock()
	defer virtualTopologyMu.Unlock()
	p.displayModeMu.Lock()
	defer p.displayModeMu.Unlock()
	if e := ctx.Err(); e != nil {
		return e
	}
	d, e := resolveDisplay(ctx, id)
	if e != nil {
		return e
	}
	target, e := queryModeTarget(ctx, d.DeviceName)
	if e != nil {
		return e
	}
	name, e := syscall.UTF16PtrFromString(d.DeviceName)
	if e != nil {
		return e
	}
	current, ok := enumModes(name, dmCurrent)
	if !ok {
		return desktop.ErrDisplayModeUnavailable
	}
	cur, valid := describeMode(current, math.MaxInt)
	if !valid || modeID == "" {
		return desktop.ErrDisplayModeUnavailable
	}
	if cur.ID == modeID {
		return nil
	}
	for i := uint32(0); i < 65536; i++ {
		if e := ctx.Err(); e != nil {
			return e
		}
		m, ok := enumModes(name, i)
		if !ok {
			break
		}
		if !modeCompatible(m, current) {
			continue
		}
		desc, ok := describeMode(m, p.opt.MaxPixels)
		if !ok || desc.ID != modeID {
			continue
		}
		sameTarget := func(c context.Context) bool {
			got, e := queryModeTarget(c, d.DeviceName)
			return e == nil && got == target
		}
		if !sameTarget(ctx) {
			return desktop.ErrDisplayModeUnavailable
		}
		if r := applyMode(name, m, cdsTest); r != 0 {
			return fmt.Errorf("windows: native display mode test rejected: %d", r)
		}
		if e := ctx.Err(); e != nil {
			return e
		}
		if !sameTarget(ctx) {
			return desktop.ErrDisplayModeUnavailable
		}
		if r := applyMode(name, m, 0); r != 0 {
			return fmt.Errorf("windows: ChangeDisplaySettingsExW returned %d", r)
		}
		return displaymode.Confirm(ctx, modeID, cur.ID, func(c context.Context) (string, error) {
			if !sameTarget(c) {
				return "", desktop.ErrDisplayModeUnavailable
			}
			actual, ok := enumModes(name, dmCurrent)
			if !ok {
				return "", nil
			}
			got, _ := describeMode(actual, math.MaxInt)
			return got.ID, nil
		}, func(c context.Context) error {
			if !sameTarget(c) {
				return desktop.ErrDisplayModeUnavailable
			}
			if r := applyMode(name, current, 0); r != 0 {
				return fmt.Errorf("windows: rollback returned %d", r)
			}
			return nil
		})

	}
	return desktop.ErrDisplayModeUnavailable
}
func (p *Provider) canResize(ctx context.Context, displays []sc.Display) bool {
	if !p.opt.AllowResize || changeDisplaySettings.Find() != nil {
		return false
	}
	for _, d := range displays {
		if _, e := queryModeTarget(ctx, d.DeviceName); e != nil {
			continue
		}
		modes, e := p.DisplayModes(ctx, strconv.FormatUint(d.ID, 10))
		if e != nil {
			continue
		}
		for _, m := range modes {
			if !m.Current {
				return true
			}
		}
	}
	return false
}

var _ desktop.DisplayModeManager = (*Provider)(nil)

func modeTargetKey(s configIdentity) string {
	// CCD source and target LUID/IDs, not the ephemeral HMONITOR.
	return fmt.Sprintf("%08x:%08x:%08x:%08x:%08x:%08x:%08x", uint32(s.sourceAdapter.high), s.sourceAdapter.low, s.sourceID, uint32(s.targetAdapter.high), s.targetAdapter.low, s.targetID, s.technology)
}
func (p *Provider) ResolveDisplay(ctx context.Context, id, identity string) (string, string, error) {
	if e := ctx.Err(); e != nil {
		return "", "", e
	}
	if identity == "" {
		d, e := resolveDisplay(ctx, id)
		if e != nil {
			return "", "", e
		}
		target, e := queryModeTarget(ctx, d.DeviceName)
		if e != nil {
			return "", "", e
		}
		return strconv.FormatUint(d.ID, 10), modeTargetKey(target), nil
	}
	displays, e := sc.Displays(ctx)
	if e != nil {
		return "", "", e
	}
	for _, d := range displays {
		target, e := queryModeTarget(ctx, d.DeviceName)
		if e == nil && modeTargetKey(target) == identity {
			return strconv.FormatUint(d.ID, 10), identity, nil
		}
	}
	return "", "", desktop.ErrDisplayModeUnavailable
}

func (p *Provider) ModeChangesEnabled() bool { return p.opt.AllowResize }

var _ desktop.DisplayModeReopener = (*Provider)(nil)
