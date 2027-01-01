//go:build linux && !android

// Package wayland implements compositor-authorized native Wayland capture via
// wlroots screencopy and virtual input protocols. It requires no XWayland,
// external screenshot process, listener, CGO or compositor installation.
//
// These are compositor-specific protocols. GNOME, KDE and compositors that
// expose only xdg-desktop-portal/PipeWire are not supported by this provider.
// The backend/wayland/portal package implements the compositor-approved
// alternate consent path and is available from the root SDK.
// The caller must choose this backend explicitly and obtain permission from
// the compositor just as any other privileged Wayland client must.
package wayland

import (
	"context"
	"fmt"
	"image"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/framestore"
)

const captureIface = "zwlr_screencopy_manager_v1"
const pointerIface = "zwlr_virtual_pointer_manager_v1"
const keyboardIface = "zwp_virtual_keyboard_manager_v1"

type Options struct {
	// Display is the existing Wayland socket name or absolute path; default is
	// WAYLAND_DISPLAY. The socket must belong to a compositor the caller is
	// authorized to access. An empty environment is an error, not X11 fallback.
	Display                string
	AllowInput             bool
	AllowClipboard         bool // explicit data-control authorization; false by default
	AllowDisplayModeChange bool // explicit authorization to change the actual compositor output mode
	MaxPixels              int
	OpenTimeout            time.Duration
	// HideCursor excludes the compositor's cursor from the captured pixels.
	// Independent cursor shape/hotspot metadata is not available via this
	// protocol. By default the compositor overlays its real cursor.
	HideCursor bool
	// DMABufRenderNode opts into GPU-native screencopy v3, against this
	// caller-selected Linux DRM render node. Empty retains SHM framestore.
	// Native surfaces are never silently replaced by CPU frames.
	DMABufRenderNode string
	// MaxNativeSurfaces bounds retained native allocations (default 4, 2..16).
	// Capture backpressures if consumers retain all available leases.
	MaxNativeSurfaces int
}

type Provider struct{ opt Options }

