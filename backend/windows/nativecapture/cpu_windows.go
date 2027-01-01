//go:build windows && (amd64 || arm64)

package nativecapture

import (
	"context"
	"fmt"
	"image"
	"math"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	cpustore "github.com/VaalaCat/go-desktop/internal/framestore"
	sc "github.com/go-mswin/screencapture"
)

// CPUStream is separate from native GPU leases. It uses a staging texture for
// CPU readback and publishes only immutable CPU-owned data. No SurfaceSource
// assertion is exposed by this capture mode.
type CPUStream interface {
	desktop.Desktop
	desktop.PixelSource
	desktop.CaptureStatsSource
	desktop.CaptureCallbackStatsSource
	Backend() string
	NativeDamageStats() DXGIDamageStats
}

// OpenCPU starts the explicit DXGI dirty/move candidate on an already selected
// active monitor. Startup ctx does not own the resulting stream. Failure is
// reported; there is never an implicit GDI or GPU-lease fallback.
func OpenCPU(ctx context.Context, d sc.Display, maxPixels int, fps float64) (CPUStream, error) {
	return OpenCPUWithCursor(ctx, d, maxPixels, fps, false)
}
func OpenCPUWithCursor(ctx context.Context, d sc.Display, maxPixels int, fps float64, cursor bool) (CPUStream, error) {
	if !d.Duplicable() {
		return nil, fmt.Errorf("nativecapture: selected monitor not duplicable")
	}
	if !rotation(d.Rotation).valid() {
		return nil, fmt.Errorf("nativecapture: unsupported DXGI rotation")
	}
	if maxPixels <= 0 {
		maxPixels = frame.DefaultMaxPixels
	}
	size := image.Pt(d.PixelWidth, d.PixelHeight)
	if size.X <= 0 || size.Y <= 0 || size.X > 65535 || size.Y > 65535 || int64(size.X)*int64(size.Y) > int64(maxPixels) || int64(size.X)*int64(size.Y) > frame.DefaultMaxPixels {
		return nil, fmt.Errorf("nativecapture: invalid desktop dimensions")
	}
	if fps <= 0 || fps > 120 || math.IsNaN(fps) {
		return nil, fmt.Errorf("nativecapture: invalid capture FPS")
	}
	life, stop := context.WithCancel(context.Background())
	c := &cpuCapture{rotated: rotation(d.Rotation).oriented(), store: cpustore.NewStore(maxPixels), stop: stop, done: make(chan struct{}), interval: time.Duration(float64(time.Second) / fps)}
	if cursor {
		c.pointer = newPointerStore()
	}
	go c.loop(life, d, size)
	if _, _, e := c.PixelSnapshot(ctx); e != nil {
		c.Close()
		return nil, fmt.Errorf("nativecapture: initial DXGI CPU frame: %w", e)
	}
	return c, nil
}

type cpuCapture struct {
	rotated  bool
	store    *cpustore.Store
	pointer  *pointerStore
	stop     context.CancelFunc
	done     chan struct{}
	once     sync.Once
	mu       sync.Mutex
	stats    desktop.CaptureStats
	raw      desktop.CaptureCallbackStats
	damage   DXGIDamageStats
	interval time.Duration
}

func (c *cpuCapture) Backend() string {
	if c.rotated {
		return "DXGI (rotated full CPU staging, no native dirty hints)"
	}
	return "DXGI (trusted native dirty/move destination CPU staging candidate)"
}
func (c *cpuCapture) Snapshot(ctx context.Context) (frame.Frame, <-chan struct{}, error) {
	return c.store.Snapshot(ctx)
}
func (c *cpuCapture) PixelSnapshot(ctx context.Context) (frame.PixelFrame, <-chan struct{}, error) {
	return c.store.PixelSnapshot(ctx)
}
func (c *cpuCapture) CaptureStats() desktop.CaptureStats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stats
}
func (c *cpuCapture) CaptureCallbackStats() desktop.CaptureCallbackStats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.raw
}
func (c *cpuCapture) NativeDamageStats() DXGIDamageStats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.damage
}
func (c *cpuCapture) Close() error {
	c.once.Do(func() { c.stop(); _ = c.store.Close(); <-c.done })
	return nil
}

type rectNative struct{ Left, Top, Right, Bottom int32 }
type moveNative struct {
	SourceX, SourceY int32
	Destination      rectNative
}
type boxNative struct{ Left, Top, Front, Right, Bottom, Back uint32 }
type mappedSubresourceNative struct {
	Data                 uintptr
	RowPitch, DepthPitch uint32
}
type metadataBuffers struct {
	complete bool
	moves    [maxDXGIRegions]moveNative
	dirty    [maxDXGIRegions]rectNative
}

