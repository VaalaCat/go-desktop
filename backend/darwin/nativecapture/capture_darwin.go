//go:build darwin && !ios

// Package nativecapture owns direct ScreenCaptureKit capture callback delivery.
// CPU-only mode copies and unlocks each native sample inside the callback;
// native mode instead publishes retained IOSurface leases for GPU consumers.
package nativecapture

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math"
	"runtime"
	"strconv"
	"sync"
	"time"
	"unsafe"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	cpustore "github.com/VaalaCat/go-desktop/internal/framestore"
	"github.com/ebitengine/purego"
	pobjc "github.com/ebitengine/purego/objc"
	"github.com/go-macos/objc"
	sc "github.com/go-macos/screencapture"
)

type Options struct {
	FPS            float64
	MaxPixels      int
	StartupTimeout time.Duration
	ShowsCursor    bool
	// TrustNativeDirtyRects is explicit opt-in for validated ScreenCaptureKit
	// damage, including lazy CPU repair from retained native surfaces.
	// Missing, invalid, scaled or dense metadata triggers full readback.
	TrustNativeDirtyRects bool
}
type Provider struct{ o Options }

func NewProvider(o Options) *Provider {
	if o.FPS == 0 {
		o.FPS = 30
	}
	if o.MaxPixels <= 0 {
		o.MaxPixels = frame.DefaultMaxPixels
	}
	if o.StartupTimeout <= 0 {
		o.StartupTimeout = 12 * time.Second
	}
	return &Provider{o: o}
}
func (p *Provider) Capabilities(ctx context.Context) (desktop.Capabilities, error) {
	if e := ctx.Err(); e != nil {
		return desktop.Capabilities{}, e
	}
	return desktop.Capabilities{Capture: sc.Available() && sc.Authorized()}, nil
}
func (p *Provider) ListDisplays(ctx context.Context) ([]desktop.Display, error) {
	ds, e := sc.Displays(ctx)
	if e != nil {
		return nil, e
	}
	out := make([]desktop.Display, 0, len(ds))
	for _, d := range ds {
		w, h := d.PixelWidth, d.PixelHeight
		if w <= 0 || h <= 0 {
			w, h = d.Width, d.Height
		}
		out = append(out, desktop.Display{ID: strconv.FormatUint(uint64(d.ID), 10), Name: fmt.Sprintf("Display %d", d.ID), Bounds: image.Rect(int(d.Frame.X), int(d.Frame.Y), int(d.Frame.X+d.Frame.W), int(d.Frame.Y+d.Frame.H)), PixelSize: image.Pt(w, h)})
	}
	return out, nil
}
func (p *Provider) Open(ctx context.Context, spec desktop.Spec) (desktop.Desktop, error) {
	if !spec.Target.Empty() {
		return nil, desktop.ErrUnsupportedTarget
	}
	if spec.Virtual || spec.Size != (image.Point{}) {
		return nil, fmt.Errorf("nativecapture: select existing display; virtual creation/resize not supported")
	}
	if !sc.Authorized() {
		return nil, fmt.Errorf("nativecapture: grant Screen Recording: %w", desktop.ErrPermissionRequired)
	}
	if p.o.FPS < 1 || p.o.FPS > 120 || math.IsNaN(p.o.FPS) {
		return nil, fmt.Errorf("nativecapture: invalid FPS")
	}
	ctx, cancel := context.WithTimeout(ctx, p.o.StartupTimeout)
	defer cancel()
	ds, e := sc.Displays(ctx)
	if e != nil {
		return nil, e
	}
	for _, d := range ds {
		if spec.DisplayID == "" && d.Main || spec.DisplayID == strconv.FormatUint(uint64(d.ID), 10) {
			size := image.Pt(d.PixelWidth, d.PixelHeight)
			if size.X <= 0 || size.Y <= 0 {
				size = image.Pt(d.Width, d.Height)
			}
			if int64(size.X)*int64(size.Y) > int64(p.o.MaxPixels) {
				return nil, fmt.Errorf("nativecapture: capture too large")
			}
			return open(ctx, d.ID, size, p.o, false)
		}
	}
	return nil, fmt.Errorf("nativecapture: selected display not found")
}

// CPUStream is the direct callback capture path used by the ordinary desktop
// provider; it owns CPU pixels only, never a borrowed OS pixel buffer.
type CPUStream interface {
	desktop.Desktop
	desktop.PixelSource
	desktop.CaptureStatsSource
	desktop.CaptureCallbackStatsSource
	Backend() string
}

// OpenCPU captures a display that the caller has already selected (including
// an existing virtual display). Startup context bounds discovery and the
// initial snapshot only; the returned stream lives until Close.
func OpenCPU(ctx context.Context, display uint32, size image.Point, o Options) (CPUStream, error) {
	o = NewProvider(o).o
	if !sc.Authorized() {
		return nil, fmt.Errorf("nativecapture: grant Screen Recording: %w", desktop.ErrPermissionRequired)
	}
	ctx, cancel := context.WithTimeout(ctx, o.StartupTimeout)
	defer cancel()
	c, e := open(ctx, display, size, o, true)
	if e != nil {
		return nil, e
	}
	return c.(CPUStream), nil
}

type nativeAPI struct {
	imageBuffer              func(uintptr) uintptr
	valid                    func(uintptr) bool
	retain                   func(uintptr) uintptr
	release                  func(uintptr)
	width, height, iosurface func(uintptr) uintptr
	format                   func(uintptr) uint32
	lock, unlock             func(uintptr, uint64) int32
	base                     func(uintptr) unsafe.Pointer
	stride                   func(uintptr) uintptr
	queue                    func(string, uintptr) uintptr
	queueRelease             func(uintptr)
}

