//go:build darwin && !ios

// Package darwin implements a macOS desktop.Provider with no CGO.
// ScreenCaptureKit and CGEvent use dynamically linked system frameworks.
// The optional CGVirtualDisplay implementation uses a PRIVATE Apple API.
package darwin

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"image"
	"math"
	"strconv"
	"sync"
	"time"

	"github.com/aiwaki/makc"
	sc "github.com/go-macos/screencapture"
	vd "github.com/go-macos/virtualdisplay"

	"github.com/VaalaCat/go-desktop/backend/darwin/nativecapture"
	"github.com/VaalaCat/go-desktop/backend/internal/control"
	cursorbackend "github.com/VaalaCat/go-desktop/backend/internal/cursor"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

type Options struct {
	AllowResize bool // authorizes native physical modes and explicit virtual replacement (never in-place virtual mutation)
	// IndependentCursor is an explicit candidate mode via deprecated public
	// global-cursor APIs. Default false retains ScreenCaptureKit embedded cursor.
	IndependentCursor bool
	// TrustNativeDirtyRects opts into unverified ScreenCaptureKit damage metadata.
	TrustNativeDirtyRects bool
	// CPUFromNativeSurface is an explicit alternate CPU readback mode: retained
	// native mailbox with independent lossless CPU worker, no dirty metadata.
	CPUFromNativeSurface bool
	// NativeSurfaces keeps one IOSurface capture and enables explicit SurfaceSnapshot; CPU snapshots are on demand.
	NativeSurfaces bool
	// PreferNativeSurfaces tries an IOSurface capture and falls back to
	// direct ScreenCaptureKit CPU frames if the native path cannot open.
	PreferNativeSurfaces bool
	FPS                  float64
	MaxPixels            int
	StartupTimeout       time.Duration
	// Both capabilities are explicit opt-ins. No automatic permission request
	// or fallback to a physical screen takes place.
	AllowInput          bool
	AllowClipboard      bool // explicit permission to synchronize the system clipboard
	AllowPrivateVirtual bool
	VirtualName         string
	VirtualSerial       uint32
}
type Provider struct {
	displayModeMu sync.Mutex
	opt           Options
	virtualSlots  virtualSlots
	windowTargets macTargetRegistry
}

func NewProvider(opt Options) *Provider {
	if opt.FPS <= 0 {
		opt.FPS = 30
	}
	if opt.MaxPixels <= 0 {
		opt.MaxPixels = frame.DefaultMaxPixels
	}
	if opt.StartupTimeout <= 0 {
		opt.StartupTimeout = 12 * time.Second
	}
	if opt.VirtualName == "" {
		opt.VirtualName = "go-desktop Virtual"
	}
	return &Provider{opt: opt}
}
func (p *Provider) Capabilities(ctx context.Context) (desktop.Capabilities, error) {
	if e := ctx.Err(); e != nil {
		return desktop.Capabilities{}, e
	}
	c := desktop.Capabilities{Capture: sc.Available() && sc.Authorized(), Resize: false}
	c.Resize = c.Capture && p.canResize(ctx)
	c.Cursor = c.Capture && p.opt.IndependentCursor && macCursorAvailable()
	c.Clipboard = p.opt.AllowClipboard && c.Capture && clipboardAvailable()
	if p.opt.AllowPrivateVirtual && c.Capture {
		c.VirtualDisplay = vd.Available() == nil
	}
	if p.opt.AllowInput && c.Capture {
		q, e := loadQuartz()
		c.Input = e == nil && q.axTrusted()
		c.PhysicalKeys = c.Input
		c.TextInput = c.Input
	}
	return c, nil
}
func requireCapture() error {
	if !sc.Available() {
		return fmt.Errorf("darwin: ScreenCaptureKit unavailable")
	}
	if !sc.Authorized() {
		return fmt.Errorf("darwin: grant Screen Recording in Privacy & Security then reopen the app: %w: %w", desktop.ErrPermissionRequired, sc.ErrPermissionDenied)
	}
	return nil
}
func (p *Provider) ListDisplays(ctx context.Context) ([]desktop.Display, error) {
	if e := requireCapture(); e != nil {
		return nil, e
	}
	ds, e := sc.Displays(ctx)
	if e != nil {
		return nil, e
	}
	out := make([]desktop.Display, 0, len(ds))
	for _, d := range ds {
		// Bounds are global logical points; PixelSize is the reported pixel size
		// to use for capture. Other processes' virtual displays are not classified.
		name := fmt.Sprintf("Display %d", d.ID)
		if d.Main {
			name += " (main)"
		}
		virtual := p.virtualSlots.owns(d.ID)
		if virtual {
			name = p.opt.VirtualName
		}
		w, h := d.PixelWidth, d.PixelHeight
		if w <= 0 || h <= 0 {
			w, h = d.Width, d.Height
		}
		out = append(out, desktop.Display{ID: strconv.FormatUint(uint64(d.ID), 10), Name: name, Bounds: image.Rect(int(math.Floor(d.Frame.X)), int(math.Floor(d.Frame.Y)), int(math.Ceil(d.Frame.X+d.Frame.W)), int(math.Ceil(d.Frame.Y+d.Frame.H))), PixelSize: image.Pt(w, h), Virtual: virtual})
	}
	return out, nil
}
func stableSerial(name string, size image.Point) uint32 {
	h := fnv.New32a()
	fmt.Fprintf(h, "%s|%dx%d", name, size.X, size.Y)
	if h.Sum32() == 0 {
		return 1
	}
	return h.Sum32()
}
func findDisplay(ctx context.Context, id uint32, wait bool) (sc.Display, error) {
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	for {
		ds, e := sc.Shareable(ctx)
		if e != nil {
			return sc.Display{}, e
		}
		if id == 0 {
			return ds.MainDisplay()
		}
		if d, e := ds.Display(id); e == nil {
			return d, nil
		} else if !wait {
			return sc.Display{}, e
		}
		select {
		case <-ctx.Done():
			return sc.Display{}, fmt.Errorf("darwin: display %d not visible to ScreenCaptureKit: %w", id, ctx.Err())
		case <-ticker.C:
		}
	}
}

