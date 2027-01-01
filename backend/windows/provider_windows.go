//go:build windows

// Package windows implements active monitor capture through DXGI Desktop
// Duplication (or explicit/reportable GDI fallback) with optional Win32
// SendInput. A preinstalled signed virtual-monitor driver can expose a normal
// active monitor; this slice never installs a driver or creates monitors.
package windows

import (
	"context"
	"errors"
	"fmt"
	"image"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aiwaki/makc"
	sc "github.com/go-mswin/screencapture"
	"github.com/go-mswin/win32"

	"github.com/VaalaCat/go-desktop/backend/internal/control"
	cursorbackend "github.com/VaalaCat/go-desktop/backend/internal/cursor"
	"github.com/VaalaCat/go-desktop/backend/windows/nativecapture"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/framestore"
)

type Options struct {
	AllowResize                  bool // explicit authorization for native mode change, not driver installation
	AllowVirtualOutputManagement bool // authorize enable/disable of existing INDIRECT_VIRTUAL targets only
	// IndependentCursor prefers direct DXGI capture with its cursor side
	// channel; cursor-free GDI and Win32 cursor metadata are the automatic
	// fallback when duplication cannot open. RequireDXGI forbids fallback.
	IndependentCursor bool
	// TrustNativeDXGIDamage explicitly selects the experimental direct DXGI
	// dirty/move-destination CPU staging implementation; never falls back to GDI.
	TrustNativeDXGIDamage bool
	// NativeSurfaces uses a single DXGI GPU texture source with optional native controls. CPU snapshots request explicit lazy staging readback.
	NativeSurfaces bool
	// PreferNativeSurfaces tries a coherent texture capture with bounded
	// startup, retaining the direct CPU DXGI/GDI paths as fallback.
	PreferNativeSurfaces bool
	FPS                  float64
	MaxPixels            int
	StartupTimeout       time.Duration
	AllowInput           bool
	AllowClipboard       bool // explicit permission to synchronize the system clipboard
	// RequireDXGI forbids the GDI fallback. ShowsCursor instead requests GDI,
	// since the DXGI sibling library does not compose the separate cursor.
	RequireDXGI bool
	ShowsCursor bool
}
type Provider struct {
	opt           Options
	displayModeMu sync.Mutex
	windowTargets winTargetRegistry
}

func NewProvider(o Options) *Provider {
	if o.FPS <= 0 {
		o.FPS = 30
	}
	if o.MaxPixels <= 0 {
		o.MaxPixels = frame.DefaultMaxPixels
	}
	if o.StartupTimeout <= 0 {
		o.StartupTimeout = 12 * time.Second
	}
	return &Provider{opt: o}
}

// Prefer direct duplication for independent-cursor capture as well as
// explicit damage or rotated captures. It publishes damage patches without
// relying on the cursor-free GDI path. NativeSurfaces remains a distinct
// strict mode, handled before this choice.
func preferDirectCPU(o Options, d sc.Display) bool {
	rotated := d.Rotation >= sc.Rotation90 && d.Rotation <= sc.Rotation270
	return !o.NativeSurfaces && !o.ShowsCursor && d.Duplicable() && (o.IndependentCursor || o.TrustNativeDXGIDamage || rotated)
}