var apiState struct {
	once sync.Once
	a    nativeAPI
	err  error
}

func api() (*nativeAPI, error) {
	apiState.once.Do(func() { apiState.err = load(&apiState.a) })
	return &apiState.a, apiState.err
}
func load(a *nativeAPI) (err error) {
	defer func() {
		if e := recover(); e != nil {
			err = fmt.Errorf("nativecapture: load native APIs: %v", e)
		}
	}()
	const root = "/System/Library/Frameworks/"
	if e := objc.Load(objc.Foundation, root+"ScreenCaptureKit.framework/ScreenCaptureKit", root+"CoreMedia.framework/CoreMedia", root+"CoreVideo.framework/CoreVideo"); e != nil {
		return e
	}
	var handles []uintptr
	defer func() {
		if err != nil {
			for _, h := range handles {
				_ = purego.Dlclose(h)
			}
		}
	}()
	open := func(path string) (uintptr, error) {
		h, e := purego.Dlopen(path, purego.RTLD_LAZY|purego.RTLD_LOCAL)
		if e == nil {
			handles = append(handles, h)
		}
		return h, e
	}
	cm, e := open(root + "CoreMedia.framework/CoreMedia")
	if e != nil {
		return e
	}
	cv, e := open(root + "CoreVideo.framework/CoreVideo")
	if e != nil {
		return e
	}
	sys, e := open(objc.LibSystem)
	if e != nil {
		return e
	}
	for _, b := range []struct {
		h    uintptr
		name string
		dst  any
	}{
		{cm, "CMSampleBufferGetImageBuffer", &a.imageBuffer}, {cm, "CMSampleBufferIsValid", &a.valid},
		{cv, "CVBufferRetain", &a.retain}, {cv, "CVBufferRelease", &a.release},
		{cv, "CVPixelBufferGetWidth", &a.width}, {cv, "CVPixelBufferGetHeight", &a.height},
		{cv, "CVPixelBufferGetIOSurface", &a.iosurface}, {cv, "CVPixelBufferGetPixelFormatType", &a.format},
		{cv, "CVPixelBufferLockBaseAddress", &a.lock}, {cv, "CVPixelBufferUnlockBaseAddress", &a.unlock},
		{cv, "CVPixelBufferGetBaseAddress", &a.base}, {cv, "CVPixelBufferGetBytesPerRow", &a.stride},
		{sys, "dispatch_queue_create", &a.queue}, {sys, "dispatch_release", &a.queueRelease},
	} {
		p, e := purego.Dlsym(b.h, b.name)
		if e != nil {
			return e
		}
		purego.RegisterFunc(b.dst, p)
	}
	return nil
}
func onThread(fn func()) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	objc.AutoreleasePool(fn)
}

// cocoaFailure keeps the public NSError domain and code, not just a
// localized message. This permits distinguishing an unexpected stream stop
// from an already-stopped completion during explicit Close.
type cocoaFailure struct {
	Op, Domain, Message string
	Code                int64
}

func (e *cocoaFailure) Error() string {
	return fmt.Sprintf("nativecapture: %s: %s (%s code=%d)", e.Op, e.Message, e.Domain, e.Code)
}
func cocoaErr(op string, e objc.ID) error {
	if e == 0 {
		return nil
	}
	f := &cocoaFailure{Op: op}
	onThread(func() {
		f.Message = objc.GoString(e.Send(objc.Sel("localizedDescription")))
		f.Domain = objc.GoString(e.Send(objc.Sel("domain")))
		f.Code = int64(objc.Send[int](e, objc.Sel("code")))
	})
	return f
}

type cocoaResult struct {
	obj objc.ID
	err error
}

// Ownership is transferred under the mutex; cancellation never strands a
// retained shareable object. The block itself releases its reference on
// completion, including when the caller has already canceled.
func shareable(ctx context.Context) (objc.ID, error) {
	var mu sync.Mutex
	var canceled bool
	ch := make(chan cocoaResult, 1)
	b := objc.NewBlock(func(b objc.Block, content, nsErr objc.ID) {
		defer b.Release()
		mu.Lock()
		defer mu.Unlock()
		if canceled {
			return
		}
		if nsErr != 0 {
			ch <- cocoaResult{err: cocoaErr("shareable content", nsErr)}
			return
		}
		if content != 0 {
			content.Send(objc.Sel("retain"))
		}
		ch <- cocoaResult{obj: content}
	})
	onThread(func() {
		objc.ClassID("SCShareableContent").Send(objc.Sel("getShareableContentWithCompletionHandler:"), b)
	})
	select {
	case r := <-ch:
		if r.err == nil && r.obj == 0 {
			r.err = errors.New("nativecapture: empty shareable content")
		}
		return r.obj, r.err
	case <-ctx.Done():
		mu.Lock()
		canceled = true
		select {
		case r := <-ch:
			if r.obj != 0 {
				r.obj.Send(objc.Sel("release"))
			}
		default:
		}
		mu.Unlock()
		return 0, ctx.Err()
	}
}
func streamCommand(ctx context.Context, s objc.ID, selector string) error {
	ch := make(chan error, 1)
	b := objc.NewBlock(func(b objc.Block, e objc.ID) { defer b.Release(); ch <- cocoaErr(selector, e) })
	onThread(func() { s.Send(objc.Sel(selector), b) })
	select {
	case e := <-ch:
		return e
	case <-ctx.Done():
		return ctx.Err()
	}
}

