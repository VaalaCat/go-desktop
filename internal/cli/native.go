package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image"
	"math"
	"os"
	"runtime/pprof"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/desktop/engine"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/cliconfig"
	"github.com/VaalaCat/go-desktop/internal/nativebackend"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
	"github.com/VaalaCat/go-desktop/protocol/session"
)

// ErrSessionInterrupted marks a native stdio failure after capture startup.
var ErrSessionInterrupted = errors.New("desktop session interrupted")

type nativeOptions struct {
	fps                                            float64
	optionalRights                                 bool
	portalRestorePath                              string
	input, virtual, managedVirtual                 bool
	clipboard, temporaryTextKeymap                 bool
	resize, nativeSurfaces, cpuCapture             bool
	manageVirtual                                  bool
	dmabufNode                                     string
	independentCursor, trustDamage, coalesceDamage bool
	backend, displayID                             string
	requireDXGI, showCursor                        bool
	name                                           string
	serial                                         uint32
}

// prepareNativeProvider removes unsupported optional settings before the
// capture provider is opened. Input authorization is never dropped here.
func prepareNativeProvider(ctx context.Context, o nativeOptions, makeProvider func(nativeOptions) desktop.Provider) (desktop.Provider, error) {
	requested := desktop.Capabilities{Clipboard: o.clipboard, Cursor: o.independentCursor, Resize: o.resize}
	return nativebackend.PrepareOptionalProvider(ctx, o.optionalRights, requested, func(c desktop.Capabilities) desktop.Provider {
		o.clipboard, o.independentCursor, o.resize = c.Clipboard, c.Cursor, c.Resize
		return makeProvider(o)
	})
}

