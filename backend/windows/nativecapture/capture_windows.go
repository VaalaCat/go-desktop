//go:build windows && (amd64 || arm64)

// Package nativecapture exposes the Desktop Duplication texture path without
// CPU mapping. It is deliberately independent of the standard CPU/input
// provider. Every frame is copied on-GPU to an independently owned shareable
// texture before ReleaseFrame; a completion query fences the copy.
package nativecapture

import (
	"context"
	"fmt"
	"image"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	cpustore "github.com/VaalaCat/go-desktop/internal/framestore"
	sc "github.com/go-mswin/screencapture"
	"golang.org/x/sys/windows"
)

type Options struct {
	IndependentCursor bool
	MaxSurfaces       int // bounded outstanding GPU textures, defaults to three
	StartupTimeout    time.Duration
}
type Provider struct{ o Options }

var captureIDs atomic.Uint64

// SupportsGPUDisplay is a backend availability preflight, not a device
// allocation. For rotation the system shader compiler is mandatory; Open
// additionally verifies the actual adapter, texture layout and render pass.
func SupportsGPUDisplay(d sc.Display) bool {
	r := rotation(d.Rotation)
	return d.Duplicable() && r.valid() && (!r.oriented() || d3dCompile.Find() == nil)
}

func NewProvider(o Options) *Provider {
	if o.MaxSurfaces < 2 {
		o.MaxSurfaces = 3
	}
	if o.MaxSurfaces > 8 {
		o.MaxSurfaces = 8
	}
	if o.StartupTimeout <= 0 {
		o.StartupTimeout = 12 * time.Second
	}
	return &Provider{o: o}
}
func (p *Provider) Capabilities(ctx context.Context) (desktop.Capabilities, error) {
	ds, e := p.ListDisplays(ctx)
	return desktop.Capabilities{Capture: len(ds) > 0, Cursor: p.o.IndependentCursor && len(ds) > 0}, e
}
func (p *Provider) ListDisplays(ctx context.Context) ([]desktop.Display, error) {
	ds, e := sc.Displays(ctx)
	if e != nil {
		return nil, e
	}
	out := make([]desktop.Display, 0, len(ds))
	for _, d := range ds {
		if !SupportsGPUDisplay(d) {
			continue
		}
		b := d.Bounds
		out = append(out, desktop.Display{ID: strconv.FormatUint(d.ID, 10), Name: d.DeviceName, Bounds: image.Rect(b.X, b.Y, b.X+b.W, b.Y+b.H), PixelSize: image.Pt(d.PixelWidth, d.PixelHeight)})
	}
	return out, nil
}
func (p *Provider) Open(ctx context.Context, spec desktop.Spec) (desktop.Desktop, error) {
	if !spec.Target.Empty() {
		return nil, desktop.ErrUnsupportedTarget
	}
	if spec.Virtual || spec.Size != (image.Point{}) {
		return nil, fmt.Errorf("nativecapture: only existing DXGI monitor supported")
	}
	ctx, cancel := context.WithTimeout(ctx, p.o.StartupTimeout)
	defer cancel()
	ds, e := sc.Displays(ctx)
	if e != nil {
		return nil, e
	}
	for _, d := range ds {
		if !d.Duplicable() || !(spec.DisplayID == "" && d.Primary || spec.DisplayID == strconv.FormatUint(d.ID, 10)) {
			continue
		}
		if !SupportsGPUDisplay(d) {
			return nil, fmt.Errorf("nativecapture: GPU rotation unavailable for selected display")
		}
		c := &capture{id: captureIDs.Add(1), rotated: rotation(d.Rotation).oriented(), done: make(chan struct{}), slots: make(chan struct{}, p.o.MaxSurfaces)}
		if p.o.IndependentCursor {
			c.pointer = newPointerStore()
		}
		for i := 0; i < p.o.MaxSurfaces; i++ {
			c.slots <- struct{}{}
		}
		life, stop := context.WithCancel(context.Background())
		c.stop = stop
		go c.pump(life, d)
		for {
			f, ch, e := c.SnapshotSurface(ctx)
			if e == nil {
				f.Close()
				return c, nil
			}
			if ch == nil {
				c.Close()
				return nil, e
			}
			select {
			case <-ctx.Done():
				c.Close()
				return nil, ctx.Err()
			case <-ch:
			}
		}
	}
	return nil, fmt.Errorf("nativecapture: no selected duplicable monitor")
}

