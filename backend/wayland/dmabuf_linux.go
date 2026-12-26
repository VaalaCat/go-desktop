//go:build linux && !android

package wayland

import (
	"context"
	"fmt"
	"image"
	"sync"
	"time"

	"github.com/VaalaCat/go-desktop/frame"
)

const dmabufIface = "zwp_linux_dmabuf_v1"

type nativeResource interface {
	nativeHandle() frame.DMABufHandle
	readback(context.Context, bool) (*frame.Buffer, error)
	release()
}
type nativeAllocator interface {
	alloc(image.Point, uint32, []uint64, chan struct{}) (nativeResource, error)
	deviceID() string
	release()
}

func (g *gbmDevice) alloc(s image.Point, f uint32, mods []uint64, slots chan struct{}) (nativeResource, error) {
	return g.allocate(s, f, mods, slots)
}
func (g *gbmDevice) deviceID() string                 { return g.path }
func (b *gbmBuffer) nativeHandle() frame.DMABufHandle { return b.handle }

type nativeCapture struct {
	alloc                nativeAllocator
	dmabuf               uint32
	modifiers            map[uint32][]uint64
	legacyFormats        map[uint32]bool
	slots                chan struct{}
	stop                 chan struct{}
	stopOnce, finishOnce sync.Once
	// Serializes CPU on-demand snapshot materialization against publication.
	mu           sync.Mutex
	store        frame.SurfaceStore
	latest       nativeResource
	latestInvert bool
	sequence     uint64
	cpu          frame.Frame
	err          error
}