func (p *Provider) Capabilities(ctx context.Context) (desktop.Capabilities, error) {
	if e := ctx.Err(); e != nil {
		return desktop.Capabilities{}, e
	}
	if !sc.Available() {
		return desktop.Capabilities{}, nil
	}
	ds, e := sc.Displays(ctx)
	if errors.Is(e, sc.ErrPermissionDenied) {
		e = fmt.Errorf("%w: %w", e, desktop.ErrPermissionRequired)
	}
	if e != nil {
		return desktop.Capabilities{}, e
	}
	usable, inputUsable, cursorUsable := false, false, false
	for _, d := range ds {
		rotated := d.Rotation != sc.RotationIdentity && d.Rotation != sc.RotationUnspecified
		rotatedDXGI := d.Duplicable() && rotated && !p.opt.ShowsCursor && d.Rotation <= sc.Rotation270
		if d.Rotation > sc.Rotation270 {
			continue
		}
		if p.opt.NativeSurfaces && !nativecapture.SupportsGPUDisplay(d) {
			continue
		}
		if (p.opt.RequireDXGI || p.opt.TrustNativeDXGIDamage) && !d.Duplicable() {
			continue
		}
		if p.opt.ShowsCursor && (p.opt.IndependentCursor || p.opt.RequireDXGI || p.opt.TrustNativeDXGIDamage || p.opt.NativeSurfaces) {
			continue
		}
		nativeCursor := p.opt.NativeSurfaces || p.opt.TrustNativeDXGIDamage || rotatedDXGI || preferDirectCPU(p.opt, d)
		if p.opt.IndependentCursor && !nativeCursor && (p.opt.RequireDXGI || rotated || !winCursorAvailable()) {
			continue
		}
		usable = true
		cursorUsable = cursorUsable || p.opt.IndependentCursor && (nativeCursor || winCursorAvailable())
		// Selected rotated source still requires live mode and identity validation in Open.
		inputUsable = inputUsable || (!rotated || rotatedDXGI) && d.Bounds.W == d.PixelWidth && d.Bounds.H == d.PixelHeight
	}
	// Windows has no universal TCC-style injection preflight. Input is only
	// a candidate capability for the current interactive session; UIPI may
	// reject elevated applications, secure desktop and inaccessible sessions.
	var pointer desktop.PointerCapabilities
	if inputUsable && p.opt.AllowInput {
		pointer = digitizerCaps()
	}
	return desktop.Capabilities{Digitizer: pointer, Resize: usable && p.canResize(ctx, ds), Clipboard: usable && p.opt.AllowClipboard && clipboardAvailable(), Capture: usable, Cursor: cursorUsable, Input: inputUsable && p.opt.AllowInput, PhysicalKeys: inputUsable && p.opt.AllowInput, TextInput: inputUsable && p.opt.AllowInput}, nil
}
func (p *Provider) ListDisplays(ctx context.Context) ([]desktop.Display, error) {
	ds, e := sc.Displays(ctx)
	if errors.Is(e, sc.ErrPermissionDenied) {
		e = fmt.Errorf("%w: %w", e, desktop.ErrPermissionRequired)
	}
	if e != nil {
		return nil, e
	}
	virtual, _ := queryVirtualTargets(ctx)
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	out := make([]desktop.Display, 0, len(ds))
	for _, d := range ds {
		b := d.Bounds
		out = append(out, desktop.Display{ID: strconv.FormatUint(d.ID, 10), Name: d.DeviceName, Bounds: image.Rect(b.X, b.Y, b.X+b.W, b.Y+b.H), PixelSize: image.Pt(d.PixelWidth, d.PixelHeight), Virtual: isVirtualTarget(virtual, d.DeviceName)})
	}
	return out, nil
}
func monitorGeometry(id uint64, name string, rotation sc.Rotation) (control.Geometry, error) {
	mi, e := win32.GetMonitorInfo(win32.HMONITOR(id))
	if e != nil {
		return control.Geometry{}, fmt.Errorf("windows: monitor no longer active: %w", e)
	}
	if !strings.EqualFold(mi.Device(), name) {
		return control.Geometry{}, fmt.Errorf("windows: monitor identity changed; reopen capture")
	}
	r := mi.RcMonitor
	g := control.Geometry{X: float64(r.Left), Y: float64(r.Top), W: float64(r.Right - r.Left), H: float64(r.Bottom - r.Top)}
	if rotation != sc.RotationUnspecified && rotation != sc.RotationIdentity {
		g.Rotation = 90
	}
	if !g.Valid() {
		return control.Geometry{}, fmt.Errorf("windows: invalid monitor geometry")
	}
	return g, nil
}
func (p *Provider) Open(ctx context.Context, spec desktop.Spec) (_ desktop.Desktop, err error) {
	if !spec.Target.Empty() {
		return nil, desktop.ErrUnsupportedTarget
	}
	defer func() {
		if errors.Is(err, sc.ErrPermissionDenied) && !errors.Is(err, desktop.ErrPermissionRequired) {
			err = fmt.Errorf("%w: %w", err, desktop.ErrPermissionRequired)
		}
	}()
	if spec.Virtual {
		return nil, fmt.Errorf("windows: install/configure a signed IddCx virtual-display driver separately, then select its active monitor ID; automatic creation not implemented")
	}
	if spec.Size != (image.Point{}) {
		return nil, fmt.Errorf("%w: enumerate and explicitly set a native mode before opening capture", desktop.ErrUnsupportedDisplayMode)
	}
	if p.opt.IndependentCursor && p.opt.ShowsCursor {
		return nil, fmt.Errorf("windows: independent cursor requires direct DXGI native/damage backend or cursor-free GDI; cannot embed twice")
	}
	if (p.opt.RequireDXGI || p.opt.TrustNativeDXGIDamage || p.opt.NativeSurfaces) && p.opt.ShowsCursor {
		return nil, fmt.Errorf("windows: DXGI cannot composite cursor in this adapter; choose one option")
	}
	ctx, cancel := context.WithTimeout(ctx, p.opt.StartupTimeout)
	defer cancel()
	ds, e := sc.Displays(ctx)
	if e != nil {
		return nil, e
	}
	var d *sc.Display
	for i := range ds {
		if (spec.DisplayID == "" && ds[i].Primary) || spec.DisplayID == strconv.FormatUint(ds[i].ID, 10) {
			d = &ds[i]
			break
		}
	}
	if d == nil {
		return nil, fmt.Errorf("windows: display %q not present", spec.DisplayID)
	}
	rotatedDXGI := d.Duplicable() && d.Rotation >= sc.Rotation90 && d.Rotation <= sc.Rotation270 && !p.opt.ShowsCursor
	if d.Rotation > sc.Rotation270 {
		return nil, fmt.Errorf("windows: unsupported output rotation")
	}
	if (p.opt.RequireDXGI || p.opt.TrustNativeDXGIDamage) && !d.Duplicable() {
		return nil, fmt.Errorf("windows: selected display does not support DXGI duplication")
	}
	w, h := d.PixelWidth, d.PixelHeight
	if w <= 0 || h <= 0 || int64(w)*int64(h) > int64(p.opt.MaxPixels) {
		return nil, fmt.Errorf("windows: invalid/over-limit capture size")
	}
	var geometry control.Geometry
	var inputLayout func() (control.Geometry, error)
	if p.opt.AllowInput {
		geometry, inputLayout, e = inputMonitorLayout(*d, image.Pt(w, h), rotatedDXGI)
		if e != nil {
			return nil, e
		}
	}
	var base *captured
	var nativeErr error
	if p.opt.NativeSurfaces || p.opt.PreferNativeSurfaces && !p.opt.TrustNativeDXGIDamage && !p.opt.ShowsCursor && nativecapture.SupportsGPUDisplay(*d) {
		if p.opt.NativeSurfaces && p.opt.TrustNativeDXGIDamage {
			return nil, fmt.Errorf("windows: native surfaces and CPU-only DXGI damage mode are mutually exclusive")
		}
		attempt, stopAttempt := ctx, func() {}
		if !p.opt.NativeSurfaces {
			attempt, stopAttempt = context.WithTimeout(ctx, min(3*time.Second, p.opt.StartupTimeout/3))
		}
		base, nativeErr = p.openNativeSurface(attempt, *d, image.Pt(w, h))
		stopAttempt()
		if nativeErr != nil && (p.opt.NativeSurfaces || ctx.Err() != nil) {
			return nil, nativeErr
		}
	}
	if base == nil && preferDirectCPU(p.opt, *d) {
		// Direct duplication supplies native damage and independent pointer
		// metadata. In automatic mode a failed driver's startup is not a
		// fatal capability loss: reserve time for cursor-free GDI fallback.
		strict := p.opt.RequireDXGI || p.opt.TrustNativeDXGIDamage || rotatedDXGI
		probeCtx, stopProbe := ctx, func() {}
		if !strict {
			probeCtx, stopProbe = context.WithTimeout(ctx, min(3*time.Second, p.opt.StartupTimeout/2))
		}
		cpu, err := nativecapture.OpenCPUWithCursor(probeCtx, *d, p.opt.MaxPixels, p.opt.FPS, p.opt.IndependentCursor)
		stopProbe()
		if err != nil {
			if strict || ctx.Err() != nil {
				return nil, err
			}
			nativeErr = errors.Join(nativeErr, err)
		} else {
			base = &captured{cpu: cpu}
		}
	}
	if base == nil {
		var nativeCursor *cursorbackend.Poller
		if p.opt.IndependentCursor {
			nativeCursor, e = newWinCursor(*d)
			if e != nil {
				return nil, errors.Join(nativeErr, e)
			}
		}
		backend := sc.BackendAuto
		if p.opt.IndependentCursor {
			backend = sc.BackendGDI
		}
		if p.opt.RequireDXGI {
			backend = sc.BackendDuplication
		}
		stream, e := sc.CaptureDisplay(ctx, *d, sc.Options{Width: w, Height: h, QueueDepth: 3, FPS: p.opt.FPS, ShowsCursor: p.opt.ShowsCursor, Backend: backend})
		if e != nil {
			if nativeCursor != nil {
				nativeCursor.Close()
			}
			return nil, errors.Join(nativeErr, e)
		}
		first, e := stream.WaitFrame(ctx)
		if e != nil {
			stream.Close()
			if nativeCursor != nil {
				nativeCursor.Close()
			}
			return nil, errors.Join(nativeErr, fmt.Errorf("windows: first frame: %w", e))
		}
		if first.Width != w || first.Height != h {
			stream.Close()
			if nativeCursor != nil {
				nativeCursor.Close()
			}
			return nil, fmt.Errorf("windows: unexpected frame size: %dx%d", first.Width, first.Height)
		}
		store := framestore.NewStore(p.opt.MaxPixels)
		if e = store.PublishBGRA(first.Pix, first.Stride, first.Width, first.Height, first.At); e != nil {
			stream.Close()
			if nativeCursor != nil {
				nativeCursor.Close()
			}
			return nil, e
		}
		life, stop := context.WithCancel(context.Background())
		base = &captured{cursor: nativeCursor, store: store, stream: stream, expected: image.Pt(w, h), stop: stop, done: make(chan struct{})}
		go base.pump(life)
	}

	if p.opt.AllowClipboard {
		base.clipboard, e = newWinClipboard()
		if e != nil {
			return nil, errors.Join(e, base.Close())
		}
	}
	if !p.opt.AllowInput {
		return base, nil
	}
	if _, e := inputLayout(); e != nil {
		return nil, errors.Join(e, base.Close())
	}
	m, e := makc.OpenContext(ctx, makc.WithMouseInjection(makc.MouseInjectionSendInput), makc.WithKeyboardInjection(makc.KeyboardInjectionSendInput))
	if e != nil {
		return nil, errors.Join(e, base.Close())
	}
	return &controlled{captured: base, native: m, controller: control.NewController(control.MAKCDriver{Client: m}, image.Pt(w, h), geometry, inputLayout), inputLayout: inputLayout, digitizer: newWinDigitizer(image.Pt(w, h), inputLayout)}, nil
}

