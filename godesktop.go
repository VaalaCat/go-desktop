// Package godesktop is the small application-facing entry point for the native
// desktop SDK. It owns one persistent capture session and delegates capability
// implementation to desktop/engine and the platform providers. The defaults
// are capture-only: input, clipboard, virtual displays and mode changes require
// explicit options. No network listener, permission bypass or driver install.
package godesktop

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"sync"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/desktop/engine"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/errcode"
	"github.com/VaalaCat/go-desktop/internal/nativebackend"
)

type options struct {
	provider                         desktop.Provider
	spec                             desktop.Spec
	backend                          string
	fps                              float64
	input, clipboard, cursor, resize bool
	native, cpuCapture               bool
	renderNode                       string
	x11TemporaryTextKeymap           bool
	manageVirtual                    bool
	optionalCapabilities             bool
	portalRestorePath                string
}

// Option configures only the explicitly opened session; there are no global
// variables controlling a different session or the real desktop.
type Option func(*options) error

// WithX11TemporaryTextKeymap explicitly permits the X11 backend to
// temporarily lease unused global keycodes for otherwise unmapped text.
// Use only on a trusted display; normal ResetInput/Close restores leases.
func WithX11TemporaryTextKeymap() Option {
	return func(o *options) error { o.x11TemporaryTextKeymap = true; return nil }
}

func WithInput() Option          { return func(o *options) error { o.input = true; return nil } }
func WithClipboard() Option      { return func(o *options) error { o.clipboard = true; return nil } }
func WithSeparateCursor() Option { return func(o *options) error { o.cursor = true; return nil } }
func WithResize() Option         { return func(o *options) error { o.resize = true; return nil } }

// WithOptionalCapabilities skips unavailable clipboard, separate cursor and resize rights.
func WithOptionalCapabilities() Option {
	return func(o *options) error { o.optionalCapabilities = true; return nil }
}

// WithPortalRestoreTokenPath persists Portal consent in a private file. An
// empty path disables persistence. Other capture providers ignore this option.
func WithPortalRestoreTokenPath(path string) Option {
	return func(o *options) error { o.portalRestorePath = path; return nil }
}

// WithVirtualOutputManagement allows enabling/disabling already driver-created outputs.
func WithVirtualOutputManagement() Option {
	return func(o *options) error { o.manageVirtual = true; return nil }
}
func WithDisplay(id string) Option {
	return func(o *options) error {
		if id == "" {
			return errors.New("go-desktop: empty display ID")
		}
		if o.spec.Virtual || !o.spec.Target.Empty() {
			return errors.New("go-desktop: display and target selections are mutually exclusive")
		}
		o.spec.DisplayID = id
		return nil
	}
}

// WithVirtualDisplay requests explicit creation; never falls back to a real
// display. The built-in platform provider decides whether creation is available.
func WithVirtualDisplay(width, height int) Option {
	return func(o *options) error {
		if width <= 0 || height <= 0 || width > 65535 || height > 65535 || int64(width)*int64(height) > frame.DefaultMaxPixels {
			return errors.New("go-desktop: invalid virtual display dimensions")
		}
		if o.spec.DisplayID != "" || !o.spec.Target.Empty() {
			return errors.New("go-desktop: display and target selections are mutually exclusive")
		}
		o.spec.Virtual = true
		o.spec.Size = image.Pt(width, height)
		return nil
	}
}

// WithManagedVirtualDisplay requests a new compositor-managed virtual display
// without imposing dimensions. The selected provider must support that contract (such as built-in Linux
// Portal).
func WithManagedVirtualDisplay() Option {
	return func(o *options) error {
		if o.spec.DisplayID != "" || !o.spec.Target.Empty() {
			return errors.New("go-desktop: display and target selections are mutually exclusive")
		}
		o.spec.Virtual = true
		o.spec.Size = image.Point{}
		return nil
	}
}
func WithFPS(fps float64) Option {
	return func(o *options) error {
		if !(fps > 0 && fps <= 120) {
			return errors.New("go-desktop: FPS must be in (0,120]")
		}
		o.fps = fps
		return nil
	}
}

