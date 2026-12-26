//go:build linux && !android

package x11

import (
	"context"
	"errors"
	"fmt"
	"image"
	"slices"
	"sort"
	"strconv"
	"sync"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/randr"
	"github.com/jezek/xgb/xproto"
)

// XGB decoders are process-global. Register once per event/error base;
// additional connections to the same server only need the extension opcode.
var randrRegistry struct {
	sync.Mutex
	bases map[[2]byte]bool
}

func randrVersion(c *xgb.Conn) (uint32, uint32) {
	ext, e := xproto.QueryExtension(c, 5, "RANDR").Reply()
	if e != nil || ext == nil || !ext.Present {
		return 0, 0
	}
	key := [2]byte{ext.FirstEvent, ext.FirstError}
	randrRegistry.Lock()
	if randrRegistry.bases == nil {
		randrRegistry.bases = make(map[[2]byte]bool)
	}
	if !randrRegistry.bases[key] {
		if e = randr.Init(c); e != nil {
			randrRegistry.Unlock()
			return 0, 0
		}
		randrRegistry.bases[key] = true
	} else {
		c.ExtLock.Lock()
		c.Extensions["RANDR"] = ext.MajorOpcode
		c.ExtLock.Unlock()
	}
	randrRegistry.Unlock()
	v, e := randr.QueryVersion(c, 1, 5).Reply()
	if e != nil || v == nil {
		return 0, 0
	}
	return v.MajorVersion, v.MinorVersion
}

func randrReady(c *xgb.Conn) bool {
	major, minor := randrVersion(c)
	return major > 1 || major == 1 && minor >= 3
}
func monitorsReady(c *xgb.Conn) bool {
	major, minor := randrVersion(c)
	return major > 1 || major == 1 && minor >= 5
}

func screenByID(c *xgb.Conn, id string) (*xproto.ScreenInfo, error) {
	setup := xproto.Setup(c)
	if len(id) >= 6 && id[:6] == "randr:" {
		return nil, desktop.ErrUnsupportedDisplayMode
	}
	if id == "" {
		return setup.DefaultScreen(c), nil
	}
	n, e := strconv.ParseUint(id, 10, 32)
	if e != nil {
		return nil, desktop.ErrDisplayModeUnavailable
	}
	for i := range setup.Roots {
		if uint64(setup.Roots[i].Root) == n {
			return &setup.Roots[i], nil
		}
	}
	return nil, desktop.ErrDisplayModeUnavailable
}

type randrConfiguration struct {
	root    xproto.Window
	crtc    randr.Crtc
	outputs []randr.Output
	mode    randr.Mode
	size    image.Point
	mm      image.Point
	sizes   []desktop.DisplayMode
}

func modeRate(m randr.ModeInfo) int {
	den := uint64(m.Htotal) * uint64(m.Vtotal)
	if den == 0 || m.DotClock == 0 {
		return 0
	}
	num := uint64(m.DotClock) * 1000
	if m.ModeFlags&randr.ModeFlagInterlace != 0 {
		num *= 2
	}
	if m.ModeFlags&randr.ModeFlagDoubleScan != 0 {
		den *= 2
	}
	return int((num + den/2) / den)
}