// openNativeSurface verifies the first lease before publishing the selected
// desktop. A rejected source is fully closed before any fallback starts.
func (p *Provider) openNativeSurface(ctx context.Context, d sc.Display, size image.Point) (*captured, error) {
	source, err := nativecapture.NewProvider(nativecapture.Options{StartupTimeout: p.opt.StartupTimeout, IndependentCursor: p.opt.IndependentCursor}).Open(ctx, desktop.Spec{DisplayID: strconv.FormatUint(d.ID, 10)})
	if err != nil {
		return nil, err
	}
	surface, ok := source.(frame.SurfaceSource)
	if !ok {
		source.Close()
		return nil, frame.ErrSurfaceUnavailable
	}
	f, _, err := surface.SnapshotSurface(ctx)
	if err == nil {
		desc, de := f.Surface.Desc()
		err = de
		if err == nil && desc.Size != size {
			err = fmt.Errorf("windows: selected display texture changed dimensions")
		}
	}
	f.Close()
	if err == nil {
		// Automatic hybrid callers still need an exact CPU repair. Prove
		// the initial surface/pixel readback can complete before selecting
		// it; strict native-only capture deliberately keeps readback optional.
		if !p.opt.NativeSurfaces {
			_, _, err = desktop.ReadPixels(ctx, source)
		}
	}
	if err != nil {
		source.Close()
		return nil, err
	}
	return &captured{gpu: source, expected: size}, nil
}