type guid struct {
	D1     uint32
	D2, D3 uint16
	D4     [8]byte
}

var (
	factoryIID  = guid{0x770aae78, 0xf26f, 0x4dba, [8]byte{0xa8, 0x29, 0x25, 0x3c, 0x83, 0xd1, 0xb3, 0x87}}
	outputIID   = guid{0x00cddea8, 0x939b, 0x4b83, [8]byte{0xa3, 0x40, 0xa6, 0x85, 0x22, 0x66, 0x66, 0xcc}}
	textureIID  = guid{0x6f15aaf2, 0xd208, 0x4e89, [8]byte{0x9a, 0xb4, 0x48, 0x95, 0x35, 0xd3, 0x4f, 0x9c}}
	resourceIID = guid{0x035f3ab4, 0x482e, 0x4e50, [8]byte{0xb4, 0x1f, 0x8a, 0x7f, 0x8b, 0xd8, 0x96, 0x0b}}
	dxgi        = windows.NewLazySystemDLL("dxgi.dll").NewProc("CreateDXGIFactory1")
	d3d         = windows.NewLazySystemDLL("d3d11.dll").NewProc("D3D11CreateDevice")
)

type outputDesc struct {
	Name        [32]uint16
	Coordinates [4]int32
	Attached    int32
	Rotation    uint32
	Monitor     uintptr
}
type adapterDesc struct {
	Name                                                            [128]uint16
	VendorID, DeviceID, SubSysID, Revision                          uint32
	DedicatedVideoMemory, DedicatedSystemMemory, SharedSystemMemory uint64
	LUIDLow                                                         uint32
	LUIDHigh                                                        int32
	Flags                                                           uint32
}

const (
	d3d11BindShaderResource = 0x8
	d3d11BindRenderTarget   = 0x20
	d3d11ResourceMiscShared = 0x2
)

type textureDesc struct {
	Width, Height, Mips, ArraySize, Format, SampleCount, SampleQuality, Usage, BindFlags, CPUAccess, MiscFlags uint32
}
type frameInfo struct {
	LastPresent, LastMouse             int64
	Accumulated                        uint32
	Coalesced, Protected               int32
	PointerX, PointerY, PointerVisible int32
	MetaBytes, PointerBytes            uint32
}

func method(p uintptr, slot uintptr) uintptr {
	vtable := *(*uintptr)(unsafe.Pointer(p))
	return *(*uintptr)(unsafe.Pointer(vtable + slot*unsafe.Sizeof(uintptr(0))))
}

//go:uintptrescapes
func com(p, slot uintptr, args ...uintptr) uintptr {
	a := append([]uintptr{p}, args...)
	r, _, _ := syscall.SyscallN(method(p, slot), a...)
	return r
}
func release(p uintptr) {
	if p != 0 {
		com(p, 2)
	}
}
func hr(op string, r uintptr) error {
	if int32(r) < 0 {
		return fmt.Errorf("nativecapture: %s HRESULT=0x%08x", op, uint32(r))
	}
	return nil
}
func qi(p uintptr, iid *guid) (uintptr, error) {
	var v uintptr
	r := com(p, 0, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&v)))
	runtime.KeepAlive(iid)
	if e := hr("QueryInterface", r); e != nil {
		return 0, e
	}
	if v == 0 {
		return 0, fmt.Errorf("nativecapture: null COM interface")
	}
	return v, nil
}

type device struct {
	dev, imm, dup, query uintptr
	luid                 uint64
	rotation             rotation
}