type capture struct {
	a                        *nativeAPI
	size                     image.Point
	store                    frame.SurfaceStore
	cpu                      *cpustore.Store
	trustDirty               bool
	dirtyGeometry            bool
	dirty                    dirtyBaseline
	mu                       sync.Mutex
	closed                   bool
	err                      error
	seq                      uint64
	lastObserved             uint64
	stats                    desktop.CaptureStats
	callbackStats            desktop.CaptureCallbackStats
	activeCallbacks          sync.WaitGroup
	snapshotMu               sync.Mutex
	last                     frame.PixelFrame
	lazyStore                *cpustore.Store
	lazyBaseline             dirtyBaseline
	once                     sync.Once
	closeErr                 error
	out, stream, filter, cfg objc.ID
	queue                    uintptr
}

var outClass struct {
	once  sync.Once
	class objc.Class
	err   error
}
var outputs struct {
	sync.RWMutex
	m map[objc.ID]*capture
}

func find(out objc.ID) *capture { outputs.RLock(); defer outputs.RUnlock(); return outputs.m[out] }

// Register in-flight Go callback before Close marks the stream closed.
// Close waits only for callbacks already admitted under this mutex, so native
// state is not destroyed while a CPU copy or retained publish is in flight.
func (c *capture) enterCallback() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return false
	}
	c.activeCallbacks.Add(1)
	return true
}

// Resolve NSObject's real method encoding instead of assuming BOOL/@
// layouts are identical on x86_64 and arm64.
func inheritedMethodEncoding(cls objc.Class, selector objc.SEL) (string, error) {
	h, e := purego.Dlopen("/usr/lib/libobjc.A.dylib", purego.RTLD_LAZY|purego.RTLD_LOCAL)
	if e != nil {
		return "", e
	}
	defer purego.Dlclose(h)
	get, e := purego.Dlsym(h, "class_getInstanceMethod")
	if e != nil {
		return "", e
	}
	getTypes, e := purego.Dlsym(h, "method_getTypeEncoding")
	if e != nil {
		return "", e
	}
	var method func(objc.Class, objc.SEL) uintptr
	var types func(uintptr) string
	purego.RegisterFunc(&method, get)
	purego.RegisterFunc(&types, getTypes)
	m := method(cls, selector)
	if m == 0 {
		return "", errors.New("nativecapture: NSObject method not found")
	}
	enc := types(m)
	if enc == "" {
		return "", errors.New("nativecapture: NSObject method encoding missing")
	}
	return enc, nil
}

func acceptsCaptureProtocol(raw uintptr, metadataMissing bool) bool {
	if raw == 0 {
		return metadataMissing
	}
	// Only called with an actual Protocol* provided by the Objective-C
	// runtime, never a user- or wire-provided pointer.
	proto := (*objc.Protocol)(unsafe.Pointer(raw))
	switch proto.Name() {
	case "SCStreamOutput", "SCStreamDelegate", "NSObject":
		return true
	}
	return false
}

func outputClass() (objc.Class, error) {
	outClass.once.Do(func() {
		outputs.m = make(map[objc.ID]*capture)
		// ScreenCaptureKit 26 may omit public protocol metadata (the pinned
		// screencapture adapter documents the same observation). Register formal
		// conformance whenever available; the compatibility callback below
		// responds only to the two SC protocols, NSObject, and missing metadata.
		protocols := []*objc.Protocol{}
		metadataMissing := false
		for _, name := range []string{"SCStreamOutput", "SCStreamDelegate"} {
			if p := objc.GetProtocol(name); p != nil {
				protocols = append(protocols, p)
			} else {
				metadataMissing = true
			}
		}
		outClass.class, outClass.err = objc.RegisterClassWithProtocols("GoDesktopNativeSurfaceOutput", objc.GetClass("NSObject"), protocols, []objc.MethodDef{
			{Cmd: objc.Sel("stream:didOutputSampleBuffer:ofType:"), Fn: func(self objc.ID, _ objc.SEL, _ objc.ID, sample uintptr, kind int) {
				if c := find(self); c != nil && c.enterCallback() {
					defer c.activeCallbacks.Done()
					c.mu.Lock()
					c.callbackStats.Callbacks++
					c.callbackStats.LastCallback = time.Now()
					if kind != 0 {
						c.callbackStats.NonScreen++
					}
					c.mu.Unlock()
					if kind == 0 {
						c.deliver(sample)
					}
				}
			}},
			{Cmd: objc.Sel("stream:didStopWithError:"), Fn: func(self objc.ID, _ objc.SEL, _ objc.ID, e objc.ID) {
				if c := find(self); c != nil && c.enterCallback() {
					defer c.activeCallbacks.Done()
					err := cocoaErr("capture stopped", e)
					c.mu.Lock()
					c.callbackStats.StopCallbacks++
					c.callbackStats.LastStopCallback = time.Now()
					var native *cocoaFailure
					if errors.As(err, &native) {
						c.callbackStats.StopDomain = native.Domain
						c.callbackStats.StopCode = native.Code
						c.callbackStats.StopMessage = native.Message
					}
					closing := c.closed
					if closing {
						c.callbackStats.StopWhileClosing++
					}
					c.mu.Unlock()
					if !closing {
						if err == nil {
							err = frame.ErrSurfaceUnavailable
						}
						c.fail(err)
					}
				}
			}},
		})
		if outClass.err != nil {
			return
		}
		// Protocol* is pointer-sized, but the Go alias objc.Protocol is a
		// zero-length array. MethodDef reflection cannot encode it.
		// Add the method through the public runtime API with NSObject's
		// exact inherited type encoding (including platform BOOL). The IMP
		// receives Protocol* as uintptr, matching the actual calling ABI.
		selector := objc.Sel("conformsToProtocol:")
		encoding, e := inheritedMethodEncoding(objc.GetClass("NSObject"), selector)
		if e != nil {
			outClass.err = e
			return
		}
		imp := pobjc.NewIMP(func(_ objc.ID, _ objc.SEL, raw uintptr) bool {
			return acceptsCaptureProtocol(raw, metadataMissing)
		})
		if !outClass.class.AddMethod(selector, imp, encoding) {
			outClass.err = fmt.Errorf("nativecapture: failed to install conformsToProtocol: with inherited encoding %q", encoding)
		}
	})
	return outClass.class, outClass.err
}