// Open creates a dedicated capture of one display. The startup context
// bounds discovery and first-frame wait; the successful desktop has its own
// lifetime and must be closed explicitly. A virtual display is never silently
// substituted with a physical display. Resize is deliberately unsupported
// for CGVirtualDisplay in-place because mode changes can pin it until process exit.
// Explicit make-before-break replacement is allowed on a distinct monitor identity.
func (p *Provider) Open(ctx context.Context, spec desktop.Spec) (result desktop.Desktop, retErr error) {
	if !spec.Target.Empty() {
		return nil, desktop.ErrUnsupportedTarget
	}
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	if e := requireCapture(); e != nil {
		return nil, e
	}
	defer func() {
		if errors.Is(retErr, sc.ErrPermissionDenied) && !errors.Is(retErr, desktop.ErrPermissionRequired) {
			retErr = fmt.Errorf("%w: %w", retErr, desktop.ErrPermissionRequired)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, p.opt.StartupTimeout)
	defer cancel()
	var q quartzAPI
	if p.opt.AllowInput {
		var e error
		q, e = loadQuartz()
		if e != nil {
			return nil, e
		}
		if !q.axTrusted() {
			return nil, fmt.Errorf("darwin: grant Accessibility for input and reopen the app: %w", desktop.ErrPermissionRequired)
		}
	}
	var id uint32
	var v *vd.Display
	reserved := false
	var serial uint32
	// Create a virtual display before enumerating displays (CoreGraphics mode
	// cache can otherwise fail to report modes created later in this process).
	if spec.Virtual {
		if !p.opt.AllowPrivateVirtual {
			return nil, fmt.Errorf("darwin: private virtual display requires explicit AllowPrivateVirtual")
		}
		if spec.DisplayID != "" {
			return nil, fmt.Errorf("darwin: virtual create and existing display ID are mutually exclusive")
		}
		size := spec.Size
		if size == (image.Point{}) {
			size = image.Pt(1920, 1080)
		}
		if size.X < vd.MinDimension || size.Y < vd.MinDimension || size.X > vd.MaxDimension || size.Y > vd.MaxDimension || int64(size.X)*int64(size.Y) > int64(p.opt.MaxPixels) {
			return nil, fmt.Errorf("darwin: invalid/over-limit virtual size %v", size)
		}
		serial = p.opt.VirtualSerial
		if serial == 0 {
			serial = stableSerial(p.opt.VirtualName, size)
		}
		if !p.virtualSlots.reserve(serial, p.opt.AllowResize) {
			return nil, fmt.Errorf("darwin: virtual display identity already reserved or replacement limit reached")
		}
		reserved = true
		var e error
		v, e = vd.Open(vd.Spec{Name: p.opt.VirtualName, Width: uint32(size.X), Height: uint32(size.Y), SerialNumber: serial, HiDPI: false})
		if e != nil {
			p.virtualSlots.release(serial)
			return nil, fmt.Errorf("darwin: create real extended display: %w", e)
		}
		id = v.ID()
		p.virtualSlots.created(serial, id)
	} else {
		if spec.Size != (image.Point{}) {
			return nil, fmt.Errorf("%w: enumerate and explicitly set a physical display mode before opening capture", desktop.ErrUnsupportedDisplayMode)
		}
		if spec.DisplayID != "" {
			n, e := strconv.ParseUint(spec.DisplayID, 10, 32)
			if e != nil || n == 0 {
				return nil, fmt.Errorf("darwin: invalid display ID %q", spec.DisplayID)
			}
			id = uint32(n)
		}
	}
	success := false
	defer func() {
		if !success && reserved {
			if cleanup := closeVirtual(v); cleanup != nil {
				retErr = errors.Join(retErr, cleanup)
			} else {
				p.virtualSlots.release(serial)
			}
		}
	}()
	d, e := findDisplay(ctx, id, spec.Virtual)
	if e != nil {
		return nil, e
	}
	if v != nil && d.ID != id {
		return nil, fmt.Errorf("darwin: wrong capture display selected")
	}
	w, h := d.PixelWidth, d.PixelHeight
	if w <= 0 || h <= 0 {
		w, h = d.Width, d.Height
	}
	if v != nil {
		vw, vh := v.Size()
		w, h = int(vw), int(vh)
	}
	if w <= 0 || h <= 0 || int64(w)*int64(h) > int64(p.opt.MaxPixels) {
		return nil, fmt.Errorf("darwin: capture dimensions %dx%d exceed limit", w, h)
	}
	var initial control.Geometry
	var inputLayout func() (control.Geometry, error)
	if p.opt.AllowInput {
		initial, inputLayout, e = q.inputLayout(d.ID, image.Pt(w, h))
		if e != nil {
			return nil, e
		}
	}
	var nativeCursor *cursorbackend.Poller
	if p.opt.IndependentCursor {
		nativeCursor, e = newMacCursor(d.ID, image.Pt(w, h))
		if e != nil {
			return nil, e
		}
	}
	// Direct ScreenCaptureKit callback mode copies then unlocks each sample
	// before publishing it. Unlike the old borrowed stream API, no native
	// pixel-buffer lock or retained CPU sample survives between callbacks.
	openCPU := nativecapture.OpenCPU
	if p.opt.CPUFromNativeSurface {
		openCPU = nativecapture.OpenCPUFromSurface
	}
	config := nativecapture.Options{FPS: p.opt.FPS, MaxPixels: p.opt.MaxPixels, StartupTimeout: p.opt.StartupTimeout, ShowsCursor: !p.opt.IndependentCursor, TrustNativeDirtyRects: p.opt.TrustNativeDirtyRects}
	var stream nativecapture.CPUStream
	var nativeActive bool
	var nativeErr error
	if p.opt.NativeSurfaces || p.opt.PreferNativeSurfaces && !p.opt.CPUFromNativeSurface {
		if p.opt.NativeSurfaces && p.opt.CPUFromNativeSurface {
			nativeCursor.Close()
			return nil, fmt.Errorf("darwin: native surface capture is incompatible with the CPU-only surface worker")
		}
		attempt, stopAttempt := ctx, func() {}
		if !p.opt.NativeSurfaces {
			attempt, stopAttempt = context.WithTimeout(ctx, min(3*time.Second, p.opt.StartupTimeout/3))
		}
		stream, nativeErr = p.openNativeSurface(attempt, d.ID, image.Pt(w, h), config)
		stopAttempt()
		nativeActive = nativeErr == nil
		if nativeErr != nil && (p.opt.NativeSurfaces || ctx.Err() != nil) {
			nativeCursor.Close()
			return nil, nativeErr
		}
	}
	if !nativeActive {
		stream, e = openCPU(ctx, d.ID, image.Pt(w, h), config)
		if e != nil {
			e = errors.Join(nativeErr, e)
		}
	}
	if e != nil {
		nativeCursor.Close()
		return nil, e
	}
	base := &captured{cursor: nativeCursor, stream: stream, nativeSurfaces: nativeActive, virtual: v, virtualSerial: serial, provider: p}
	// Transfer virtual ownership only once the first CPU snapshot is usable.
	success = true
	if p.opt.AllowClipboard {
		base.clipboard, e = newMacClipboard()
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
	native, e := makc.OpenContext(ctx)
	if e != nil {
		return nil, errors.Join(e, base.Close())
	}
	return &controlled{captured: base, native: native, controller: control.NewController(control.MAKCDriver{Client: native}, image.Pt(w, h), initial, inputLayout), inputLayout: inputLayout}, nil
}

func closeVirtual(v *vd.Display) error {
	if v == nil {
		return nil
	}
	if e := v.Close(); e != nil {
		return e
	}
	if e := vd.WaitGone(3*time.Second, v.ID()); e != nil {
		return fmt.Errorf("darwin: virtual display still present; exit creator process (mode changes may pin it): %w", e)
	}
	return nil
}

func (p *Provider) openNativeSurface(ctx context.Context, id uint32, size image.Point, config nativecapture.Options) (nativecapture.CPUStream, error) {
	source, err := nativecapture.NewProvider(config).Open(ctx, desktop.Spec{DisplayID: strconv.FormatUint(uint64(id), 10)})
	if err != nil {
		return nil, err
	}
	stream, ok := source.(nativecapture.CPUStream)
	if !ok {
		source.Close()
		return nil, fmt.Errorf("darwin: native capture has no CPU repair interface")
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
			err = fmt.Errorf("darwin: selected display texture changed dimensions")
		}
	}
	f.Close()
	if err == nil && !p.opt.NativeSurfaces {
		_, _, err = desktop.ReadPixels(ctx, source)
	}
	if err != nil {
		source.Close()
		return nil, err
	}
	return stream, nil
}

type captured struct {
	cursor         *cursorbackend.Poller
	clipboard      *macClipboard
	stream         nativecapture.CPUStream
	nativeSurfaces bool
	virtual        *vd.Display
	virtualSerial  uint32
	provider       *Provider
	once           sync.Once
	err            error
}

func (d *captured) Backend() string                    { return d.stream.Backend() }
func (d *captured) CaptureStats() desktop.CaptureStats { return d.stream.CaptureStats() }
func (d *captured) CaptureCallbackStats() desktop.CaptureCallbackStats {
	return d.stream.CaptureCallbackStats()
}
func (d *captured) Snapshot(ctx context.Context) (frame.Frame, <-chan struct{}, error) {
	return d.stream.Snapshot(ctx)
}
func (d *captured) Close() error {
	d.once.Do(func() {
		d.cursor.Close()
		d.clipboard.close()
		d.err = d.stream.Close()
		if d.virtual != nil {
			e := closeVirtual(d.virtual)
			d.err = errors.Join(d.err, e)
			if e == nil {
				d.provider.virtualSlots.release(d.virtualSerial)
			}
		}
	})
	return d.err
}

type controlled struct {
	*captured
	native      *makc.Client
	controller  *control.Controller
	inputLayout func() (control.Geometry, error)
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
	if e.Kind == desktop.Key || e.Kind == desktop.Pointer || e.Kind == desktop.Scroll {
		if err := d.validateInput(ctx); err != nil {
			return err
		}
	}
	return d.controller.Input(ctx, e)
}
func (d *controlled) ResetInput(ctx context.Context) error { return d.controller.ResetInput(ctx) }
func (d *controlled) Close() error {
	d.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		reset := d.controller.Shutdown(ctx)
		cancel()
		d.err = errors.Join(reset, d.native.Close(), d.captured.Close())
	})
	return d.err
}

var _ desktop.Provider = (*Provider)(nil)
var _ desktop.Desktop = (*captured)(nil)
var _ desktop.InputSink = (*controlled)(nil)
var _ desktop.InputResetter = (*controlled)(nil)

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
	q, e := loadQuartz()
	if e != nil {
		return e
	}
	if !q.axTrusted() {
		return fmt.Errorf("darwin: Accessibility permission unavailable: %w", desktop.ErrPermissionRequired)
	}

	if _, e := d.inputLayout(); e != nil {
		return errors.Join(e, d.controller.ResetInput(ctx))
	}
	return nil
}

func (d *controlled) ScrollCapabilities() desktop.ScrollUnit {
	return d.controller.ScrollCapabilities()
}