// WithBackend selects auto, x11, wayland, portal, darwin, or windows as applicable.
// A Wayland session never silently falls back to X11.
func WithBackend(name string) Option { return func(o *options) error { o.backend = name; return nil } }

// WithNativeSurfaces requests strict native GPU capture. Linux Wayland needs
// an authorized DRM render node (use WithRenderNode). No CPU fallback.
func WithNativeSurfaces() Option {
	return func(o *options) error { o.native, o.cpuCapture = true, false; return nil }
}

// WithCPUCapture selects CPU frame capture instead of the default native
// surface preference on capable desktop backends. Native pixel damage and
// independent cursor optimizations remain available.
func WithCPUCapture() Option {
	return func(o *options) error { o.native, o.cpuCapture, o.renderNode = false, true, ""; return nil }
}
func WithRenderNode(path string) Option {
	return func(o *options) error {
		if path == "" {
			return errors.New("go-desktop: empty render node")
		}
		o.renderNode = path
		o.native, o.cpuCapture = true, false
		return nil
	}
}

// WithProvider accepts a caller-owned custom provider (e.g. Portal or memory).
// The provider is responsible for its own native options; facade controls still
// require WithInput/WithClipboard/WithResize explicitly.
func WithProvider(p desktop.Provider) Option {
	return func(o *options) error {
		if p == nil {
			return errors.New("go-desktop: nil provider")
		}
		o.provider = p
		return nil
	}
}
func openOptionalProvider(ctx context.Context, o options, newProvider func(options) desktop.Provider) (desktop.Provider, error) {
	requested := desktop.Capabilities{Clipboard: o.clipboard, Cursor: o.cursor, Resize: o.resize}
	return nativebackend.PrepareOptionalProvider(ctx, o.optionalCapabilities, requested, func(c desktop.Capabilities) desktop.Provider {
		o.clipboard, o.cursor, o.resize = c.Clipboard, c.Cursor, c.Resize
		return newProvider(o)
	})
}

func resolve(ctx context.Context, opts []Option) (options, desktop.Provider, error) {
	o := options{fps: 30}
	for _, apply := range opts {
		if apply == nil {
			return o, nil, errors.New("go-desktop: nil option")
		}
		if err := apply(&o); err != nil {
			return o, nil, err
		}
	}
	if !o.spec.Target.Empty() && (o.clipboard || o.resize || o.cursor || o.manageVirtual || o.x11TemporaryTextKeymap) {
		return o, nil, errors.New("go-desktop: target capture does not grant desktop-wide capabilities")
	}
	if o.x11TemporaryTextKeymap {
		if !o.input || o.provider != nil {
			return o, nil, errors.New("go-desktop: X11 temporary text keymap requires WithInput and the built-in X11 provider")
		}
	}
	if o.provider != nil {
		return o, o.provider, nil
	}
	p, err := nativeProvider(ctx, o)
	return o, p, err
}

// Displays enumerates native monitors without creating a capture session.
func Displays(ctx context.Context, opts ...Option) ([]desktop.Display, error) {
	_, p, err := resolve(ctx, opts)
	if err != nil {
		return nil, err
	}
	return p.ListDisplays(ctx)
}

// Screenshot is a one-shot convenience: create an authorized capture,
// return an owned standard Go image, and close the session. For repeated
// capture call Open once and reuse the session instead.
func Screenshot(ctx context.Context, opts ...Option) (*image.NRGBA, error) {
	s, err := Open(ctx, opts...)
	if err != nil {
		return nil, err
	}
	img, err := s.Screenshot(ctx)
	return img, errors.Join(err, s.Close())
}

// Session owns its engine and one local, optionally controlled view.
// Advanced applications may Attach extra readers to the same capture.
type Session struct {
	e        *engine.Session
	provider desktop.Provider
	view     desktop.Desktop
	opt      options
	mu       sync.Mutex
	once     sync.Once
	closeErr error
	closed   bool
}