func openDevice(d sc.Display) (out *device, err error) {
	if e := dxgi.Find(); e != nil {
		return nil, e
	}
	if e := d3d.Find(); e != nil {
		return nil, e
	}
	var factory, adapter, output uintptr
	r, _, _ := dxgi.Call(uintptr(unsafe.Pointer(&factoryIID)), uintptr(unsafe.Pointer(&factory)))
	if e := hr("CreateDXGIFactory1", r); e != nil {
		return nil, e
	}
	if factory == 0 {
		return nil, fmt.Errorf("nativecapture: null DXGI factory")
	}
	defer release(factory)
	if e := hr("EnumAdapters1", com(factory, 12, uintptr(d.AdapterIndex), uintptr(unsafe.Pointer(&adapter)))); e != nil {
		return nil, e
	}
	if adapter == 0 {
		return nil, fmt.Errorf("nativecapture: null adapter")
	}
	defer release(adapter)
	var ad adapterDesc
	if e := hr("GetDesc1", com(adapter, 10, uintptr(unsafe.Pointer(&ad)))); e != nil {
		return nil, e
	}
	if ad.Flags&2 != 0 {
		return nil, fmt.Errorf("nativecapture: software adapter unavailable for physical GPU surface")
	}
	if e := hr("EnumOutputs", com(adapter, 7, uintptr(d.OutputIndex), uintptr(unsafe.Pointer(&output)))); e != nil {
		return nil, e
	}
	if output == 0 {
		return nil, fmt.Errorf("nativecapture: null output")
	}
	defer release(output)
	var desc outputDesc
	if e := hr("GetDesc", com(output, 7, uintptr(unsafe.Pointer(&desc)))); e != nil {
		return nil, e
	}
	if desc.Monitor != uintptr(d.ID) || desc.Attached == 0 {
		return nil, fmt.Errorf("nativecapture: monitor changed during enumeration")
	}
	o, e := qi(output, &outputIID)
	if e != nil {
		return nil, e
	}
	defer release(o)
	visible := image.Pt(d.PixelWidth, d.PixelHeight)
	orient := rotation(desc.Rotation)
	if !orient.valid() || !rotation(d.Rotation).valid() || rotation(d.Rotation).oriented() != orient.oriented() || orient.oriented() && rotation(d.Rotation) != orient || int(desc.Coordinates[2]-desc.Coordinates[0]) != visible.X || int(desc.Coordinates[3]-desc.Coordinates[1]) != visible.Y {
		return nil, fmt.Errorf("nativecapture: output orientation or dimensions changed; reopen source")
	}
	x := &device{luid: uint64(uint32(ad.LUIDHigh))<<32 | uint64(ad.LUIDLow), rotation: orient}
	defer func() {
		if err != nil {
			x.close()
		}
	}()
	var feature uint32
	// Explicit adapter mandates D3D_DRIVER_TYPE_UNKNOWN. BGRA support, no
	// D3D11_CREATE_DEVICE_SINGLETHREADED because COM refs escape worker.
	r, _, _ = d3d.Call(adapter, 0, 0, 0x20, 0, 0, 7, uintptr(unsafe.Pointer(&x.dev)), uintptr(unsafe.Pointer(&feature)), uintptr(unsafe.Pointer(&x.imm)))
	if e = hr("D3D11CreateDevice", r); e != nil {
		return nil, e
	}
	if x.dev == 0 || x.imm == 0 {
		return nil, fmt.Errorf("nativecapture: null device/context")
	}
	r = com(o, 22, x.dev, uintptr(unsafe.Pointer(&x.dup)))
	if e = hr("DuplicateOutput", r); e != nil {
		switch uint32(r) {
		case 0x80070005, 0x887a002b: // E_ACCESSDENIED, DXGI_ERROR_ACCESS_DENIED
			e = fmt.Errorf("%w: %w", e, desktop.ErrPermissionRequired)
		}
		return nil, e
	}
	if x.dup == 0 {
		return nil, fmt.Errorf("nativecapture: null duplication")
	}
	// D3D11_QUERY_DESC{Query=D3D11_QUERY_EVENT,MiscFlags=0}.
	q := [2]uint32{}
	if e = hr("CreateQuery", com(x.dev, 24, uintptr(unsafe.Pointer(&q)), uintptr(unsafe.Pointer(&x.query)))); e != nil {
		return nil, e
	}
	if x.query == 0 {
		return nil, fmt.Errorf("nativecapture: null completion query")
	}
	return x, nil
}
func (x *device) close() { release(x.query); release(x.dup); release(x.imm); release(x.dev) }

type capture struct {
	id           uint64
	rotated      bool
	store        frame.SurfaceStore
	pointer      *pointerStore
	stop         context.CancelFunc
	done         chan struct{}
	slots        chan struct{}
	mu           sync.Mutex
	closed       bool
	err          error
	stats        desktop.CaptureStats
	raw          desktop.CaptureCallbackStats
	cpuMu        sync.Mutex
	cpu          frame.PixelFrame
	cpuStore     *cpustore.Store
	cpuBaseline  damageBaseline
	metadata     metadataBuffers
	trustDamage  bool
	readback     lazyReadback
	lastObserved uint64
	once         sync.Once
}