type capTime struct {
	Value     int64
	Timescale int32
	Flags     uint32
	Epoch     int64
}

func open(ctx context.Context, display uint32, size image.Point, o Options, cpuOnly bool) (desktop.Desktop, error) {
	return openSelected(ctx, display, nil, size, o, cpuOnly)
}

// OpenWindow uses ScreenCaptureKit's desktop-independent SCWindow filter.
// No monitor capture or display cropping is permitted on this path. The
// caller owns the selected window's lifetime/pid identity and supplies the
// desired output pixel dimensions.
func OpenWindow(ctx context.Context, window sc.Window, size image.Point, o Options, native bool) (CPUStream, error) {
	o = NewProvider(o).o
	if !sc.Authorized() {
		return nil, desktop.ErrPermissionRequired
	}
	if window.ID == 0 || window.PID <= 0 {
		return nil, desktop.ErrTargetUnavailable
	}
	// Window damage-coordinate metadata has not been independently verified.
	o.TrustNativeDirtyRects = false
	ctx, cancel := context.WithTimeout(ctx, o.StartupTimeout)
	defer cancel()
	d, e := openSelected(ctx, 0, &window, size, o, !native)
	if e != nil {
		return nil, e
	}
	return d.(CPUStream), nil
}

func openSelected(ctx context.Context, display uint32, window *sc.Window, size image.Point, o Options, cpuOnly bool) (result desktop.Desktop, err error) {
	if o.FPS < 1 || o.FPS > 120 || math.IsNaN(o.FPS) {
		return nil, errors.New("nativecapture: invalid FPS")
	}
	if int64(size.X)*int64(size.Y) > int64(o.MaxPixels) {
		return nil, errors.New("nativecapture: capture exceeds pixel limit")
	}
	if e := (frame.SurfaceDesc{Kind: frame.SurfaceCVPixelBuffer, Format: frame.SurfaceBGRA, Size: size}).Validate(); e != nil {
		return nil, e
	}
	a, e := api()
	if e != nil {
		return nil, e
	}
	content, e := shareable(ctx)
	if e != nil {
		return nil, e
	}
	defer content.Send(objc.Sel("release"))
	class, e := outputClass()
	if e != nil {
		return nil, fmt.Errorf("nativecapture: register Objective-C output class: %w", e)
	}
	c := &capture{a: a, size: size, trustDirty: o.TrustNativeDirtyRects}
	if cpuOnly {
		c.cpu = cpustore.NewStore(o.MaxPixels)
	} else if c.trustDirty {
		c.lazyStore = cpustore.NewStore(o.MaxPixels)
	}
	success := false
	stage := "setup"
	defer func() {
		if !success {
			_ = c.Close()
			callbacks := c.CaptureCallbackStats()
			capture := c.CaptureStats()
			if err != nil {
				err = fmt.Errorf("nativecapture %s: %w (callbacks=%d invalid=%d no_image=%d incompatible=%d accepted_frames=%d last_callback=%v)", stage, err, callbacks.Callbacks, callbacks.InvalidSample, callbacks.NoImage, callbacks.IncompatibleSurface, capture.Frames, callbacks.LastCallback)
			}
		}
	}()
	var setupErr error
	onThread(func() {
		var chosen objc.ID
		if window != nil {
			ws := content.Send(objc.Sel("windows"))
			for i, n := 0, int(ws.Send(objc.Sel("count"))); i < n; i++ {
				w := ws.Send(objc.Sel("objectAtIndex:"), i)
				if objc.Send[uint32](w, objc.Sel("windowID")) != window.ID {
					continue
				}
				app := w.Send(objc.Sel("owningApplication"))
				if app != 0 && objc.Send[int32](app, objc.Sel("processID")) == window.PID {
					chosen = w
					break
				}
			}
			if chosen == 0 {
				setupErr = desktop.ErrTargetUnavailable
				return
			}
			c.filter = objc.ClassID("SCContentFilter").Send(objc.Sel("alloc")).Send(objc.Sel("initWithDesktopIndependentWindow:"), chosen)
		} else {
			ds := content.Send(objc.Sel("displays"))
			for i, n := 0, int(ds.Send(objc.Sel("count"))); i < n; i++ {
				d := ds.Send(objc.Sel("objectAtIndex:"), i)
				if objc.Send[uint32](d, objc.Sel("displayID")) == display {
					chosen = d
					break
				}
			}
			if chosen == 0 {
				setupErr = errors.New("nativecapture: display disappeared")
				return
			}
			// Retina backing-pixel scaling may change dirty metadata geometry.
			if c.trustDirty {
				c.dirtyGeometry = objc.Send[int](chosen, objc.Sel("width")) == size.X && objc.Send[int](chosen, objc.Sel("height")) == size.Y
			}
			c.filter = objc.ClassID("SCContentFilter").Send(objc.Sel("alloc")).Send(objc.Sel("initWithDisplay:excludingWindows:"), chosen, objc.ClassID("NSArray").Send(objc.Sel("array")))
		}
		c.cfg = objc.ClassID("SCStreamConfiguration").Send(objc.Sel("alloc")).Send(objc.Sel("init"))
		c.out = objc.ID(class).Send(objc.Sel("alloc")).Send(objc.Sel("init"))
		c.queue = a.queue("com.vaalacat.go-desktop.nativecapture", 0)
		if c.filter == 0 || c.cfg == 0 || c.out == 0 || c.queue == 0 {
			setupErr = errors.New("nativecapture: failed to initialize stream")
			return
		}
		c.cfg.Send(objc.Sel("setWidth:"), uint64(size.X))
		c.cfg.Send(objc.Sel("setHeight:"), uint64(size.Y))
		c.cfg.Send(objc.Sel("setPixelFormat:"), uint32(0x42475241))
		c.cfg.Send(objc.Sel("setShowsCursor:"), o.ShowsCursor)
		if window != nil && objc.Send[bool](c.cfg, objc.Sel("respondsToSelector:"), objc.Sel("setIgnoreShadowsSingleWindow:")) {
			c.cfg.Send(objc.Sel("setIgnoreShadowsSingleWindow:"), true)
		}
		c.cfg.Send(objc.Sel("setQueueDepth:"), 5)
		c.cfg.Send(objc.Sel("setMinimumFrameInterval:"), capTime{Value: int64(math.Round(1000000 / o.FPS)), Timescale: 1000000, Flags: 1})
		outputs.Lock()
		outputs.m[c.out] = c
		outputs.Unlock()
		c.stream = objc.ClassID("SCStream").Send(objc.Sel("alloc")).Send(objc.Sel("initWithFilter:configuration:delegate:"), c.filter, c.cfg, c.out)
		if c.stream == 0 {
			setupErr = errors.New("nativecapture: stream creation failed")
			return
		}
		var e objc.ID
		if !objc.Send[bool](c.stream, objc.Sel("addStreamOutput:type:sampleHandlerQueue:error:"), c.out, 0, c.queue, &e) {
			setupErr = cocoaErr("add output", e)
			if setupErr == nil {
				setupErr = errors.New("nativecapture: add stream output failed")
			}
		}
	})
	if setupErr != nil {
		return nil, setupErr
	}
	stage = "start_capture"
	if e = streamCommand(ctx, c.stream, "startCaptureWithCompletionHandler:"); e != nil {
		return nil, e
	}
	stage = "first_native_frame"
	if cpuOnly {
		if _, _, e = c.PixelSnapshot(ctx); e != nil {
			return nil, e
		}
	} else {
		for {
			f, ch, e := c.SnapshotSurface(ctx)
			if e == nil {
				f.Close()
				break
			}
			if ch == nil {
				return nil, e
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-ch:
			}
		}
	}
	success = true
	return c, nil
}