func rectFromNative(r rectNative) image.Rectangle {
	// Do not use image.Rect, which sorts inverted endpoints and would
	// silently normalize corrupt metadata into a trusted rectangle.
	return image.Rectangle{Min: image.Pt(int(r.Left), int(r.Top)), Max: image.Pt(int(r.Right), int(r.Bottom))}
}
func (m *metadataBuffers) read(dup uintptr, bytes uint32) ([]MoveRect, []image.Rectangle, bool) {
	m.complete = false
	if bytes == 0 || uint64(bytes) > uint64(maxDXGIRegions)*uint64(unsafe.Sizeof(moveNative{})) {
		return nil, nil, false
	}
	// Size and byte counts are independently checked; never iterate past
	// the actual bounded typed buffers even on driver inconsistency.
	var mn, dn uint32
	msize, dsize := unsafe.Sizeof(m.moves), unsafe.Sizeof(m.dirty)
	if e := hr("GetFrameMoveRects", com(dup, 10, msize, uintptr(unsafe.Pointer(&m.moves[0])), uintptr(unsafe.Pointer(&mn)))); e != nil {
		return nil, nil, false
	}
	if e := hr("GetFrameDirtyRects", com(dup, 9, dsize, uintptr(unsafe.Pointer(&m.dirty[0])), uintptr(unsafe.Pointer(&dn)))); e != nil {
		return nil, nil, false
	}
	mwidth, dwidth := uint32(unsafe.Sizeof(moveNative{})), uint32(unsafe.Sizeof(rectNative{}))
	if uintptr(mn) > msize || uintptr(dn) > dsize || mn%mwidth != 0 || dn%dwidth != 0 || uint64(mn)+uint64(dn) > uint64(bytes) {
		return nil, nil, false
	}
	mcount, dcount := int(mn/mwidth), int(dn/dwidth)
	if mcount+dcount > maxDXGIRegions || mcount+dcount == 0 {
		return nil, nil, false
	}
	moves := make([]MoveRect, mcount)
	for i, v := range m.moves[:mcount] {
		moves[i] = MoveRect{Source: image.Pt(int(v.SourceX), int(v.SourceY)), Destination: rectFromNative(v.Destination)}
	}
	dirty := make([]image.Rectangle, dcount)
	for i, v := range m.dirty[:dcount] {
		dirty[i] = rectFromNative(v)
	}
	m.complete = uint64(mn)+uint64(dn) == uint64(bytes)
	return moves, dirty, true
}

type cpuReadback struct {
	patches                   []cpustore.Patch
	full, fallback, reconcile bool
	moves, dirty              int
	motion                    []image.Point
	time                      time.Time
}

func (c *cpuCapture) loop(ctx context.Context, d sc.Display, size image.Point) {
	defer close(c.done)
	defer c.pointer.close()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	fail := func(e error) {
		if ctx.Err() == nil {
			c.store.Fail(e)
		}
	}
	x, e := openDevice(d)
	if e != nil {
		fail(e)
		return
	}
	defer x.close()
	rawSize := x.rotation.rawSize(size)
	stagingDesc := textureDesc{Width: uint32(rawSize.X), Height: uint32(rawSize.Y), Mips: 1, ArraySize: 1, Format: 87, SampleCount: 1, Usage: 3, CPUAccess: 0x20000}
	var staging uintptr
	if e = hr("CreateTexture2D staging", com(x.dev, 5, uintptr(unsafe.Pointer(&stagingDesc)), 0, uintptr(unsafe.Pointer(&staging)))); e != nil {
		fail(e)
		return
	}
	if staging == 0 {
		fail(fmt.Errorf("nativecapture: null CPU staging texture"))
		return
	}
	defer release(staging)
	var baseline damageBaseline
	var metadata metadataBuffers
	for {
		if ctx.Err() != nil {
			return
		}
		r, e := c.readback(ctx, x, staging, size, &metadata, &baseline)
		if e != nil {
			fail(e)
			return
		}
		if len(r.patches) == 0 {
			continue
		}
		// All OS mappings and frame leases have ended before any Go Store
		// publication. Failure stops this duplication generation instead of
		// trusting deltas relative to an uncommitted baseline.
		if r.full {
			e = c.store.PublishOwnedBGRA(r.patches[0].Pix, size.X, size.Y, r.time)
			if e == nil {
				baseline.full(r.time)
			}
		} else {
			e = c.store.PublishPatchesWithMotion(r.patches, r.time, r.motion)
			if e == nil {
				baseline.patch()
			}
		}
		if e != nil {
			fail(e)
			return
		}
		var pixels uint64
		for _, p := range r.patches {
			pixels += uint64(p.Rect.Dx()) * uint64(p.Rect.Dy())
		}
		c.mu.Lock()
		c.stats.Frames++
		c.stats.Last = r.time
		c.damage.CopiedPixels += pixels
		c.raw.DirtyCopiedBytes += pixels * 4
		if r.full {
			c.damage.FullFrames++
			c.raw.DirtyFullFrames++
			if r.fallback {
				c.damage.FallbackFrames++
				c.raw.DirtyFallbackFrames++
			}
			if r.reconcile {
				c.damage.ReconcileFrames++
				c.raw.DirtyReconcileFrames++
			}
		} else {
			c.damage.PatchFrames++
			c.raw.DirtyPatchFrames++
			c.damage.MoveRects += uint64(r.moves)
			c.damage.DirtyRects += uint64(r.dirty)
			c.raw.DirtyPatchRects += uint64(len(r.patches))
		}
		c.mu.Unlock()
		if remaining := c.interval - time.Since(r.time); remaining > 0 {
			t := time.NewTimer(remaining)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
		}
	}
}