func (c *command) listNative(ctx context.Context, args []string) error {
	fs := c.flags("displays")
	input := fs.Bool("allow-input", false, "probe Accessibility permission without injecting")
	clipboard := fs.Bool("allow-clipboard", false, "probe explicitly authorized clipboard capability")
	backend := fs.String("backend", "auto", "native provider (Linux: x11, wayland, portal; macOS: darwin, darwin-surface; auto default)")
	independentCursor := fs.Bool("independent-cursor", false, "opt-in separate native cursor metadata")
	trustDamage := fs.Bool("trust-damage", false, "X11 only: skip safety refresh when XDamage/XFixes available")
	dmabufNode := fs.String("dmabuf-render-node", "", "explicit Linux wlroots native capture render node")
	nativeSurfaces := fs.Bool("native-surfaces", false, "probe native surface capture")
	virtual := fs.Bool("private-virtual", false, "probe private virtual display API (does not create one)")
	listVirtual := fs.Bool("virtual-outputs", false, "list existing driver virtual targets without modifying topology")
	if e := cliconfig.Parse(fs, args); e != nil {
		return e
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	p, e := nativeProvider(ctx, nativeOptions{input: *input, clipboard: *clipboard, backend: *backend, independentCursor: *independentCursor, trustDamage: *trustDamage, virtual: *virtual, fps: 30, nativeSurfaces: *nativeSurfaces, dmabufNode: *dmabufNode})
	if e != nil {
		return e
	}
	caps, e := p.Capabilities(ctx)
	if e != nil {
		return e
	}
	if *listVirtual {
		m, ok := p.(desktop.VirtualOutputManager)
		if !ok {
			return desktop.ErrUnsupportedDisplayMode
		}
		v, e := m.VirtualOutputs(ctx)
		if e != nil {
			return e
		}
		return json.NewEncoder(c.stdout).Encode(v)
	}
	if !caps.Capture {
		_ = json.NewEncoder(c.stdout).Encode(map[string]any{"capabilities": caps})
		return fmt.Errorf("screen capture unavailable or permission not granted in this session")
	}
	displays, e := p.ListDisplays(ctx)
	if errors.Is(e, desktop.ErrDisplaySelectionRequired) {
		enc := json.NewEncoder(c.stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(map[string]any{"capabilities": caps, "display_selection": "compositor-consent", "selection_required": true})
	}
	if e != nil {
		return e
	}
	enc := json.NewEncoder(c.stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(map[string]any{"capabilities": caps, "displays": displays})
}
func (c *command) serveNativeStdio(parent context.Context, args []string) (retErr error) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	fs := c.flags("native-stdio")
	auth := addVNCAuthFlags(fs)
	tlsFlags := addVNCTLSFlags(fs)
	fs.String("listen", "127.0.0.1:5900", "unused on stdio")
	httpAddr := fs.String("http", "", "unused on stdio")
	fs.String("web-dir", "", "unused on stdio")
	encoding := fs.String("encoding", "auto", "auto, raw, zrle or tight")
	jpegQuality := fs.Int("jpeg-quality", 0, "lossy JPEG quality ceiling (1–100; 0 protocol default)")
	outputWidth := fs.Int("output-width", 0, "fixed per-view output width, 0 original (with output-height)")
	outputHeight := fs.Int("output-height", 0, "fixed per-view output height (with output-width)")
	allowJPEG := fs.Bool("allow-jpeg", false, "RFB: allow negotiated Tight JPEG for dynamic high-color updates; default exact")
	proto := fs.String("protocol", "rfb", "rfb (VNC compatibility) or session (go-desktop peer; stdio only)")
	cpuCapture := fs.Bool("cpu-capture", false, "Session auto: use CPU capture and encoder input rather than prefer native surfaces")
	videoMode := fs.String("video", "off", "off, auto (Session stdio), h264, adaptive, region, native, native-adaptive, native-region, multi, native-multi, multi-adaptive, native-multi-adaptive (Session)")
	bitrate := fs.Int("bitrate", 4000000, "video bits/s")
	codecs := fs.String("codecs", "", "ordered Session video codecs (default h264,h265,av1)")
	minOutputScale := fs.Int("min-output-scale", 50, "Session auto: minimum percentage of live viewport (100 disables automatic resolution adaptation)")
	pictureLatency := fs.Duration("picture-latency", 0, "Session auto: automatic when omitted; explicit duration favors latency (e.g. 120ms); explicit 0 disables latency objective")
	videoNode := fs.String("video-render-node", "", "explicit Linux hardware codec render node")
	resize := fs.Bool("allow-resize", false, "explicitly allow existing screen mode changes")
	manageVirtual := fs.Bool("allow-virtual-output-management", false, "authorize existing driver virtual target enable/disable (Session only)")
	dmabufNode := fs.String("dmabuf-render-node", "", "explicit Linux wlroots native render node")
	cpuProfile := fs.String("cpu-profile", "", "optional local Go CPU profile file (test/debug)")
	display := fs.String("display", "", "display ID from displays; empty = platform default")
	virtual := fs.Bool("virtual", false, "explicitly create a real private-API macOS extended display")
	managedVirtual := fs.Bool("managed-virtual", false, "request a compositor-sized Portal virtual display, subject to consent")
	dxgi := fs.Bool("require-dxgi", false, "Windows only: require DXGI without GDI fallback")
	cursor := fs.Bool("show-cursor", false, "Windows only: composite cursor (GDI)")
	width := fs.Int("width", 1920, "new virtual display width (only with -virtual)")
	height := fs.Int("height", 1080, "new virtual display height (only with -virtual)")
	name := fs.String("virtual-name", "go-desktop Virtual", "fixed monitor name")
	serial := fs.Uint("virtual-serial", 0, "fixed nonzero identity; 0 derives deterministic identity from name and size")
	fps := fs.Float64("fps", 30, "capture FPS ceiling")
	input := fs.Bool("allow-input", false, "allow host-global key/pointer/text injection")
	viewOnly := fs.Bool("view-only", false, "disable input and clipboard; cannot change display modes/topology")
	temporaryTextKeymap := fs.Bool("x11-temporary-text-keymap", false, "X11 only: explicitly allow temporary unused keycode leases for unmapped Unicode")
	clipboard := fs.Bool("allow-clipboard", false, "allow trusted peer clipboard synchronization")
	restorePath := fs.String("portal-restore-token-path", "", "persist Portal consent in a private token file (stdio only)")
	backend := fs.String("backend", "auto", "native provider (Linux: x11, wayland, portal; macOS: darwin, darwin-surface; auto default)")
	independentCursor := fs.Bool("independent-cursor", false, "opt-in separate native cursor metadata")
	trustDamage := fs.Bool("trust-damage", false, "X11 only: skip safety refresh when XDamage/XFixes available")
	coalesceDamage := fs.Bool("coalesce-damage", false, "X11 only: opt into <=1ms aggregation after expensive native readbacks")
	if e := cliconfig.Parse(fs, args); e != nil {
		return e
	}
	// Visit includes command flags, environment and JSON resolved by
	// cliconfig; preserve explicit off/zero at every configuration level.
	if *proto == "session" && !flagWasSet(fs, "video") {
		*videoMode = "auto"
	}

	outputSize := image.Pt(*outputWidth, *outputHeight)
	if outputSize != (image.Point{}) {
		if _, e := frame.NewViewport(outputSize, outputSize); e != nil {
			return e
		}
		if *resize {
			return fmt.Errorf("fixed output size is independent of -allow-resize; choose one")
		}
		if *videoMode == "native" || *videoMode == "native-multi" || *videoMode == "native-adaptive" || *videoMode == "native-region" || *videoMode == "native-multi-adaptive" {
			return fmt.Errorf("fixed output size requires a CPU-capable rendering mode (off, auto, adaptive, region, multi, multi-adaptive)")
		}
	}
	if *jpegQuality < 0 || *jpegQuality > 100 {
		return fmt.Errorf("jpeg-quality must be 0..100")
	}
	if *jpegQuality > 0 && (*proto == "rfb" && !*allowJPEG || *proto == "session" && *videoMode != "auto") {
		return fmt.Errorf("jpeg-quality requires -allow-jpeg (RFB) or -video auto (Session)")
	}
	if *managedVirtual && (*virtual || *display != "") {
		return fmt.Errorf("-managed-virtual conflicts with -virtual or -display")
	}
	if *managedVirtual {
		explicitDimensions := false
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "width" || f.Name == "height" {
				explicitDimensions = true
			}
		})
		if explicitDimensions {
			return fmt.Errorf("-managed-virtual does not accept explicit dimensions")
		}
	}
	if err := resolveNativeVNCRights(*viewOnly, input, clipboard, *resize, *manageVirtual); err != nil {
		return err
	}
	if *temporaryTextKeymap && !*input {
		return fmt.Errorf("-x11-temporary-text-keymap requires -allow-input")
	}
	if *manageVirtual && *proto != "session" {
		return fmt.Errorf("virtual output management requires Session")
	}
	if *proto != "rfb" && *proto != "session" {
		return fmt.Errorf("unknown protocol %q", *proto)
	}
	if *proto == "session" && (*httpAddr != "" || *encoding != "auto" || auth.hasCredentials()) {
		return fmt.Errorf("session CLI only runs on caller-owned stdio; RFB encoding/listener options are inapplicable")
	}
	if *cpuCapture && (*proto != "session" || *videoMode != "auto") {
		return fmt.Errorf("cpu-capture requires Session video auto")
	}
	if *minOutputScale < 1 || *minOutputScale > 100 || flagWasSet(fs, "min-output-scale") && (*proto != "session" || *videoMode != "auto") {
		return fmt.Errorf("min-output-scale requires Session video auto and a percentage in 1..100")
	}
	if err := validatePictureLatency(*proto, *videoMode, *pictureLatency); err != nil {
		return err
	}
	if *allowJPEG && (*proto != "rfb" || *encoding == "raw" || *encoding == "zrle") {
		return fmt.Errorf("allow-jpeg requires RFB with Tight or auto encoding")
	}
	if err := validateVideoFlags(*proto, *videoMode, *codecs, *videoNode); err != nil {
		return err
	}
	optionalRights := *proto == "session" && *videoMode == "auto"
	if *proto == "session" && !optionalRights && !multiMode(*videoMode) && *videoMode != "off" && *videoMode != "native" && *videoMode != "adaptive" && *videoMode != "native-adaptive" && *videoMode != "region" && *videoMode != "native-region" {
		return fmt.Errorf("unknown Session video mode")
	}
	if err := tlsFlags.validateStdio(); err != nil {
		return err
	}
	if math.IsNaN(*fps) || math.IsInf(*fps, 0) || *fps <= 0 || *fps > 120 || *serial > uint(^uint32(0)) {
		return fmt.Errorf("invalid fps or virtual serial")
	}
	if *cpuProfile != "" {
		f, e := os.OpenFile(*cpuProfile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			return e
		}
		if e = pprof.StartCPUProfile(f); e != nil {
			f.Close()
			return e
		}
		defer func() { pprof.StopCPUProfile(); f.Close() }()
	}
	var cfg rfb.ServerConfig
	scfg := session.ServerConfig{JPEGQuality: *jpegQuality, TrustedStream: true, AllowInput: *input, AllowClipboard: *clipboard, AllowDisplayManagement: *resize}
	if *proto == "session" {
		if err := configureSessionVideo(ctx, &scfg, c.video, c.log, *videoMode, *codecs, selectedVideoNode(*videoNode, *dmabufNode, *videoMode), *fps, *bitrate); err != nil {
			return err
		}
		if *videoMode == "auto" {
			scfg.Pacing.MinOutputScale = *minOutputScale
			scfg.DisableNativePreference = *cpuCapture
		}
		if *videoMode == "auto" && flagWasSet(fs, "picture-latency") {
			scfg.Pacing.TargetPictureLatency = *pictureLatency
			scfg.Pacing.DisablePictureLatency = *pictureLatency == 0
		}
	} else {
		cfg = rfb.ServerConfig{AllowJPEG: *allowJPEG, JPEGQuality: *jpegQuality, ReadOnly: !*input, AllowClipboard: *clipboard, AllowResize: *resize, AllowTypeText: *input, Name: "go-desktop native desktop"}
		if err := auth.stdioServer(&cfg); err != nil {
			return err
		}
		if err := configureServerVideo(&cfg, c.video, *videoMode, *fps, *bitrate); err != nil {
			return err
		}
		if err := serverEncoding(&cfg, *encoding); err != nil {
			return err
		}
	}
	nativeRequested := *videoMode == "native-multi" || *videoMode == "native-multi-adaptive" || *videoMode == "native" || *videoMode == "native-adaptive" || *videoMode == "native-region" || *dmabufNode != ""
	p, e := nativeProvider(ctx, nativeOptions{fps: *fps, optionalRights: optionalRights, portalRestorePath: *restorePath, virtual: *virtual || *managedVirtual, managedVirtual: *managedVirtual, displayID: *display, input: *input, temporaryTextKeymap: *temporaryTextKeymap, clipboard: *clipboard, resize: *resize, manageVirtual: *manageVirtual, nativeSurfaces: nativeRequested, cpuCapture: *cpuCapture, dmabufNode: *dmabufNode, backend: *backend, independentCursor: *independentCursor, trustDamage: *trustDamage, coalesceDamage: *coalesceDamage, name: *name, serial: uint32(*serial), requireDXGI: *dxgi, showCursor: *cursor})
	if e != nil {
		return e
	}
	if m, ok := p.(desktop.VirtualOutputManager); ok {
		scfg.VirtualOutputs = m
		scfg.AllowVirtualOutputManagement = *manageVirtual
	} else if *manageVirtual {
		return desktop.ErrUnsupportedDisplayMode
	}
	spec := desktop.Spec{Virtual: *virtual || *managedVirtual, DisplayID: *display}
	if *virtual {
		spec.Size = image.Pt(*width, *height)
	}
	eng, e := engine.Open(ctx, p, spec)
	if e != nil {
		return e
	}
	allowControl := *input || *clipboard || *resize
	var d desktop.Desktop
	scalable := optionalRights && outputSize == (image.Point{})
	if scalable {
		d = eng.AttachScaledViewport(allowControl)
	} else {
		d, e = eng.AttachViewport(allowControl, outputSize)
	}
	if e != nil {
		eng.Close()
		return e
	}
	defer func() { cancel(); retErr = errors.Join(retErr, d.Close(), eng.Close()) }()
	nativeOnly := *videoMode == "native" || *videoMode == "native-multi"
	// The strict native mode's initial probe and stalled-stream watcher must
	// never call Snapshot/ReadPixels (which might perform a CPU readback).
	surfaceReady := func(c context.Context) (image.Point, <-chan struct{}, error) {
		src, ok := d.(frame.SurfaceSource)
		if !ok {
			return image.Point{}, nil, frame.ErrSurfaceUnavailable
		}
		f, ch, err := src.SnapshotSurface(c)
		if err != nil {
			return image.Point{}, nil, err
		}
		defer f.Close()
		desc, err := f.Surface.Desc()
		return desc.Size, ch, err
	}
	snapshotReady := func(c context.Context) (image.Point, <-chan struct{}, error) {
		if nativeOnly {
			return surfaceReady(c)
		}
		p, ch, err := desktop.ReadPixels(c, d)
		if err != nil {
			return image.Point{}, nil, err
		}
		return p.Buffer.Bounds().Size(), ch, nil
	}
	size, _, e := snapshotReady(ctx)
	if e != nil {
		return e
	}
	if optionalRights {
		caps := nativebackend.ProbeOpenCapabilities(ctx, eng, desktop.Capabilities{Cursor: true, Clipboard: scfg.AllowClipboard, Resize: *resize})
		scfg.DisableCursor = !caps.Cursor
		scfg.AllowClipboard = caps.Clipboard
		scfg.AllowResize = caps.Resize
		scfg.AllowDisplayManagement = caps.Resize
	}
	if backend := eng.Backend(); backend != "" {
		c.log.Printf("selected backend: %s", backend)
	}
	c.log.Printf("native capture ready: %dx%d (input=%t, clipboard=%t, virtual=%t)", size.X, size.Y, *input, *clipboard && (!optionalRights || scfg.AllowClipboard), *virtual)
	if *virtual {
		c.log.Print("virtual display is not an independent OS session; do not switch its mode while open")
	}
	// A stopped capture must shut down the listener, even when no viewers are connected.
	failed := make(chan error, 1)
	watchReady := snapshotReady
	if outputSize != (image.Point{}) || scalable {
		watchReady = func(c context.Context) (image.Point, <-chan struct{}, error) {
			if nativeRequested {
				f, ch, e := eng.SnapshotSurface(c)
				if e != nil {
					return image.Point{}, ch, e
				}
				defer f.Close()
				desc, e := f.Surface.Desc()
				return desc.Size, ch, e
			}
			f, ch, e := eng.PixelSnapshot(c)
			if e != nil {
				return image.Point{}, ch, e
			}
			return f.Buffer.Bounds().Size(), ch, nil
		}
	} else if nativeRequested {
		watchReady = surfaceReady
	}
	watchDone := make(chan struct{})
	defer func() { cancel(); <-watchDone }()
	go func() {
		defer close(watchDone)
		for {
			_, changed, e := watchReady(ctx)
			if e != nil {
				if ctx.Err() == nil {
					failed <- e
					cancel()
				}
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-changed:
			}
		}
	}()
	if *proto == "session" {
		scfg.Displays = eng
		conn, err := c.protocolStdio()
		if err != nil {
			return err
		}
		defer func() {
			if retErr != nil {
				retErr = fmt.Errorf("%w: %w", ErrSessionInterrupted, retErr)
			}
		}()
		c.log.Print("go-desktop Session v1 (trusted caller-owned stdio, no listener)")
		e = session.NewServer(d, scfg).ServeConn(ctx, conn)
	} else {
		e = c.serveStdio(ctx, d, cfg)
	}
	select {
	case x := <-failed:
		if errors.Is(e, context.Canceled) {
			e = nil
		}
		return errors.Join(x, e)
	default:
		if errors.Is(e, context.Canceled) {
			return nil
		}
		return e
	}
}

func (c *command) servePeerStdio(ctx context.Context, d desktop.Source, cfg session.ServerConfig) error {
	conn, err := c.protocolStdio()
	if err != nil {
		return err
	}
	c.log.Print("go-desktop Session v1 (trusted caller-owned stdio, no listener)")
	return session.NewServer(d, cfg).ServeConn(ctx, conn)
}

func selectedVideoNode(explicit, capture, mode string) string {
	if explicit != "" {
		return explicit
	}
	if mode == "native-multi" || mode == "native-multi-adaptive" {
		return capture
	}
	return ""
}