func Open(ctx context.Context, opts ...Option) (*Session, error) {
	o, p, err := resolve(ctx, opts)
	if err != nil {
		return nil, err
	}
	e, err := engine.Open(ctx, p, o.spec)
	if err != nil {
		return nil, err
	}
	if o.optionalCapabilities {
		caps := nativebackend.ProbeOpenCapabilities(ctx, e, desktop.Capabilities{Clipboard: o.clipboard, Cursor: o.cursor, Resize: o.resize})
		if err := ctx.Err(); err != nil {
			return nil, errors.Join(err, e.Close())
		}
		o.clipboard, o.cursor, o.resize = caps.Clipboard, caps.Cursor, caps.Resize
	}
	return &Session{e: e, provider: p, view: e.Attach(o.input || o.clipboard || o.resize), opt: o}, nil
}
func (s *Session) Close() error {
	s.once.Do(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.closed = true
		s.closeErr = errors.Join(s.view.Close(), s.e.Close())
	})
	return s.closeErr
}
func (s *Session) Capabilities(ctx context.Context) (desktop.Capabilities, error) {
	c, err := s.e.Capabilities(ctx)
	c.Input = c.Input && s.opt.input
	c.PhysicalKeys = c.PhysicalKeys && s.opt.input
	c.TextInput = c.TextInput && s.opt.input
	if p, ok := s.view.(desktop.PointerDevice); ok && s.opt.input {
		c.Digitizer = p.PointerCapabilities()
	} else {
		c.Digitizer = desktop.PointerCapabilities{}
	}
	c.Clipboard = c.Clipboard && s.opt.clipboard
	c.Cursor = c.Cursor && s.opt.cursor
	c.Resize = c.Resize && s.opt.resize
	return c, err
}
func (s *Session) ListDisplays(ctx context.Context) ([]desktop.Display, error) {
	return s.e.ListDisplays(ctx)
}

// SnapshotMode aliases the frame representation selection for callers that
// only import the simple SDK entry point.
type SnapshotMode = frame.SnapshotMode

const (
	SnapshotCPU    = frame.SnapshotCPU
	SnapshotNative = frame.SnapshotNative
	SnapshotPaired = frame.SnapshotPaired
)

// Snapshot provides the same image contract to CPU renderers and native GPU
// hosts. Default is an immutable pixel view; pass frame.SnapshotNative for
// an explicit zero-readback native lease, or SnapshotPaired for both when
// available. Close the result. Existing Capture/Screenshot/Surface remain.
func (s *Session) Snapshot(ctx context.Context, modes ...frame.SnapshotMode) (frame.Snapshot, error) {
	mode := frame.SnapshotCPU
	if len(modes) > 1 {
		return frame.Snapshot{}, ErrInvalidInput
	}
	if len(modes) == 1 {
		mode = modes[0]
	}
	f, _, e := desktop.ReadSnapshot(ctx, s.view, mode)
	return f, e
}

// WaitSnapshot waits for a newer identifier in the Snapshot API's mode-aware
// sequence domain. Close the returned Snapshot; stale GPU leases are
// released before waiting. Native mode never reads back pixels.
func (s *Session) WaitSnapshot(ctx context.Context, after uint64, mode frame.SnapshotMode) (frame.Snapshot, error) {
	for {
		f, ch, e := desktop.ReadSnapshot(ctx, s.view, mode)
		if e != nil {
			return frame.Snapshot{}, e
		}
		if f.Sequence > after {
			return f, nil
		}
		f.Close()
		select {
		case <-ctx.Done():
			return frame.Snapshot{}, ctx.Err()
		case <-ch:
		}
	}
}

// Capture returns the latest immutable frame. It is not a new OS capture
// process for each call. Native GPU sessions explicitly read back here.
func (s *Session) Capture(ctx context.Context) (frame.Frame, error) {
	f, _, err := s.view.Snapshot(ctx)
	return f, err
}