func newNativeState(a nativeAllocator, id uint32, limit int) *nativeCapture {
	if limit <= 0 {
		limit = 4
	} else if limit < 2 {
		limit = 2
	}
	if limit > 16 {
		limit = 16
	}
	return &nativeCapture{alloc: a, dmabuf: id, modifiers: make(map[uint32][]uint64), legacyFormats: make(map[uint32]bool), slots: make(chan struct{}, limit), stop: make(chan struct{})}
}
func setupNative(r *registry, opt Options) (*nativeCapture, error) {
	if !r.has(captureIface, 3) || !r.has(dmabufIface, 3) {
		return nil, fmt.Errorf("wayland: explicit DMA-BUF capture requires screencopy v3 and linux-dmabuf v3")
	}
	a, e := openGBM(opt.DMABufRenderNode)
	if e != nil {
		return nil, fmt.Errorf("wayland: open GBM render node: %w", e)
	}
	ok := false
	defer func() {
		if !ok {
			a.release()
		}
	}()
	id, e := r.one(dmabufIface, 3, 3)
	if e != nil {
		return nil, e
	}
	n := newNativeState(a, id, opt.MaxNativeSurfaces)
	if e = r.wire.roundtrip(func(ev event) error { return n.dispatch(r, ev) }); e != nil {
		return nil, e
	}
	for f := range n.legacyFormats {
		if len(n.modifiers[f]) == 0 {
			n.modifiers[f] = []uint64{drmModifierInvalid}
		}
	}
	if len(n.modifiers[drmARGB8888]) == 0 && len(n.modifiers[drmXRGB8888]) == 0 {
		return nil, fmt.Errorf("wayland: compositor advertised no BGRA-compatible DMA-BUF modifiers")
	}
	ok = true
	return n, nil
}
func (n *nativeCapture) dispatch(r *registry, ev event) error {
	if ev.id != n.dmabuf {
		return r.dispatch(ev)
	}
	// Bind version 3 deliberately: v4 feedback format tables carry FDs, while
	// v3 provides the backward-compatible list of format/modifier pairs.
	var f uint32
	var mod uint64
	switch ev.op {
	case 0:
		if e := ev.body.require(1); e != nil {
			return e
		}
		f, _ = ev.body.u(0)
		if f == drmARGB8888 || f == drmXRGB8888 {
			n.legacyFormats[f] = true
		}
		return nil
	case 1:
		if e := ev.body.require(3); e != nil {
			return e
		}
		f, _ = ev.body.u(0)
		hi, _ := ev.body.u(1)
		lo, _ := ev.body.u(2)
		mod = uint64(hi)<<32 | uint64(lo)
	default:
		return fmt.Errorf("wayland: unexpected linux-dmabuf v3 event")
	}
	if f != drmARGB8888 && f != drmXRGB8888 {
		return nil
	}
	if !supportsModifier(n.modifiers[f], mod) {
		if len(n.modifiers[f]) >= 256 {
			return fmt.Errorf("wayland: too many DMA-BUF modifiers")
		}
		n.modifiers[f] = append(n.modifiers[f], mod)
	}
	return nil
}
func (n *nativeCapture) requestStop() { n.stopOnce.Do(func() { close(n.stop) }) }
func (n *nativeCapture) finish(err error) {
	n.finishOnce.Do(func() {
		n.requestStop()
		n.mu.Lock()
		n.err = err
		n.latest = nil
		n.cpu = frame.Frame{}
		_ = n.store.Close()
		n.mu.Unlock()
		// Outstanding Surface consumers own their resources regardless of source
		// shutdown. The allocator/device reference lives until those leases close.
		n.alloc.release()
	})
}
func (n *nativeCapture) allocate(size image.Point, format uint32) (nativeResource, error) {
	mods := n.modifiers[format]
	if len(mods) == 0 {
		return nil, fmt.Errorf("wayland: screencopy DMA-BUF format %#x has no supported modifiers", format)
	}
	select {
	case n.slots <- struct{}{}:
	case <-n.stop:
		return nil, frame.ErrSurfaceUnavailable
	}
	select {
	case <-n.stop:
		<-n.slots
		return nil, frame.ErrSurfaceUnavailable
	default:
	}
	b, e := n.alloc.alloc(size, format, mods, n.slots)
	if e != nil {
		<-n.slots
	}
	return b, e
}
func (n *nativeCapture) publish(size image.Point, b nativeResource, flags uint32) (err error) {
	h := b.nativeHandle()
	h.YInverted = flags&1 != 0
	lease, e := frame.NewSurface(frame.SurfaceDesc{Kind: frame.SurfaceDMABuf, Format: frame.SurfaceBGRA, Size: size, Device: n.alloc.deviceID()}, h,
		func(ctx context.Context) error { return waitDMABuf(ctx, h.Planes) }, b.release)
	if e != nil {
		b.release()
		return e
	}
	defer lease.Close()
	n.mu.Lock()
	defer n.mu.Unlock()
	select {
	case <-n.stop:
		return frame.ErrSurfaceUnavailable
	default:
	}
	next := n.sequence + 1
	if e = n.store.Publish(frame.SurfaceFrame{Surface: lease, Sequence: next, Time: time.Now()}); e != nil {
		return e
	}
	n.latest = b
	n.sequence = next
	n.latestInvert = h.YInverted
	n.cpu = frame.Frame{}
	return nil
}
func (n *nativeCapture) surface(ctx context.Context) (frame.SurfaceFrame, <-chan struct{}, error) {
	sf, ch, e := n.store.SnapshotSurface(ctx)
	if e != nil {
		n.mu.Lock()
		cause := n.err
		n.mu.Unlock()
		if cause != nil {
			return sf, ch, cause
		}
	}
	return sf, ch, e
}
func (n *nativeCapture) snapshot(ctx context.Context) (frame.Frame, <-chan struct{}, error) {
	p, f, ch, err := n.visual(ctx)
	f.Close()
	return p, ch, err
}
func (n *nativeCapture) visual(ctx context.Context) (frame.Frame, frame.SurfaceFrame, <-chan struct{}, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.err != nil {
		return frame.Frame{}, frame.SurfaceFrame{}, nil, n.err
	}
	if e := ctx.Err(); e != nil {
		return frame.Frame{}, frame.SurfaceFrame{}, nil, e
	}
	sf, ch, e := n.store.SnapshotSurface(ctx)
	if e != nil {
		return frame.Frame{}, frame.SurfaceFrame{}, ch, e
	}
	if n.cpu.Buffer != nil && n.cpu.Sequence == sf.Sequence {
		return n.cpu, sf, ch, nil
	}
	if n.latest == nil {
		sf.Close()
		return frame.Frame{}, frame.SurfaceFrame{}, ch, frame.ErrSurfaceUnavailable
	}
	pixels, e := n.latest.readback(ctx, n.latestInvert)
	if e != nil {
		sf.Close()
		return frame.Frame{}, frame.SurfaceFrame{}, ch, e
	}
	f := frame.Frame{Buffer: pixels, Sequence: sf.Sequence, Time: sf.Time}
	n.cpu = f
	return f, sf, ch, nil
}