// inspectRandR intentionally handles only a single active, unrotated CRTC
// filling the root. Cloned connected outputs are allowed only for common
// modes. Never rearrange other physical outputs as a side effect of resize.
func inspectRandR(c *xgb.Conn, screen *xproto.ScreenInfo, maxPixels int) (randrConfiguration, error) {
	var out randrConfiguration
	out.root = screen.Root
	res, e := randr.GetScreenResourcesCurrent(c, screen.Root).Reply()
	if e != nil {
		return out, e
	}
	if res == nil {
		return out, desktop.ErrUnsupportedDisplayMode
	}
	g, e := xproto.GetGeometry(c, xproto.Drawable(screen.Root)).Reply()
	if e != nil {
		return out, e
	}
	if g == nil {
		return out, desktop.ErrUnsupportedDisplayMode
	}
	out.size = image.Pt(int(g.Width), int(g.Height))
	var active *randr.GetCrtcInfoReply
	for _, id := range res.Crtcs {
		cr, e := randr.GetCrtcInfo(c, id, res.ConfigTimestamp).Reply()
		if e != nil {
			return out, e
		}
		if cr == nil || cr.Status != randr.SetConfigSuccess {
			return out, desktop.ErrDisplayModeUnavailable
		}
		if cr.Mode == 0 || len(cr.Outputs) == 0 {
			continue
		}
		if active != nil {
			return out, fmt.Errorf("%w: multiple active XRandR CRTCs", desktop.ErrUnsupportedDisplayMode)
		}
		out.crtc = id
		active = cr
	}
	if active == nil || active.X != 0 || active.Y != 0 || active.Rotation != randr.RotationRotate0 || int(active.Width) != out.size.X || int(active.Height) != out.size.Y {
		return out, fmt.Errorf("%w: root is not a single unrotated active CRTC", desktop.ErrUnsupportedDisplayMode)
	}
	out.mode = active.Mode
	out.outputs = slices.Clone(active.Outputs)
	support := make(map[randr.Mode]int)
	preferred := make(map[randr.Mode]int)
	for _, id := range out.outputs {
		o, e := randr.GetOutputInfo(c, id, res.ConfigTimestamp).Reply()
		if e != nil {
			return out, e
		}
		if o == nil || o.Status != randr.SetConfigSuccess || o.Connection != randr.ConnectionConnected || o.Crtc != out.crtc {
			return out, desktop.ErrDisplayModeUnavailable
		}
		for i, m := range o.Modes {
			support[m]++
			if i < int(o.NumPreferred) {
				preferred[m]++
			}
		}
	}
	limits, e := randr.GetScreenSizeRange(c, screen.Root).Reply()
	if e != nil {
		return out, e
	}
	if limits == nil {
		return out, desktop.ErrUnsupportedDisplayMode
	}
	for _, m := range res.Modes {
		id := randr.Mode(m.Id)
		w, h := int(m.Width), int(m.Height)
		if support[id] != len(out.outputs) || w < int(limits.MinWidth) || h < int(limits.MinHeight) || w > int(limits.MaxWidth) || h > int(limits.MaxHeight) || w <= 0 || h <= 0 || int64(w)*int64(h) > int64(maxPixels) {
			continue
		}
		size := image.Pt(w, h)
		out.sizes = append(out.sizes, desktop.DisplayMode{ID: strconv.FormatUint(uint64(id), 10), PixelSize: size, LogicalSize: size, RefreshMilliHz: modeRate(m), Current: id == out.mode, Preferred: preferred[id] == len(out.outputs)})
	}
	out.mm = image.Pt(int(screen.WidthInMillimeters), int(screen.HeightInMillimeters))
	// XGB's generated GetScreenInfo.Reply incorrectly decodes variable
	// refresh-rate records on some servers. Only the fixed header and
	// size record are needed; validate those bounded offsets explicitly.
	if raw, e := randr.GetScreenInfo(c, screen.Root).Cookie.Reply(); e == nil && len(raw) >= 32 {
		count, index := int(xgb.Get16(raw[20:22])), int(xgb.Get16(raw[22:24]))
		offset := 32 + index*8
		if index < count && offset+8 <= len(raw) && int(xgb.Get16(raw[offset:offset+2])) == out.size.X && int(xgb.Get16(raw[offset+2:offset+4])) == out.size.Y {
			out.mm = image.Pt(int(xgb.Get16(raw[offset+4:offset+6])), int(xgb.Get16(raw[offset+6:offset+8])))
		}
	}
	// Some headless servers report no physical dimensions. Use a 96dpi
	// equivalent only for that case; preserve existing DPI otherwise.
	if out.mm.X <= 0 {
		out.mm.X = max(1, out.size.X*254/960)
	}
	if out.mm.Y <= 0 {
		out.mm.Y = max(1, out.size.Y*254/960)
	}
	sort.Slice(out.sizes, func(i, j int) bool {
		a, b := out.sizes[i], out.sizes[j]
		if a.PixelSize.X != b.PixelSize.X {
			return a.PixelSize.X < b.PixelSize.X
		}
		if a.PixelSize.Y != b.PixelSize.Y {
			return a.PixelSize.Y < b.PixelSize.Y
		}
		if a.RefreshMilliHz != b.RefreshMilliHz {
			return a.RefreshMilliHz > b.RefreshMilliHz
		}
		return a.ID < b.ID
	})
	return out, nil
}

func (p *Provider) DisplayModes(ctx context.Context, id string) ([]desktop.DisplayMode, error) {
	c, e := p.connect(ctx)
	if e != nil {
		return nil, e
	}
	defer c.Close()
	if !randrReady(c) {
		return nil, desktop.ErrUnsupportedDisplayMode
	}
	screen, e := screenByID(c, id)
	if e != nil {
		return nil, e
	}
	cfg, e := inspectRandR(c, screen, p.opt.MaxPixels)
	return cfg.sizes, e
}

func resizeAvailable(c *xgb.Conn, s *xproto.ScreenInfo, maxPixels int) bool {
	if !randrReady(c) {
		return false
	}
	cfg, e := inspectRandR(c, s, maxPixels)
	return e == nil && slices.ContainsFunc(cfg.sizes, func(m desktop.DisplayMode) bool { return !m.Current })
}