// WaitFrame waits for a sequence newer than after without busy polling.
func (s *Session) WaitFrame(ctx context.Context, after uint64) (frame.Frame, error) {
	for {
		f, ch, err := s.view.Snapshot(ctx)
		if err != nil {
			return frame.Frame{}, err
		}
		if f.Sequence > after {
			return f, nil
		}
		select {
		case <-ctx.Done():
			return frame.Frame{}, ctx.Err()
		case <-ch:
		}
	}
}

// Size returns the current native pixel geometry without a full CPU
// materialization. Native-surface sessions do not perform GPU readback.
func (s *Session) Size(ctx context.Context) (image.Point, error) {
	if s.opt.native {
		f, err := s.Surface(ctx)
		if err != nil {
			return image.Point{}, err
		}
		defer f.Close()
		desc, err := f.Surface.Desc()
		if err != nil {
			return image.Point{}, err
		}
		return desc.Size, nil
	}
	f, _, err := desktop.ReadPixels(ctx, s.view)
	if err != nil {
		return image.Point{}, err
	}
	return f.Buffer.Bounds().Size(), nil
}

// Screenshot returns a standard owned Go image in native-pixel coordinates.
func (s *Session) Screenshot(ctx context.Context) (*image.NRGBA, error) {
	f, _, err := desktop.ReadPixels(ctx, s.view)
	if err != nil {
		return nil, err
	}
	return pixelsToImage(f.Buffer, f.Buffer.Bounds())
}

// CaptureRegion returns an owned cropped image. Coordinates are relative to
// the selected display in native pixels; an invalid rectangle is an error.
func (s *Session) CaptureRegion(ctx context.Context, r image.Rectangle) (*image.NRGBA, error) {
	f, _, err := desktop.ReadPixels(ctx, s.view)
	if err != nil {
		return nil, err
	}
	return pixelsToImage(f.Buffer, r)
}
func pixelsToImage(b frame.PixelReader, r image.Rectangle) (*image.NRGBA, error) {
	if b == nil || r.Empty() || !r.In(b.Bounds()) {
		return nil, fmt.Errorf("%w: invalid capture region", ErrInvalidInput)
	}
	out := image.NewNRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	for y := 0; y < r.Dy(); y++ {
		row, dst := b.Row(r.Min.Y+y, r.Min.X, r.Dx()), out.Pix[y*out.Stride:(y+1)*out.Stride]
		frame.SwapRedBlue(dst, row, false)
	}
	return out, nil
}
func (s *Session) Pixel(ctx context.Context, x, y int) (color.NRGBA, error) {
	f, _, err := desktop.ReadPixels(ctx, s.view)
	if err != nil {
		return color.NRGBA{}, err
	}
	if !image.Pt(x, y).In(f.Buffer.Bounds()) {
		return color.NRGBA{}, ErrInvalidInput
	}
	b := f.Buffer.Row(y, x, 1)
	return color.NRGBA{R: b[2], G: b[1], B: b[0], A: b[3]}, nil
}
func (s *Session) WritePNG(ctx context.Context, w io.Writer) error {
	if w == nil {
		return errors.New("go-desktop: nil PNG writer")
	}
	img, err := s.Screenshot(ctx)
	if err != nil {
		return err
	}
	return png.Encode(w, img)
}

// Surface explicitly borrows a native GPU resource. Close the returned frame.
func (s *Session) Surface(ctx context.Context) (frame.SurfaceFrame, error) {
	src, ok := s.view.(frame.SurfaceSource)
	if !ok {
		return frame.SurfaceFrame{}, frame.ErrSurfaceUnavailable
	}
	f, _, err := src.SnapshotSurface(ctx)
	return f, err
}

// Attach allows a protocol or renderer to share the capture without opening
// another native handle. A controller cannot inject until it owns the engine's
// control token; release the local token via ReleaseControl when handing off.
func (s *Session) Attach(control bool) (desktop.Desktop, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, engine.ErrClosed
	}
	if control && !(s.opt.input || s.opt.clipboard || s.opt.resize) {
		return nil, ErrPermission
	}
	return s.e.Attach(control), nil
}