func (n *nativeCapture) createBuffer(r *registry, frameID uint32, b nativeResource, size image.Point) (uint32, error) {
	w := r.wire
	h := b.nativeHandle()
	params := w.alloc()
	if e := w.send(n.dmabuf, 1, words(params)); e != nil {
		return 0, e
	}
	defer w.destroy(params, 0)
	for i, p := range h.Planes {
		if e := w.write(params, 1, words(uint32(i), p.Offset, p.Stride, uint32(h.Modifier>>32), uint32(h.Modifier)), p.FD); e != nil {
			return 0, e
		}
	}
	if e := w.send(params, 2, words(uint32(size.X), uint32(size.Y), h.FourCC, 0)); e != nil {
		return 0, e
	}
	for {
		ev, e := w.read()
		if e != nil {
			return 0, e
		}
		if ev.id == params {
			switch ev.op {
			case 0:
				if e = ev.body.require(1); e != nil {
					return 0, e
				}
				id, _ := ev.body.u(0)
				// A server-created wl_buffer has server-range object ID; never recycle
				// it into the client's ID allocator.
				if id < 0xff000000 {
					return 0, fmt.Errorf("wayland: invalid compositor-created wl_buffer ID")
				}
				return id, nil
			case 1:
				return 0, fmt.Errorf("wayland: compositor rejected allocated GBM DMA-BUF")
			default:
				return 0, fmt.Errorf("wayland: unexpected linux-buffer-params event")
			}
		}
		if ev.id == frameID {
			return 0, fmt.Errorf("wayland: screencopy aborted during DMA-BUF import")
		}
		if e = n.dispatch(r, ev); e != nil {
			return 0, e
		}
	}
}
func (d *captured) copyNativeFrame(incremental bool) error {
	n := d.native
	w := d.registry.wire
	id := w.alloc()
	overlay := uint32(0)
	if d.overlay {
		overlay = 1
	}
	if e := w.send(d.manager, 0, words(id, overlay, d.outputID)); e != nil {
		return e
	}
	defer w.destroy(id, 1)
	var b nativeResource
	var bufferID, format, flags uint32
	var size image.Point
	gotOffer, gotFlags, done := false, false, false
	defer func() {
		if bufferID != 0 {
			_ = w.send(bufferID, 0, nil)
		} // server-allocated buffer
		if b != nil {
			b.release()
		}
	}()
	for {
		ev, e := w.read()
		if e != nil {
			return e
		}
		if ev.id != id {
			if e = n.dispatch(d.registry, ev); e != nil {
				return e
			}
			if d.registry.outputs[d.outputID] == nil {
				return fmt.Errorf("wayland: selected output removed")
			}
			continue
		}
		switch ev.op {
		case 0: // SHM alternative advertisement (not selected).
			if e = ev.body.require(4); e != nil {
				return e
			}
		case 5:
			if gotOffer || done {
				return fmt.Errorf("wayland: duplicate/late DMA-BUF offer")
			}
			if e = ev.body.require(3); e != nil {
				return e
			}
			f, _ := ev.body.u(0)
			width, _ := ev.body.u(1)
			height, _ := ev.body.u(2)
			if (f != drmARGB8888 && f != drmXRGB8888) || width == 0 || height == 0 || width > 65535 || height > 65535 || uint64(width)*uint64(height) > uint64(d.max) || uint64(width)*uint64(height) > frame.DefaultMaxPixels {
				return fmt.Errorf("wayland: unsupported DMA-BUF fourcc/dimensions %#x %dx%d", f, width, height)
			}
			format = f
			size = image.Pt(int(width), int(height))
			gotOffer = true
		case 6:
			if e = ev.body.require(0); e != nil {
				return e
			}
			if done || !gotOffer {
				return fmt.Errorf("wayland: compositor offered no native DMA-BUF screencopy buffer")
			}
			done = true
			b, e = n.allocate(size, format)
			if e != nil {
				return e
			}
			bufferID, e = n.createBuffer(d.registry, id, b, size)
			if e != nil {
				return e
			}
			// Same manager accumulates damage; with a fresh BO, the compositor
			// still copies the complete output (copy_with_damage only waits).
			op := uint16(0)
			if incremental {
				op = 2
			}
			if e = w.send(id, op, words(bufferID)); e != nil {
				return e
			}
		case 1:
			if e = ev.body.require(1); e != nil {
				return e
			}
			flags, _ = ev.body.u(0)
			if flags&^uint32(1) != 0 {
				return fmt.Errorf("wayland: unknown native screencopy flags")
			}
			gotFlags = true
		case 2:
			if e = ev.body.require(3); e != nil {
				return e
			}
			if !gotFlags || b == nil || bufferID == 0 {
				return fmt.Errorf("wayland: native frame ready without imported buffer")
			}
			// After ready, the compositor is finished with this BO. Keep an
			// independently-retained backing device and exported plane descriptors
			// until the last native consumer's lease closes; never overwrite it.
			resource := b
			b = nil
			if e = n.publish(size, resource, flags); e != nil {
				return e
			}
			d.sizeMu.Lock()
			d.size = size
			d.sizeMu.Unlock()
			return nil
		case 3:
			return fmt.Errorf("wayland: compositor failed native screencopy")
		case 4:
			// Native GPU consumer receives the full buffer; damage still gates capture.
			if e = ev.body.require(4); e != nil {
				return e
			}
		default:
			return fmt.Errorf("wayland: unexpected screencopy v3 event %d", ev.op)
		}
	}
}