type captured struct {
	cursor    *cursorbackend.Poller
	clipboard *winClipboard
	store     *framestore.Store
	stream    *sc.Stream
	cpu       nativecapture.CPUStream
	gpu       desktop.Desktop
	expected  image.Point
	stop      context.CancelFunc
	done      chan struct{}
	once      sync.Once
	err       error
}

func (d *captured) Backend() string {
	if d.gpu != nil {
		if b, ok := d.gpu.(interface{ Backend() string }); ok {
			return b.Backend()
		}
		return "windows native surface"
	}
	if d.cpu != nil {
		return d.cpu.Backend()
	}
	return d.stream.Backend().String()
}
func (d *captured) CaptureStats() desktop.CaptureStats {
	if d.gpu != nil {
		if x, ok := d.gpu.(desktop.CaptureStatsSource); ok {
			return x.CaptureStats()
		}
		return desktop.CaptureStats{}
	}
	if d.cpu != nil {
		return d.cpu.CaptureStats()
	}
	s := d.stream.Stats()
	return desktop.CaptureStats{Frames: s.Frames, Idle: s.Idle, Superseded: s.Superseded, Last: s.Last}
}
func (d *captured) CaptureCallbackStats() desktop.CaptureCallbackStats {
	if d.gpu != nil {
		if x, ok := d.gpu.(desktop.CaptureCallbackStatsSource); ok {
			return x.CaptureCallbackStats()
		}
		return desktop.CaptureCallbackStats{}
	}
	if d.cpu != nil {
		return d.cpu.CaptureCallbackStats()
	}
	return desktop.CaptureCallbackStats{}
}
func (d *captured) NativeDamageStats() nativecapture.DXGIDamageStats {
	if d.cpu != nil {
		return d.cpu.NativeDamageStats()
	}
	return nativecapture.DXGIDamageStats{}
}
func (d *captured) Snapshot(ctx context.Context) (frame.Frame, <-chan struct{}, error) {
	if d.gpu != nil {
		return d.gpu.Snapshot(ctx)
	}
	if d.cpu != nil {
		return d.cpu.Snapshot(ctx)
	}
	return d.store.Snapshot(ctx)
}
func (d *captured) pump(ctx context.Context) {
	defer close(d.done)
	for {
		f, e := d.stream.WaitFrame(ctx)
		if e != nil {
			if ctx.Err() == nil {
				d.store.Fail(e)
			}
			return
		}
		if image.Pt(f.Width, f.Height) != d.expected {
			d.store.Fail(fmt.Errorf("windows: capture resolution changed; reopen monitor"))
			return
		}
		if e = d.store.PublishBGRA(f.Pix, f.Stride, f.Width, f.Height, f.At); e != nil {
			if ctx.Err() == nil {
				d.store.Fail(e)
			}
			return
		}
	}
}
func (d *captured) Close() error {
	d.once.Do(func() {
		if d.gpu != nil {
			d.cursor.Close()
			d.clipboard.close()
			d.err = d.gpu.Close()
			return
		}
		if d.cpu != nil {
			d.cursor.Close()
			d.clipboard.close()
			d.err = d.cpu.Close()
			return
		}
		d.stop()
		d.cursor.Close()
		d.clipboard.close()
		_ = d.store.Close()
		<-d.done
		d.err = d.stream.Close()
	})
	return d.err
}