// AttachViewport is Attach with a fixed, aspect-fit output size. The shared
// desktop and other viewers retain their original geometry. Zero size bypasses
// the transform and preserves native GPU surfaces.
func (s *Session) AttachViewport(control bool, size image.Point) (desktop.Desktop, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, engine.ErrClosed
	}
	if control && !(s.opt.input || s.opt.clipboard || s.opt.resize) {
		return nil, ErrPermission
	}
	return s.e.AttachViewport(control, size)
}

// AttachScaledViewport starts at native dimensions. The caller can change
// transmission size through desktop.OutputSizer without resizing the display.
func (s *Session) AttachScaledViewport(input bool) (desktop.Desktop, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, engine.ErrClosed
	}
	if input && !(s.opt.input || s.opt.clipboard || s.opt.resize) {
		return nil, ErrPermission
	}
	return s.e.AttachScaledViewport(input), nil
}

// Switch changes the shared capture to an existing display without reopening the attachments.
func (s *Session) Switch(ctx context.Context, spec desktop.Spec) error {
	if spec.DisplayID == "" {
		return errors.New("go-desktop: empty display ID")
	}
	if spec.Virtual || !spec.Target.Empty() || spec.Size != (image.Point{}) {
		return ErrInvalidInput
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return engine.ErrClosed
	}
	if err := s.releaseLocked(ctx); err != nil {
		return err
	}
	return s.switchLocked(ctx, spec)
}

func (s *Session) switchLocked(ctx context.Context, spec desktop.Spec) error {
	g := s.e.Generation()
	err := s.e.Switch(ctx, spec)
	if s.e.Generation() != g {
		s.opt.spec = spec
	}
	return err
}

// ReplaceVirtualDisplay explicitly replaces a caller-owned virtual monitor
// make-before-break. It is not an in-place mode mutation. Real displays or
// provider-managed virtual sources must not be silently replaced.
func (s *Session) ReplaceVirtualDisplay(ctx context.Context, width, height int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return engine.ErrClosed
	}
	if !s.opt.resize || !s.opt.spec.Virtual {
		return ErrPermission
	}
	if s.opt.spec.Size == (image.Point{}) {
		return desktop.ErrUnsupportedDisplayMode
	}
	if width <= 0 || height <= 0 || width > 65535 || height > 65535 || int64(width)*int64(height) > frame.DefaultMaxPixels {
		return errors.New("go-desktop: invalid virtual display dimensions")
	}
	if s.opt.spec.Size == image.Pt(width, height) {
		return nil
	}
	if err := s.releaseLocked(ctx); err != nil {
		return err
	}
	return s.switchLocked(ctx, desktop.Spec{Virtual: true, Size: image.Pt(width, height)})
}

// DisplayModes enumerates exact native modes for a known display. This is
// independent of the live capture and never changes the OS.
func (s *Session) DisplayModes(ctx context.Context, id string) ([]desktop.DisplayMode, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, engine.ErrClosed
	}
	m, ok := s.provider.(desktop.DisplayModeManager)
	if !ok {
		return nil, desktop.ErrUnsupportedDisplayMode
	}
	return m.DisplayModes(ctx, id)
}

// SetDisplayMode applies a provider-enumerated, current topology mode with
// explicit WithResize permission. Supported native providers can reopen the
// same active display under a new generation, preserving attached views.
func (s *Session) SetDisplayMode(ctx context.Context, id, modeID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return engine.ErrClosed
	}
	if !s.opt.resize {
		return ErrPermission
	}
	_, ok := s.provider.(desktop.DisplayModeManager)
	if !ok {
		return desktop.ErrUnsupportedDisplayMode
	}
	if err := s.releaseLocked(ctx); err != nil {
		return err
	}
	return s.e.SetDisplayMode(ctx, id, modeID)
}

// VirtualOutputs enumerates platform-classified existing virtual targets.
func (s *Session) VirtualOutputs(ctx context.Context) ([]desktop.VirtualOutput, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, engine.ErrClosed
	}
	m, ok := s.provider.(desktop.VirtualOutputManager)
	if !ok {
		return nil, desktop.ErrUnsupportedDisplayMode
	}
	return m.VirtualOutputs(ctx)
}