// Alive reports whether the selected native stream is still active. A stop
// callback marks the original window terminal; callers must reauthorize a new
// target rather than reopening the same numeric handle automatically.
func (c *capture) Alive() bool { c.mu.Lock(); defer c.mu.Unlock(); return !c.closed && c.err == nil }

func (c *capture) fail(e error) {
	c.mu.Lock()
	if c.err == nil {
		c.err = e
	}
	c.mu.Unlock()
	if c.cpu != nil {
		c.cpu.Fail(e)
	} else {
		_ = c.store.Close()
	}
}
func (c *capture) deliver(sample uintptr) {
	c.mu.Lock()
	closed := c.closed || c.err != nil
	c.mu.Unlock()
	if closed {
		return
	}
	a := c.a
	if sample == 0 || !a.valid(sample) {
		if c.trustDirty {
			c.dirty.lost()
		}
		c.mu.Lock()
		c.callbackStats.InvalidSample++
		c.mu.Unlock()
		return
	}
	pb := a.imageBuffer(sample)
	if pb == 0 {
		if c.trustDirty {
			c.dirty.lost()
		}
		c.mu.Lock()
		c.stats.Idle++
		c.callbackStats.NoImage++
		c.mu.Unlock()
		return
	}
	if a.format(pb) != 0x42475241 || image.Pt(int(a.width(pb)), int(a.height(pb))) != c.size {
		c.mu.Lock()
		c.callbackStats.IncompatibleSurface++
		c.mu.Unlock()
		c.fail(fmt.Errorf("%w: incompatible ScreenCaptureKit IOSurface", frame.ErrSurfaceUnavailable))
		return
	}
	if c.cpu != nil {
		c.deliverCPU(sample, pb)
		return
	}
	s := a.iosurface(pb)
	if s == 0 {
		c.mu.Lock()
		c.callbackStats.IncompatibleSurface++
		c.mu.Unlock()
		c.fail(fmt.Errorf("%w: ScreenCaptureKit pixel buffer has no IOSurface", frame.ErrSurfaceUnavailable))
		return
	}
	a.retain(pb)
	lease, e := frame.NewSurface(frame.SurfaceDesc{Kind: frame.SurfaceCVPixelBuffer, Format: frame.SurfaceBGRA, Size: c.size}, frame.CVPixelBufferHandle{PixelBuffer: pb, IOSurface: s}, nil, func() { a.release(pb) })
	if e != nil {
		a.release(pb)
		c.fail(e)
		return
	}
	defer lease.Close()
	// Capture the conservative transition while the sample attachments are
	// borrowed. No IOSurface mapping or CPU copy happens in this callback.
	var damage []image.Rectangle
	if c.trustDirty && c.dirtyGeometry {
		raw, ok := sampleDirtyRects(sample)
		rects, valid := planDirtyRects(c.size, raw)
		if ok && valid && !c.dirty.invalid {
			damage = rects
		}
		if ok && valid {
			c.dirty.invalid = false
		} else {
			c.dirty.lost()
		}
	}
	c.mu.Lock()
	if c.closed || c.err != nil {
		c.mu.Unlock()
		return
	}
	if c.seq > c.lastObserved {
		c.stats.Superseded++
	}
	c.seq++
	c.stats.Frames++
	c.stats.Last = time.Now()
	f := frame.SurfaceFrame{Surface: lease, Sequence: c.seq, Time: c.stats.Last}
	if c.seq > 1 && damage != nil {
		f.DamageBase = c.seq - 1
		f.Damage = damage
	}
	c.mu.Unlock()
	if e := c.store.Publish(f); e != nil && c.trustDirty {
		c.dirty.lost()
	}
}