func (c *cpuCapture) readback(ctx context.Context, x *device, staging uintptr, size image.Point, metadata *metadataBuffers, baseline *damageBaseline) (out cpuReadback, err error) {
	var info frameInfo
	var resource uintptr
	// Yardparty uses long event waits: fewer spin timeouts on idle desktop.
	// A stop request waits at most one event timeout absent GPU stalls.
	r := com(x.dup, 8, 1000, uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Pointer(&resource)))
	if uint32(r) == 0x887a0027 {
		c.mu.Lock()
		c.damage.Timeouts++
		c.mu.Unlock()
		return out, nil
	}
	if e := hr("AcquireNextFrame", r); e != nil {
		return out, e
	}
	defer func() {
		release(resource)
		if e := hr("ReleaseFrame", com(x.dup, 14)); err == nil && e != nil {
			err = e
		}
	}()
	readPointer(c.pointer, x.dup, info)
	at := time.Now()
	c.mu.Lock()
	c.damage.AcquiredFrames++
	c.raw.Callbacks++
	c.raw.LastCallback = at
	c.mu.Unlock()
	if !baseline.lastFull.IsZero() && info.LastPresent == 0 && info.MetaBytes == 0 {
		c.mu.Lock()
		c.damage.PointerOnly++
		c.stats.Idle++
		c.mu.Unlock()
		return out, nil
	}
	if resource == 0 {
		return out, fmt.Errorf("nativecapture: empty DXGI resource")
	}
	src, e := qi(resource, &textureIID)
	if e != nil {
		return out, e
	}
	defer release(src)
	var desc textureDesc
	com(src, 10, uintptr(unsafe.Pointer(&desc)))
	rawSize := x.rotation.rawSize(size)
	if image.Pt(int(desc.Width), int(desc.Height)) != rawSize || desc.Format != 87 || desc.Mips != 1 || desc.ArraySize != 1 || desc.SampleCount != 1 {
		return out, fmt.Errorf("nativecapture: DXGI desktop texture changed; reopen source")
	}
	full := image.Rectangle{Max: size}
	rects := []image.Rectangle{full}
	out.time = at
	out.full = baseline.needsFull(at) || x.rotation.oriented()
	if out.full && !x.rotation.oriented() && !baseline.lastFull.IsZero() {
		out.reconcile = true
	}
	if !out.full {
		moves, dirty, metaOK := metadata.read(x.dup, info.MetaBytes)
		planned, valid := planDXGIDamage(size, moves, dirty)
		if !metaOK || !valid {
			out.full = true
			out.fallback = true
		} else {
			rects = planned
			out.moves = len(moves)
			out.dirty = len(dirty)
			if metadata.complete && info.Accumulated == 1 && info.Coalesced == 0 && info.Protected == 0 {
				out.motion = dxgiMotionHints(1, moves).Vectors
			}
		}
	}
	if out.full {
		com(x.imm, 47, staging, src)
	} else {
		for _, r := range rects {
			box := boxNative{Left: uint32(r.Min.X), Top: uint32(r.Min.Y), Right: uint32(r.Max.X), Bottom: uint32(r.Max.Y), Back: 1}
			com(x.imm, 46, staging, 0, uintptr(r.Min.X), uintptr(r.Min.Y), 0, src, 0, uintptr(unsafe.Pointer(&box)))
		}
	}
	mapRead := func() (mappedReadback, error) {
		var m mappedSubresourceNative
		if e := hr("Map staging", com(x.imm, 14, staging, 0, 1, 0, uintptr(unsafe.Pointer(&m)))); e != nil {
			c.mu.Lock()
			c.raw.CPUMapErrors++
			c.mu.Unlock()
			return mappedReadback{}, e
		}
		c.mu.Lock()
		c.damage.MapCalls++
		c.raw.CPUMaps++
		c.mu.Unlock()
		mapping := mappedReadback{unmap: func() {
			com(x.imm, 15, staging, 0)
			c.mu.Lock()
			c.damage.UnmapCalls++
			c.raw.CPUUnmaps++
			c.mu.Unlock()
		}}
		stride := int(m.RowPitch)
		if m.Data == 0 || stride < rawSize.X*4 || stride > 1<<24 || int64(stride)*int64(rawSize.Y) > 1<<30 {
			return mapping, fmt.Errorf("nativecapture: invalid DXGI staging layout")
		}
		mapping.bytes = unsafe.Slice((*byte)(unsafe.Pointer(m.Data)), stride*rawSize.Y)
		mapping.stride = stride
		return mapping, nil
	}
	if x.rotation.oriented() {
		out.patches, e = copyRotatedReadback(size, x.rotation, mapRead)
	} else {
		out.patches, e = copyReadback(size, rects, mapRead)
	}
	if e != nil {
		return out, e
	}
	return out, nil
}

var _ CPUStream = (*cpuCapture)(nil)