// SetVirtualOutputEnabled changes an existing target, not the driver's
// installed monitor count. Switch away before disabling the selected capture.
func (s *Session) SetVirtualOutputEnabled(ctx context.Context, id string, enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return engine.ErrClosed
	}
	if !s.opt.manageVirtual {
		return ErrPermission
	}
	m, ok := s.provider.(desktop.VirtualOutputManager)
	if !ok {
		return desktop.ErrUnsupportedDisplayMode
	}
	targets, e := m.VirtualOutputs(ctx)
	if e != nil {
		return e
	}
	for _, v := range targets {
		if id == "" || v.ID != id {
			continue
		}
		if v.Enabled == enabled {
			return nil
		}
		current := s.e.CurrentSpec().DisplayID
		if !enabled && (current == "" || v.CaptureDisplayID == "" || v.CaptureDisplayID == current) {
			return fmt.Errorf("go-desktop: switch to a different display before disabling this target")
		}
		if e = s.releaseLocked(ctx); e != nil {
			return e
		}
		return m.SetVirtualOutputEnabled(ctx, id, enabled)
	}
	return desktop.ErrDisplayModeUnavailable
}

func (s *Session) Resize(ctx context.Context, width, height int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return engine.ErrClosed
	}
	if !s.opt.resize {
		return ErrPermission
	}
	r, ok := s.view.(desktop.Resizer)
	if !ok {
		return desktop.ErrUnsupportedDisplayMode
	}
	if width <= 0 || height <= 0 || width > 65535 || height > 65535 || int64(width)*int64(height) > frame.DefaultMaxPixels {
		return errors.New("go-desktop: invalid display size")
	}
	return r.Resize(ctx, image.Pt(width, height))
}
func (s *Session) Clipboard(ctx context.Context) (desktop.ClipboardContent, error) {
	if !s.opt.clipboard {
		return desktop.ClipboardContent{}, ErrPermission
	}
	c, ok := s.view.(desktop.ClipboardSource)
	if !ok {
		return desktop.ClipboardContent{}, desktop.ErrUnsupportedClipboard
	}
	v, _, err := c.ClipboardSnapshot(ctx)
	return v.Content, err
}
func (s *Session) SetClipboard(ctx context.Context, c desktop.ClipboardContent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return engine.ErrClosed
	}
	if !s.opt.clipboard {
		return ErrPermission
	}
	v, ok := s.view.(desktop.ClipboardSink)
	if !ok {
		return desktop.ErrUnsupportedClipboard
	}
	return v.SetClipboard(ctx, c)
}
func (s *Session) Cursor(ctx context.Context) (desktop.Cursor, error) {
	if !s.opt.cursor {
		return desktop.Cursor{}, ErrPermission
	}
	v, ok := s.view.(desktop.CursorSource)
	if !ok {
		return desktop.Cursor{}, desktop.ErrCursorUnavailable
	}
	c, _, err := v.CursorSnapshot(ctx)
	return c, err
}

var ErrPermission = errcode.New("permission-denied", "go-desktop: operation requires explicit session opt-in")
var ErrInvalidInput = errcode.New("invalid-argument", "go-desktop: invalid input")

func (s *Session) releaseLocked(ctx context.Context) error {
	if r, ok := s.view.(desktop.InputResetter); ok {
		return r.ResetInput(ctx)
	}
	return nil
}
func (s *Session) ReleaseControl(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return engine.ErrClosed
	}
	return s.releaseLocked(ctx)
}
func (s *Session) inputLocked(ctx context.Context, run func() error) error {
	if s.closed {
		return engine.ErrClosed
	}
	if !s.opt.input {
		return ErrPermission
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := run(); err != nil {
		// A partially failed chord/drag must not leave synthesized buttons held.
		c, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
		defer cancel()
		return errors.Join(err, s.releaseLocked(c))
	}
	return nil
}
func (s *Session) Backend() string { return s.e.Backend() }
func (s *Session) String() string  { return fmt.Sprintf("go-desktop %s", s.Backend()) }