// copyCPUSample holds the native read lock only during the row copy. The
// returned allocation is SDK-owned, including when the stream closes before
// publication. Neither the original pixel buffer nor the mapped pointer may
// escape the callback.
func (c *capture) copyCPUSample(pb uintptr) ([]byte, error) {
	return copyMappedBGRA(c.size, func() (mappedBGRA, error) { return c.mapCPUSample(pb) })
}

func (c *capture) mapCPUSample(pb uintptr) (mappedBGRA, error) {
	if c.a.lock(pb, 1) != 0 {
		c.mu.Lock()
		c.callbackStats.CPUMapErrors++
		c.mu.Unlock()
		return mappedBGRA{}, errors.New("nativecapture: CPU map failed")
	}
	c.mu.Lock()
	c.callbackStats.CPUMaps++
	c.mu.Unlock()
	m := mappedBGRA{release: func() error {
		st := c.a.unlock(pb, 1)
		c.mu.Lock()
		defer c.mu.Unlock()
		if st != 0 {
			c.callbackStats.CPUUnmapErrors++
			return fmt.Errorf("nativecapture: CPU unlock failed CVReturn=%d", st)
		}
		c.callbackStats.CPUUnmaps++
		return nil
	}}
	base, stride := c.a.base(pb), int(c.a.stride(pb))
	w, h := c.size.X, c.size.Y
	if base == nil || stride < w*4 || stride > 1<<24 || h <= 0 || int64(stride)*int64(h) > 1<<30 {
		return m, errors.New("nativecapture: invalid mapped CPU layout")
	}
	m.bytes = unsafe.Slice((*byte)(base), stride*h)
	m.stride = stride
	return m, nil
}

func (c *capture) deliverCPU(sample, pb uintptr) {
	c.mu.Lock()
	closed := c.closed || c.err != nil
	c.mu.Unlock()
	if closed {
		return
	}
	at := time.Now()
	fallback, reconcile := false, false
	if c.trustDirty && !c.dirtyGeometry {
		fallback = true
	}
	if c.trustDirty && c.dirtyGeometry {
		if !c.dirty.needsFull(at) {
			raw, ok := sampleDirtyRects(sample)
			rects, valid := planDirtyRects(c.size, raw)
			if ok && valid {
				patches, e := copyMappedPatches(c.size, rects, func() (mappedBGRA, error) { return c.mapCPUSample(pb) })
				if e != nil {
					c.fail(e)
					return
				}
				if e = c.cpu.PublishPatches(patches, at); e != nil {
					c.cpuPublishFailed(e)
					return
				}
				c.dirty.partial()
				var bytes uint64
				for _, p := range patches {
					bytes += uint64(len(p.Pix))
				}
				c.mu.Lock()
				c.stats.Frames++
				c.stats.Last = at
				c.callbackStats.DirtyPatchFrames++
				c.callbackStats.DirtyPatchRects += uint64(len(patches))
				c.callbackStats.DirtyCopiedBytes += bytes
				c.mu.Unlock()
				return
			}
			fallback = true
		} else if !c.dirty.lastFull.IsZero() {
			if c.dirty.invalid {
				fallback = true
			} else {
				reconcile = true
			}
		}
	}
	pix, e := c.copyCPUSample(pb)
	if e != nil {
		c.fail(e)
		return
	}
	if e = c.cpu.PublishOwnedBGRA(pix, c.size.X, c.size.Y, at); e != nil {
		c.cpuPublishFailed(e)
		return
	}
	c.mu.Lock()
	c.stats.Frames++
	c.stats.Last = at
	if c.trustDirty {
		c.dirty.full(at)
		c.callbackStats.DirtyFullFrames++
		c.callbackStats.DirtyCopiedBytes += uint64(len(pix))
		if fallback {
			c.callbackStats.DirtyFallbackFrames++
			if !c.dirtyGeometry {
				c.callbackStats.DirtyGeometryFallbackFrames++
			}
		}
		if reconcile {
			c.callbackStats.DirtyReconcileFrames++
		}
	}
	c.mu.Unlock()
}
func (c *capture) cpuPublishFailed(e error) {
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if !closed {
		c.fail(e)
	}
}