type controlled struct {
	*captured
	native      *makc.Client
	controller  *control.Controller
	inputLayout func() (control.Geometry, error)
	digitizer   *winDigitizer
	once        sync.Once
	err         error
}

func (d *controlled) Input(ctx context.Context, e desktop.Event) error {
	if e.Kind == desktop.Clipboard {
		if d.clipboard == nil {
			return desktop.ErrUnsupportedInput
		}
		return d.SetClipboard(ctx, desktop.ClipboardContent{Text: e.Text})
	}
	if e.Kind == desktop.Key {
		if err := d.validateInput(ctx); err != nil {
			return err
		}
	}
	return d.controller.Input(ctx, e)
}
func (d *controlled) ResetInput(ctx context.Context) error {
	return errors.Join(d.controller.ResetInput(ctx), d.digitizer.Reset(ctx, false))
}
func (d *controlled) Close() error {
	d.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		reset := errors.Join(d.controller.Shutdown(ctx), d.digitizer.Reset(ctx, true))
		cancel()
		d.err = errors.Join(reset, d.native.Close(), d.captured.Close())
	})
	return d.err
}

var _ desktop.Provider = (*Provider)(nil)
var _ desktop.Desktop = (*captured)(nil)
var _ desktop.InputSink = (*controlled)(nil)

func (d *controlled) KeyPhysical(ctx context.Context, u desktop.KeyUsage, down bool) error {
	if e := d.validateInput(ctx); e != nil {
		return e
	}
	return d.controller.KeyPhysical(ctx, u, down)
}
func (d *controlled) TypeText(ctx context.Context, text string) error {
	if e := d.validateInput(ctx); e != nil {
		return e
	}
	return d.controller.TypeText(ctx, text)
}

func (d *controlled) validateInput(ctx context.Context) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	if _, e := d.inputLayout(); e != nil {
		return errors.Join(e, d.controller.ResetInput(ctx))
	}
	return nil
}

func (d *controlled) ScrollCapabilities() desktop.ScrollUnit {
	return d.controller.ScrollCapabilities()
}