func (p *Provider) SetDisplayMode(ctx context.Context, id, mode string) error {
	if !p.opt.AllowResize {
		return desktop.ErrUnsupportedDisplayMode
	}
	c, e := p.connect(ctx)
	if e != nil {
		return e
	}
	defer c.Close()
	if !randrReady(c) {
		return desktop.ErrUnsupportedDisplayMode
	}
	screen, e := screenByID(c, id)
	if e != nil {
		return e
	}
	if e = ctx.Err(); e != nil {
		return e
	}
	// Serialize this small native transaction with other X clients. Capture
	// cannot see its intermediate framebuffer size on another connection.
	if e = xproto.GrabServerChecked(c).Check(); e != nil {
		return e
	}
	defer xproto.UngrabServer(c)
	if e = ctx.Err(); e != nil {
		return e
	}
	before, e := inspectRandR(c, screen, p.opt.MaxPixels)
	if e != nil {
		return e
	}
	i := slices.IndexFunc(before.sizes, func(m desktop.DisplayMode) bool { return m.ID == mode })
	if i < 0 {
		return desktop.ErrDisplayModeUnavailable
	}
	target := before.sizes[i]
	if target.Current {
		return nil
	}
	modeNum, e := strconv.ParseUint(mode, 10, 32)
	if e != nil {
		return desktop.ErrDisplayModeUnavailable
	}
	// Once mutation starts, finish the short transaction or rollback even
	// if caller cancels. Otherwise cancellation could strand a partial layout.
	if e = applyRandR(c, before, randr.Mode(modeNum), target.PixelSize); e != nil {
		rollback := applyRandR(c, before, before.mode, before.size)
		if rollback != nil {
			return errors.Join(e, fmt.Errorf("x11: display rollback failed: %w", rollback))
		}
		return e
	}
	after, e := inspectRandR(c, screen, p.opt.MaxPixels)
	if e != nil || after.mode != randr.Mode(modeNum) || after.size != target.PixelSize {
		rollback := applyRandR(c, before, before.mode, before.size)
		return errors.Join(fmt.Errorf("x11: display mode change not confirmed: %v", e), rollback)
	}
	return nil
}

func applyRandR(c *xgb.Conn, original randrConfiguration, mode randr.Mode, target image.Point) error {
	g, e := xproto.GetGeometry(c, xproto.Drawable(original.root)).Reply()
	if e != nil {
		return e
	}
	if g == nil {
		return desktop.ErrDisplayModeUnavailable
	}
	current := image.Pt(int(g.Width), int(g.Height))
	intermediate := image.Pt(max(current.X, target.X), max(current.Y, target.Y))
	// Shrinking a root before its active CRTC fits would fail BadMatch;
	// growing first and shrinking last supports mixed dimension changes.
	if intermediate != current {
		if e = setRandRSize(c, original, intermediate); e != nil {
			return e
		}
	}
	res, e := randr.GetScreenResourcesCurrent(c, original.root).Reply()
	if e != nil {
		return e
	}
	if res == nil {
		return desktop.ErrDisplayModeUnavailable
	}
	r, e := randr.SetCrtcConfig(c, original.crtc, xproto.TimeCurrentTime, res.ConfigTimestamp, 0, 0, mode, randr.RotationRotate0, original.outputs).Reply()
	if e != nil {
		return e
	}
	if r == nil || r.Status != randr.SetConfigSuccess {
		return fmt.Errorf("x11: RandR SetCrtcConfig rejected (status %v)", r)
	}
	if target != intermediate {
		return setRandRSize(c, original, target)
	}
	return nil
}

func setRandRSize(c *xgb.Conn, cfg randrConfiguration, size image.Point) error {
	if size.X <= 0 || size.Y <= 0 || size.X > 65535 || size.Y > 65535 {
		return desktop.ErrUnsupportedDisplayMode
	}
	mmX := uint32(max(1, (int64(cfg.mm.X)*int64(size.X)+int64(cfg.size.X)/2)/int64(cfg.size.X)))
	mmY := uint32(max(1, (int64(cfg.mm.Y)*int64(size.Y)+int64(cfg.size.Y)/2)/int64(cfg.size.Y)))
	return randr.SetScreenSizeChecked(c, cfg.root, uint16(size.X), uint16(size.Y), mmX, mmY).Check()
}

func (d *captured) Resize(ctx context.Context, size image.Point) error {
	if err := d.setSize(ctx, size); err != nil {
		return err
	}
	// Wait for new dimensions to be published, not just server mode success.
	for {
		f, ch, e := d.store.PixelSnapshot(ctx)
		if e != nil {
			return e
		}
		if f.Buffer.Bounds().Size() == size {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ch:
		}
	}
}
func (d *captured) setSize(ctx context.Context, size image.Point) error {
	d.modeMu.Lock()
	defer d.modeMu.Unlock()
	if d.modeClosed {
		return fmt.Errorf("x11: desktop closed")
	}
	if d.modeProvider == nil {
		return desktop.ErrUnsupportedDisplayMode
	}
	id := strconv.FormatUint(uint64(d.root), 10)
	modes, e := d.modeProvider.DisplayModes(ctx, id)
	if e != nil {
		return e
	}
	chosen := ""
	for _, m := range modes {
		if m.PixelSize == size {
			if m.Current {
				return nil
			}
			if chosen == "" || m.Preferred {
				chosen = m.ID
			}
			if m.Preferred {
				break
			}
		}
	}
	if chosen == "" {
		return desktop.ErrDisplayModeUnavailable
	}
	if e = d.modeProvider.SetDisplayMode(ctx, id, chosen); e != nil {
		return e
	}
	select {
	case d.geometryChanged <- struct{}{}:
	default:
	}
	return nil
}

var _ desktop.DisplayModeManager = (*Provider)(nil)
var _ desktop.Resizer = (*captured)(nil)