func (c *capture) PixelSnapshot(ctx context.Context) (frame.PixelFrame, <-chan struct{}, error) {
	if c.cpu == nil {
		f, ch, e := c.Snapshot(ctx)
		if e != nil {
			return frame.PixelFrame{}, ch, e
		}
		return frame.AsPixelFrame(f), ch, nil
	}
	return c.cpu.PixelSnapshot(ctx)
}

func (c *capture) SnapshotSurface(ctx context.Context) (frame.SurfaceFrame, <-chan struct{}, error) {
	if c.cpu != nil {
		return frame.SurfaceFrame{}, nil, frame.ErrSurfaceUnavailable
	}
	c.mu.Lock()
	e := c.err
	closed := c.closed
	c.mu.Unlock()
	if e != nil {
		return frame.SurfaceFrame{}, nil, e
	}
	if closed {
		return frame.SurfaceFrame{}, nil, frame.ErrSurfaceUnavailable
	}
	f, ch, e := c.store.SnapshotSurface(ctx)
	if e == nil {
		c.mu.Lock()
		if f.Sequence > c.lastObserved {
			c.lastObserved = f.Sequence
		}
		c.mu.Unlock()
	}
	return f, ch, e
}

// Snapshot maps only as an explicit CPU consumer request, then returns an
// immutable copy. The native path never calls this function.
func (c *capture) Snapshot(ctx context.Context) (frame.Frame, <-chan struct{}, error) {
	if c.cpu != nil {
		f, ch, e := c.PixelSnapshot(ctx)
		if e != nil {
			return frame.Frame{}, ch, e
		}
		return f.Materialize(), ch, nil
	}
	p, s, ch, err := c.VisualSnapshot(ctx)
	defer s.Close()
	if err != nil {
		return frame.Frame{}, ch, err
	}
	return p.Materialize(), ch, nil
}
func (c *capture) VisualSnapshot(ctx context.Context) (frame.PixelFrame, frame.SurfaceFrame, <-chan struct{}, error) {
	if c.cpu != nil {
		p, ch, err := c.cpu.PixelSnapshot(ctx)
		return p, frame.SurfaceFrame{}, ch, err
	}
	c.snapshotMu.Lock()
	defer c.snapshotMu.Unlock()
	f, ch, e := c.SnapshotSurface(ctx)
	if e != nil {
		return frame.PixelFrame{}, frame.SurfaceFrame{}, ch, e
	}
	if c.last.Buffer != nil && c.last.Sequence == f.Sequence {
		return c.last, f, ch, nil
	}
	if c.lazyStore != nil {
		p, err := c.readSurfacePixels(ctx, f)
		if err != nil {
			f.Close()
			return frame.PixelFrame{}, frame.SurfaceFrame{}, ch, err
		}
		return p, f, ch, nil
	}
	var pix []byte
	e = f.Surface.Use(ctx, func(desc frame.SurfaceDesc, h any) error {
		pb, ok := h.(frame.CVPixelBufferHandle)
		if !ok || desc.Size != c.size || desc.Format != frame.SurfaceBGRA {
			return frame.ErrSurfaceUnavailable
		}
		var err error
		pix, err = c.copyCPUSample(pb.PixelBuffer)
		return err
	})
	if e != nil {
		f.Close()
		return frame.PixelFrame{}, frame.SurfaceFrame{}, ch, e
	}
	b := &frame.Buffer{Pix: pix, Stride: c.size.X * 4, Width: c.size.X, Height: c.size.Y}
	if err := b.Validate(0); err != nil {
		f.Close()
		return frame.PixelFrame{}, frame.SurfaceFrame{}, ch, err
	}
	c.last = frame.AsPixelFrame(frame.Frame{Buffer: b, Sequence: f.Sequence, Time: f.Time})
	return c.last, f, ch, nil
}

// readSurfacePixels is serialized by snapshotMu. It retains a row-view
// exact CPU baseline with the same raw sequence as the selected IOSurface.
// Unknown, skipped-untracked, invalid or dense deltas trigger full mapping.
func (c *capture) readSurfacePixels(ctx context.Context, f frame.SurfaceFrame) (frame.PixelFrame, error) {
	plan := planSurfaceReadback(c.size, c.last.Sequence, f, c.lazyBaseline, time.Now())
	if c.last.Buffer == nil || !c.dirtyGeometry {
		plan = surfaceReadbackPlan{full: true, fallback: c.last.Buffer != nil && !c.dirtyGeometry}
	}
	var bytesCopied uint64
	err := f.Surface.Use(ctx, func(desc frame.SurfaceDesc, h any) error {
		pb, ok := h.(frame.CVPixelBufferHandle)
		if !ok || desc.Size != c.size || desc.Format != frame.SurfaceBGRA {
			return frame.ErrSurfaceUnavailable
		}
		if plan.full {
			pix, e := c.copyCPUSample(pb.PixelBuffer)
			if e != nil {
				return e
			}
			bytesCopied = uint64(len(pix))
			return c.lazyStore.PublishOwnedBGRA(pix, c.size.X, c.size.Y, f.Time)
		}
		patches, e := copyMappedPatches(c.size, plan.rects, func() (mappedBGRA, error) { return c.mapCPUSample(pb.PixelBuffer) })
		if e != nil {
			return e
		}
		for _, p := range patches {
			bytesCopied += uint64(len(p.Pix))
		}
		return c.lazyStore.PublishPatches(patches, f.Time)
	})
	if err != nil {
		c.lazyBaseline.lost()
		return frame.PixelFrame{}, err
	}
	p, _, err := c.lazyStore.PixelSnapshot(ctx)
	if err != nil {
		c.last = frame.PixelFrame{}
		c.lazyBaseline.lost()
		return frame.PixelFrame{}, err
	}
	p.Sequence, p.Time = f.Sequence, f.Time
	p.DamageBase, p.Damage, p.DamageTrail = 0, nil, nil
	if plan.full {
		c.lazyBaseline.full(time.Now())
	} else {
		p.DamageBase, p.Damage = c.last.Sequence, append([]image.Rectangle{}, plan.rects...)
		p.DamageTrail = frame.ExtendDamageTrail(c.last.DamageTrail, p.DamageBase, p.Sequence, p.Damage)
		c.lazyBaseline.partial()
	}
	c.last = p
	c.mu.Lock()
	c.callbackStats.DirtyCopiedBytes += bytesCopied
	if plan.full {
		c.callbackStats.DirtyFullFrames++
		if plan.fallback {
			c.callbackStats.DirtyFallbackFrames++
			if !c.dirtyGeometry {
				c.callbackStats.DirtyGeometryFallbackFrames++
			}
		}
		if plan.reconcile {
			c.callbackStats.DirtyReconcileFrames++
		}
	} else {
		c.callbackStats.DirtyPatchFrames++
		c.callbackStats.DirtyPatchRects += uint64(len(plan.rects))
	}
	c.mu.Unlock()
	return p, nil
}