func NewProvider(opt Options) *Provider {
	if opt.MaxPixels <= 0 {
		opt.MaxPixels = frame.DefaultMaxPixels
	}
	if opt.OpenTimeout <= 0 {
		opt.OpenTimeout = 8 * time.Second
	}
	return &Provider{opt: opt}
}
func (p *Provider) Capabilities(ctx context.Context) (desktop.Capabilities, error) {
	r, e := discover(ctx, p.opt)
	if e != nil {
		return desktop.Capabilities{}, e
	}
	defer r.wire.close()
	c := desktop.Capabilities{Capture: r.has(captureIface, 2) && r.has("wl_shm", 1) && len(r.list()) > 0}
	if p.opt.DMABufRenderNode != "" {
		c.Capture = r.has(captureIface, 3) && r.has(dmabufIface, 3) && len(r.list()) > 0
		if c.Capture {
			g, e := openGBM(p.opt.DMABufRenderNode)
			if e != nil {
				return desktop.Capabilities{}, e
			}
			g.release()
		}
	}

	c.Input = c.Capture && p.opt.AllowInput && r.has(pointerIface, 2) && r.has(keyboardIface, 1) && r.has("wl_seat", 1) && keyboardAvailable()
	c.PhysicalKeys = c.Input
	c.TextInput = c.Input // candidate for the dedicated virtual XKB map
	c.Clipboard = c.Capture && p.opt.AllowClipboard && clipboardProtocol(r) != ""
	return c, nil
}
func (p *Provider) ListDisplays(ctx context.Context) ([]desktop.Display, error) {
	r, e := discover(ctx, p.opt)
	if e != nil {
		return nil, e
	}
	defer r.wire.close()
	if p.opt.DMABufRenderNode != "" && (!r.has(captureIface, 3) || !r.has(dmabufIface, 3)) {
		return nil, fmt.Errorf("wayland: compositor lacks native DMA-BUF screencopy")
	}
	if p.opt.DMABufRenderNode == "" && (!r.has(captureIface, 2) || !r.has("wl_shm", 1)) {
		return nil, fmt.Errorf("wayland: compositor lacks screencopy v2 + wl_shm; select the portal/PipeWire backend")
	}
	out := r.list()
	displays := make([]desktop.Display, len(out))
	for i, o := range out {
		displays[i] = o.display()
	}
	return displays, nil
}
func (p *Provider) Open(ctx context.Context, spec desktop.Spec) (desktop.Desktop, error) {
	if !spec.Target.Empty() {
		return nil, desktop.ErrUnsupportedTarget
	}
	if spec.Virtual || spec.Size != (image.Point{}) {
		return nil, fmt.Errorf("wayland: virtual output creation and resolution change are compositor policy, unsupported")
	}
	r, e := discover(ctx, p.opt)
	if e != nil {
		return nil, e
	}
	return p.open(ctx, r, spec)
}
func (p *Provider) open(ctx context.Context, r *registry, spec desktop.Spec) (desktop.Desktop, error) {
	w := r.wire
	stop := context.AfterFunc(ctx, func() { _ = w.close() })
	defer stop()
	success := false
	defer func() {
		if !success {
			w.close()
		}
	}()
	var selected *output
	for _, o := range r.list() {
		if spec.DisplayID == "" || spec.DisplayID == strconv.FormatUint(uint64(o.global), 10) {
			selected = o
			break
		}
	}
	if selected == nil {
		return nil, fmt.Errorf("wayland: output unavailable: %q", spec.DisplayID)
	}
	var e error
	// Bound discovery, native import and the first actual framestore.
	deadline := time.Now().Add(p.opt.OpenTimeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	if e = w.conn.SetReadDeadline(deadline); e != nil {
		return nil, e
	}
	var shm, manager uint32
	var native *nativeCapture
	if p.opt.DMABufRenderNode != "" {
		manager, e = r.one(captureIface, 3, 3)
		if e != nil {
			return nil, e
		}
		native, e = setupNative(r, p.opt)
		if e != nil {
			return nil, e
		}
	} else {
		shm, e = r.one("wl_shm", 1, 1)
		if e != nil {
			return nil, e
		}
		manager, e = r.one(captureIface, 2, 2)
		if e != nil {
			return nil, e
		}
	}
	d := &captured{registry: r, output: selected.global, outputID: selected.id, shm: shm, manager: manager, store: framestore.NewStore(p.opt.MaxPixels), max: p.opt.MaxPixels, overlay: !p.opt.HideCursor, done: make(chan struct{}), native: native}
	defer func() {
		if !success {
			d.disposeBuffer()
			if native != nil {
				native.finish(frame.ErrSurfaceUnavailable)
			}
		}
	}()
	var in *controller
	if p.opt.AllowInput {
		in, e = newController(d)
		if e != nil {
			return nil, e
		}
		defer func() {
			if !success {
				in.dispose()
			}
		}()
	}
	// Confirm first actual frame under the caller deadline.
	if e = d.copyFrame(false); e != nil {
		return nil, fmt.Errorf("wayland: first screencopy: %w", e)
	}
	if e = ctx.Err(); e != nil {
		return nil, e
	}
	if e = w.conn.SetReadDeadline(time.Time{}); e != nil {
		return nil, e
	}
	if p.opt.AllowClipboard {
		d.clipboard, e = newDataControl(ctx, p.opt)
		if e != nil {
			return nil, e
		}
		defer func() {
			if !success {
				d.clipboard.close()
			}
		}()
	}
	success = true
	go d.pump()
	if in != nil {
		return &controlled{captured: d, controller: in}, nil
	}
	return d, nil
}

type shmBuffer struct {
	id                    uint32
	width, height, stride int
	format                uint32
	pix                   []byte
}
type captured struct {
	clipboard                      *dataControl
	registry                       *registry
	output, outputID, shm, manager uint32
	store                          *framestore.Store
	max                            int
	overlay                        bool
	buffer                         shmBuffer
	native                         *nativeCapture
	patch                          []byte
	flipped                        []byte
	// published size is safe for concurrent input. It is updated only after
	// a frame has actually been accepted into the immutable frame store.
	sizeMu sync.RWMutex
	size   image.Point
	once   sync.Once
	done   chan struct{}
}

func (d *captured) newBuffer(f, w, h, stride uint32) error {
	// wl_shm ARGB8888 and XRGB8888 are 32-bit native-endian. Linux desktop
	// targets supported here are little endian (amd64 and arm64).
	if order.Uint32([]byte{1, 0, 0, 0}) != 1 {
		return fmt.Errorf("wayland: big-endian SHM format unsupported")
	}
	if f != 0 && f != 1 {
		return fmt.Errorf("wayland: unsupported wl_shm format %#x", f)
	}
	if w == 0 || h == 0 || w > 65535 || h > 65535 || uint64(w)*uint64(h) > uint64(d.max) || uint64(stride) < uint64(w)*4 || uint64(stride)*uint64(h) > 0x7fffffff {
		return fmt.Errorf("wayland: invalid or over-limit SHM layout %dx%d stride=%d", w, h, stride)
	}
	// Cap untrusted stride padding to one additional pixel page per row.
	if uint64(stride) > uint64(w)*4+4096 {
		return fmt.Errorf("wayland: SHM stride padding exceeds limit")
	}
	if d.buffer.id != 0 && d.buffer.width == int(w) && d.buffer.height == int(h) && d.buffer.stride == int(stride) && d.buffer.format == f {
		return nil
	}
	conn := d.registry.wire
	if d.buffer.id != 0 {
		if e := conn.destroy(d.buffer.id, 0); e != nil {
			return e
		}
		d.disposeBuffer()
	}
	size := int(stride * h)
	fd, e := unix.MemfdCreate("go-desktop-screencopy", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if e != nil {
		return e
	}
	defer unix.Close(fd)
	if e = unix.Ftruncate(fd, int64(size)); e != nil {
		return e
	}
	// wl_shm pools may be passed to compositor processes. Prevent any holder
	// from truncating a mapped file and crashing this process with SIGBUS.
	if _, e = unix.FcntlInt(uintptr(fd), unix.F_ADD_SEALS, unix.F_SEAL_SHRINK|unix.F_SEAL_GROW|unix.F_SEAL_SEAL); e != nil {
		return e
	}
	pix, e := unix.Mmap(fd, 0, size, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if e != nil {
		return e
	}
	ok := false
	defer func() {
		if !ok {
			unix.Munmap(pix)
		}
	}()
	pool := conn.alloc()
	if e = conn.write(d.shm, 0, words(pool, uint32(size)), fd); e != nil {
		return e
	}
	id := conn.alloc()
	if e = conn.send(pool, 0, words(id, 0, w, h, stride, f)); e != nil {
		return e
	}
	if e = conn.destroy(pool, 1); e != nil {
		return e
	}
	d.buffer = shmBuffer{id: id, width: int(w), height: int(h), stride: int(stride), format: f, pix: pix}
	ok = true
	return nil
}
func (d *captured) disposeBuffer() {
	if d.buffer.pix != nil {
		_ = unix.Munmap(d.buffer.pix)
	}
	d.buffer = shmBuffer{}
}
func (d *captured) copyFrame(incremental bool) error {
	if d.native != nil {
		return d.copyNativeFrame(incremental)
	}
	conn := d.registry.wire
	id := conn.alloc()
	overlay := uint32(0)
	if d.overlay {
		overlay = 1
	}
	if e := conn.send(d.manager, 0, words(id, overlay, d.outputID)); e != nil {
		return e
	}
	defer conn.destroy(id, 1)
	gotBuffer, gotFlags := false, false
	var flags uint32
	var dirty image.Rectangle
	full := !incremental
	for {
		ev, e := conn.read()
		if e != nil {
			return e
		}
		if ev.id != id {
			if e = d.registry.dispatch(ev); e != nil {
				return e
			}
			if d.registry.outputs[d.outputID] == nil {
				return fmt.Errorf("wayland: selected output removed")
			}
			continue
		}
		switch ev.op {
		case 0: // buffer: version 2 guarantees SHM; send copy immediately.
			if gotBuffer {
				return fmt.Errorf("wayland: duplicate screencopy buffer")
			}
			if e = ev.body.require(4); e != nil {
				return e
			}
			format, _ := ev.body.u(0)
			width, _ := ev.body.u(1)
			height, _ := ev.body.u(2)
			stride, _ := ev.body.u(3)
			if d.buffer.width != int(width) || d.buffer.height != int(height) {
				full = true
			}
			if e = d.newBuffer(format, width, height, stride); e != nil {
				return e
			}
			op := uint16(0)
			if !full {
				op = 2
			} // copy_with_damage sleeps until compositor reports damage.
			if e = conn.send(id, op, words(d.buffer.id)); e != nil {
				return e
			}
			gotBuffer = true
		case 1: // flags
			if e = ev.body.require(1); e != nil {
				return e
			}
			flags, _ = ev.body.u(0)
			if flags&^1 != 0 {
				return fmt.Errorf("wayland: unsupported frame flags %#x", flags)
			}
			gotFlags = true
		case 2: // ready
			if e = ev.body.require(3); e != nil {
				return e
			}
			if !gotBuffer || !gotFlags {
				return fmt.Errorf("wayland: ready without layout/flags")
			}
			return d.publish(full, flags, dirty)
		case 3: // failed
			return fmt.Errorf("wayland: compositor rejected or failed screencopy")
		case 4: // damage; coordinate union captures all compositor changes.
			if e = ev.body.require(4); e != nil {
				return e
			}
			x, _ := ev.body.u(0)
			y, _ := ev.body.u(1)
			w, _ := ev.body.u(2)
			h, _ := ev.body.u(3)
			if !gotBuffer || uint64(x)+uint64(w) > uint64(d.buffer.width) || uint64(y)+uint64(h) > uint64(d.buffer.height) {
				// Do not trust malformed hints or crash. Publish full source instead.
				full = true
			} else {
				dirty = dirty.Union(image.Rect(int(x), int(y), int(x+w), int(y+h)))
			}
		default:
			return fmt.Errorf("wayland: unexpected screencopy v2 event %d", ev.op)
		}
	}
}
func (d *captured) publish(full bool, flags uint32, dirty image.Rectangle) error {
	b := d.buffer
	// Compositor clocks are not necessarily Unix wall time.
	at := time.Now()
	bounds := image.Rect(0, 0, b.width, b.height)
	if dirty.Empty() {
		full = true
	}
	pix := b.pix
	if flags&1 != 0 {
		need := b.stride * b.height
		if cap(d.flipped) < need {
			d.flipped = make([]byte, need)
		} else {
			d.flipped = d.flipped[:need]
		}
		for y := 0; y < b.height; y++ {
			copy(d.flipped[y*b.stride:(y+1)*b.stride], pix[(b.height-1-y)*b.stride:(b.height-y)*b.stride])
		}
		pix = d.flipped
		full = true // conservative for inverted damage coordinate semantics
	}
	var e error
	if full || dirty == bounds {
		e = d.store.PublishBGRA(pix, b.stride, b.width, b.height, at)
	} else {
		row := dirty.Dx() * 4
		need := row * dirty.Dy()
		if cap(d.patch) < need {
			d.patch = make([]byte, need)
		} else {
			d.patch = d.patch[:need]
		}
		for y := 0; y < dirty.Dy(); y++ {
			src := (dirty.Min.Y+y)*b.stride + dirty.Min.X*4
			copy(d.patch[y*row:(y+1)*row], pix[src:src+row])
		}
		e = d.store.PublishPatch(d.patch, row, dirty, at)
	}
	if e == nil {
		d.sizeMu.Lock()
		d.size = bounds.Size()
		d.sizeMu.Unlock()
	}
	return e
}
func (d *captured) pump() {
	defer close(d.done)
	defer d.clipboard.close()
	defer d.registry.wire.close()
	defer d.disposeBuffer()
	for {
		if e := d.copyFrame(true); e != nil {
			if d.native != nil {
				d.native.finish(e)
			}
			d.store.Fail(e)
			return
		}
	}
}
func (d *captured) Snapshot(ctx context.Context) (frame.Frame, <-chan struct{}, error) {
	if d.native != nil {
		return d.native.snapshot(ctx)
	}
	return d.store.Snapshot(ctx)
}
func (d *captured) PixelSnapshot(ctx context.Context) (frame.PixelFrame, <-chan struct{}, error) {
	if d.native != nil {
		f, ch, e := d.Snapshot(ctx)
		if e != nil {
			return frame.PixelFrame{}, ch, e
		}
		return frame.AsPixelFrame(f), ch, nil
	}
	return d.store.PixelSnapshot(ctx)
}
func (d *captured) SnapshotSurface(ctx context.Context) (frame.SurfaceFrame, <-chan struct{}, error) {
	if d.native == nil {
		return frame.SurfaceFrame{}, nil, frame.ErrSurfaceUnavailable
	}
	return d.native.surface(ctx)
}
func (d *captured) Close() error {
	d.once.Do(func() {
		d.clipboard.close()
		if d.native != nil {
			d.native.requestStop()
		}
		d.store.Close()
		_ = d.registry.wire.close()
		<-d.done
	})
	return nil
}

type controlled struct {
	*captured
	controller *controller
	once       sync.Once
	err        error
}

func (d *controlled) Input(ctx context.Context, e desktop.Event) error {
	if e.Kind == desktop.Clipboard {
		if d.clipboard == nil {
			return desktop.ErrUnsupportedInput
		}
		return d.SetClipboard(ctx, desktop.ClipboardContent{Text: e.Text})
	}
	return d.controller.input(ctx, e)
}
func (d *controlled) KeyPhysical(ctx context.Context, key desktop.KeyUsage, down bool) error {
	return d.controller.physical(ctx, key, down)
}
func (d *controlled) ResetInput(ctx context.Context) error { return d.controller.reset(ctx, false) }
func (d *controlled) Close() error {
	d.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		d.err = d.controller.reset(ctx, true)
		_ = d.captured.Close()
		d.controller.dispose()
	})
	return d.err
}

var _ desktop.Provider = (*Provider)(nil)
var _ desktop.PhysicalKeySink = (*controlled)(nil)

func (d *captured) VisualSnapshot(ctx context.Context) (frame.PixelFrame, frame.SurfaceFrame, <-chan struct{}, error) {
	if d.native != nil {
		p, f, ch, e := d.native.visual(ctx)
		return frame.AsPixelFrame(p), f, ch, e
	}
	p, ch, e := d.PixelSnapshot(ctx)
	return p, frame.SurfaceFrame{}, ch, e
}

// The native DMA-BUF visual sampler and CPU readback use the same retained
// source sequence. The standard SHM path is CPU-only.
func (d *captured) SnapshotModesCoherent() bool { return d.native != nil }
func (d *captured) SnapshotFrame(ctx context.Context, mode frame.SnapshotMode) (frame.Snapshot, <-chan struct{}, error) {
	return desktop.ReadLegacySnapshot(ctx, d, mode)
}

func (d *controlled) ScrollCapabilities() desktop.ScrollUnit { return desktop.ScrollPixels }