func (c *capture) fail(e error) {
	c.mu.Lock()
	if c.err == nil {
		c.err = e
	}
	c.mu.Unlock()
	_ = c.store.Close()
}
func (c *capture) Backend() string {
	if c.rotated {
		return "DXGI Desktop Duplication (GPU rotation render pass, lazy explicit CPU readback)"
	}
	return "DXGI Desktop Duplication (GPU CopyResource, lazy explicit CPU readback)"
}
func (c *capture) CaptureStats() desktop.CaptureStats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stats
}
func (c *capture) Snapshot(ctx context.Context) (frame.Frame, <-chan struct{}, error) {
	p, f, ch, e := c.VisualSnapshot(ctx)
	f.Close()
	if e != nil {
		return frame.Frame{}, ch, e
	}
	return p.Materialize(), ch, nil
}
func (c *capture) SnapshotSurface(ctx context.Context) (frame.SurfaceFrame, <-chan struct{}, error) {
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
func (c *capture) Close() error {
	c.once.Do(func() {
		c.mu.Lock()
		c.closed = true
		c.mu.Unlock()
		c.stop()
		_ = c.store.Close()
		<-c.done
		c.cpuMu.Lock()
		c.readback.close()
		c.cpu = frame.PixelFrame{}
		if c.cpuStore != nil {
			c.cpuStore.Close()
			c.cpuStore = nil
		}
		c.cpuMu.Unlock()
	})
	return nil
}
func (c *capture) pump(ctx context.Context, d sc.Display) {
	defer close(c.done)
	defer c.pointer.close()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	x, e := openDevice(d)
	if e != nil {
		c.fail(e)
		return
	}
	defer x.close()
	size := image.Pt(d.PixelWidth, d.PixelHeight)
	if size.X <= 0 || size.Y <= 0 || size.X > 65535 || size.Y > 65535 || int64(size.X)*int64(size.Y) > frame.DefaultMaxPixels {
		c.fail(fmt.Errorf("nativecapture: invalid native output size"))
		return
	}
	var rotator *gpuRotator
	if x.rotation.oriented() {
		rotator, e = newGPURotator(x.dev, size, x.rotation)
		if e != nil {
			c.fail(e)
			return
		}
		defer rotator.close()
	}
	// Rotated duplication coordinates have not been validated for dirty
	// metadata. Keep full explicit CPU readback there.
	c.trustDamage = !x.rotation.oriented()
	seq := uint64(0)
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.slots:
		}
		f, e := c.acquire(ctx, x, size, seq+1, rotator)
		if f.Surface == nil {
			c.slots <- struct{}{}
		}
		if e != nil {
			f.Close()
			if ctx.Err() == nil {
				c.fail(e)
			}
			return
		}
		if f.Surface == nil {
			continue
		}
		seq++
		c.mu.Lock()
		if c.stats.Frames > c.lastObserved {
			c.stats.Superseded++
		}
		c.stats.Frames = seq
		c.stats.Last = f.Time
		c.mu.Unlock()
		e = c.store.Publish(f)
		f.Close()
		if e != nil {
			return
		}
	}
}
func (c *capture) acquire(ctx context.Context, x *device, size image.Point, seq uint64, rotator *gpuRotator) (f frame.SurfaceFrame, err error) {
	var info frameInfo
	var resource uintptr
	r := com(x.dup, 8, 100, uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Pointer(&resource))) // bounded native event wait
	if uint32(r) == 0x887a0027 {
		return f, nil
	} // DXGI_ERROR_WAIT_TIMEOUT
	if e := hr("AcquireNextFrame", r); e != nil {
		return f, e
	}
	defer func() {
		release(resource)
		if e := hr("ReleaseFrame", com(x.dup, 14)); err == nil && e != nil {
			err = e
		}
	}()
	readPointer(c.pointer, x.dup, info)
	if seq > 1 && info.LastPresent == 0 && info.MetaBytes == 0 {
		c.mu.Lock()
		c.stats.Idle++
		c.mu.Unlock()
		return f, nil
	}
	if resource == 0 {
		return f, fmt.Errorf("nativecapture: empty resource")
	}
	src, e := qi(resource, &textureIID)
	if e != nil {
		return f, e
	}
	defer release(src)
	var desc textureDesc
	com(src, 10, uintptr(unsafe.Pointer(&desc)))
	if image.Pt(int(desc.Width), int(desc.Height)) != x.rotation.rawSize(size) || desc.Format != 87 || desc.Mips != 1 || desc.ArraySize != 1 || desc.SampleCount != 1 {
		return f, fmt.Errorf("nativecapture: unsupported desktop texture layout")
	}
	// Shader-resource alone is not a legal video processor input binding.
	// Preserve shader sampling for host renderers and add render-target so
	// the same shared GPU texture can enter Media Foundation's native VPP.
	texture := textureDesc{Width: uint32(size.X), Height: uint32(size.Y), Mips: 1, ArraySize: 1, Format: 87, SampleCount: 1, BindFlags: d3d11BindShaderResource | d3d11BindRenderTarget, MiscFlags: d3d11ResourceMiscShared} // GPU default + shader-resource + render-target + shared
	var dst uintptr
	if e = hr("CreateTexture2D", com(x.dev, 5, uintptr(unsafe.Pointer(&texture)), 0, uintptr(unsafe.Pointer(&dst)))); e != nil {
		return f, e
	}
	if dst == 0 {
		return f, fmt.Errorf("nativecapture: null GPU texture")
	}
	keep := false
	defer func() {
		if !keep {
			release(dst)
		}
	}()
	res, e := qi(dst, &resourceIID)
	if e != nil {
		return f, e
	}
	defer release(res)
	var shared uintptr
	if e = hr("GetSharedHandle", com(res, 8, uintptr(unsafe.Pointer(&shared)))); e != nil {
		return f, e
	}
	if shared == 0 {
		return f, fmt.Errorf("nativecapture: null DXGI shared handle")
	}
	if rotator != nil {
		if e = rotator.draw(x.dev, x.imm, src, dst); e != nil {
			return f, e
		}
	} else {
		com(x.imm, 47, dst, src)
	} // GPU-only copy/render; never Map or staging.
	com(x.imm, 28, x.query) // End(query)
	deadline := time.Now().Add(3 * time.Second)
	for {
		var completed uint32
		r = com(x.imm, 29, x.query, uintptr(unsafe.Pointer(&completed)), 4, 0)
		if e = hr("GetData completion", r); e != nil {
			return f, e
		}
		if r == 0 && completed != 0 {
			break
		}
		if time.Now().After(deadline) {
			return f, fmt.Errorf("nativecapture: GPU completion deadline exceeded")
		}
		time.Sleep(time.Millisecond)
	}
	if e = ctx.Err(); e != nil {
		return f, e
	}
	evidence := frame.D3D11CaptureEvidence{CaptureID: c.id, Sequence: seq}
	if c.trustDamage && seq > 1 {
		// Read and validate metadata while the duplication frame is held.
		// CPU patch hints remain independently conservative and bounded.
		moves, dirty, valid := c.metadata.read(x.dup, info.MetaBytes)
		if valid {
			if regions, ok := planDXGIDamage(size, moves, dirty); ok {
				f.DamageBase = seq - 1
				f.Damage = regions
				if info.Accumulated == 1 && info.Coalesced == 0 && info.Protected == 0 {
					f.Motion = dxgiMotionHints(seq-1, moves)
				}
			}
			if c.metadata.complete && info.Accumulated == 1 && info.Coalesced == 0 && info.Protected == 0 && info.LastPresent != 0 {
				evidence.DirtyPixels, evidence.DirtyOnly = denseDirtyCoverage(size, moves, dirty)
			}
		}
	}
	com(x.dev, 1) // independent device lifetime for renderer's lease
	lease, e := frame.NewSurface(frame.SurfaceDesc{Kind: frame.SurfaceD3D11Texture, Format: frame.SurfaceBGRA, Size: size, Device: fmt.Sprintf("D3D11-adapter-luid-%016x", x.luid)}, frame.D3D11TextureHandle{Device: x.dev, Texture: dst, SharedHandle: shared, AdapterLUID: x.luid, Capture: evidence}, nil, func() { release(dst); release(x.dev); c.slots <- struct{}{} })
	if e != nil {
		release(x.dev)
		return frame.SurfaceFrame{}, e
	}
	keep = true
	f.Surface, f.Sequence, f.Time = lease, seq, time.Now()
	return f, nil
}

var _ desktop.Provider = (*Provider)(nil)
var _ desktop.Desktop = (*capture)(nil)
var _ frame.SurfaceSource = (*capture)(nil)