func (c *capture) Close() error {
	c.once.Do(func() {
		c.mu.Lock()
		c.closed = true
		c.mu.Unlock()
		if c.cpu != nil {
			_ = c.cpu.Close()
		} else {
			_ = c.store.Close()
			if c.lazyStore != nil {
				_ = c.lazyStore.Close()
			}
		}
		outputs.Lock()
		delete(outputs.m, c.out)
		outputs.Unlock()
		if c.stream != 0 {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			c.closeErr = streamCommand(ctx, c.stream, "stopCaptureWithCompletionHandler:")
			cancel()
			c.mu.Lock()
			c.callbackStats.CloseCompletionAt = time.Now()
			var native *cocoaFailure
			if errors.As(c.closeErr, &native) {
				c.callbackStats.CloseCompletionDomain = native.Domain
				c.callbackStats.CloseCompletionCode = native.Code
				c.callbackStats.CloseCompletionMessage = native.Message
				// ScreenCaptureKit -3808 = attempted stop of an already
				// stopped/nonexistent stream (pinned SCK wrapper documents it).
				c.callbackStats.CloseAlreadyStopped = native.Code == -3808
				// Explicit stop of an already-stopped stream is an idempotent
				// close after resources and admitted callbacks are drained.
				if c.callbackStats.CloseAlreadyStopped {
					c.closeErr = nil
				}
			} else if c.closeErr != nil {
				c.callbackStats.CloseCompletionMessage = c.closeErr.Error()
			}
			c.mu.Unlock()
		}
		// Do not release native objects until callback work that had already
		// entered the Go side has completed. A wedged callback blocks a new
		// attempt (Close returns an error), and deferred cleanup holds the
		// objects instead of risking use-after-free.
		drained := make(chan struct{})
		go func() { c.activeCallbacks.Wait(); close(drained) }()
		releaseNative := func() {
			onThread(func() {
				for _, obj := range []objc.ID{c.stream, c.filter, c.cfg, c.out} {
					if obj != 0 {
						obj.Send(objc.Sel("release"))
					}
				}
				if c.queue != 0 {
					c.a.queueRelease(c.queue)
				}
			})
		}
		select {
		case <-drained:
			releaseNative()
		case <-time.After(3 * time.Second):
			c.closeErr = errors.Join(c.closeErr, errors.New("nativecapture: callback drain timeout; native release deferred"))
			go func() { <-drained; releaseNative() }()
		}
	})
	return c.closeErr
}

func (c *capture) Backend() string {
	if c.cpu != nil {
		if c.trustDirty {
			if !c.dirtyGeometry {
				return "ScreenCaptureKit (trusted dirty requested, scaled geometry full fallback, queue=5)"
			}
			return "ScreenCaptureKit (trusted dirty rect CPU candidate, full reconciliation, queue=5)"
		}
		return "ScreenCaptureKit (callback CPU copy/unlock, queue=5)"
	}
	if c.trustDirty && c.dirtyGeometry {
		return "ScreenCaptureKit (retained IOSurface, lazy dirty CPU repair, queue=5)"
	}
	return "ScreenCaptureKit (retained IOSurface, queue=5)"
}
func (c *capture) CaptureStats() desktop.CaptureStats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stats
}

func (c *capture) CaptureCallbackStats() desktop.CaptureCallbackStats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.callbackStats
}

var _ desktop.CaptureCallbackStatsSource = (*capture)(nil)
var _ desktop.CaptureStatsSource = (*capture)(nil)
var _ desktop.Provider = (*Provider)(nil)
var _ desktop.Desktop = (*capture)(nil)
var _ CPUStream = (*capture)(nil)
var _ frame.SurfaceSource = (*capture)(nil)

// The retained ScreenCaptureKit surface mailbox is one raw sequence authority
// in native capture mode. CPUFromSurface is a separate CPU-only provider and
// does not advertise cross-mode identity.
func (c *capture) SnapshotModesCoherent() bool { return c.cpu == nil }
func (c *capture) SnapshotFrame(ctx context.Context, mode frame.SnapshotMode) (frame.Snapshot, <-chan struct{}, error) {
	return desktop.ReadLegacySnapshot(ctx, c, mode)
}
