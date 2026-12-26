//go:build linux && (amd64 || arm64)

package vaapi

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math"
	"runtime"
	"sync"
	"unsafe"

	"github.com/VaalaCat/go-desktop/frame"
	"github.com/ebitengine/purego"
)

// ABI declarations from libva 2.23 va.h/va_vpp.h (MIT, Intel).
// Pointer fields are uintptr to avoid retaining Go pointers in driver memory;
// actual rectangle storage is pinned through vaEndPicture.
type vaRectangle struct {
	X, Y          int16
	Width, Height uint16
}
type procPipeline struct {
	Surface                                             uint32
	_                                                   uint32
	SurfaceRegion                                       uintptr
	SurfaceColor                                        uint32
	_                                                   uint32
	OutputRegion                                        uintptr
	Background, OutputColor, PipelineFlags, FilterFlags uint32
	Filters                                             uintptr
	NumFilters                                          uint32
	_                                                   uint32
	Forward                                             uintptr
	NumForward                                          uint32
	_                                                   uint32
	Backward                                            uintptr
	NumBackward, Rotation                               uint32
	Blend                                               uintptr
	Mirror                                              uint32
	_                                                   uint32
	Additional                                          uintptr
	NumAdditional, InputFlags, OutputFlags              uint32
	InputColor, OutputColorProps                        [8]byte
	Processing                                          uint32
	HDR                                                 uintptr
	Reserved                                            [16]uint32
}

var _ [224 - unsafe.Sizeof(procPipeline{})]byte
var _ [unsafe.Sizeof(procPipeline{}) - 224]byte

type vppAPI struct {
	createConfig   func(uintptr, int32, int32, uintptr, int32, *uint32) int32
	destroyConfig  func(uintptr, uint32) int32
	createContext  func(uintptr, uint32, int32, int32, int32, *uint32, int32, *uint32) int32
	destroyContext func(uintptr, uint32) int32
	createBuffer   func(uintptr, uint32, int32, uint32, uint32, unsafe.Pointer, *uint32) int32
	destroyBuffer  func(uintptr, uint32) int32
	begin          func(uintptr, uint32, uint32) int32
	render         func(uintptr, uint32, *uint32, int32) int32
	end            func(uintptr, uint32) int32
}

func bindVPP(lib uintptr) (a vppAPI, err error) {
	for _, b := range []struct {
		name string
		fn   any
	}{{"vaCreateConfig", &a.createConfig}, {"vaDestroyConfig", &a.destroyConfig}, {"vaCreateContext", &a.createContext}, {"vaDestroyContext", &a.destroyContext}, {"vaCreateBuffer", &a.createBuffer}, {"vaDestroyBuffer", &a.destroyBuffer}, {"vaBeginPicture", &a.begin}, {"vaRenderPicture", &a.render}, {"vaEndPicture", &a.end}} {
		p, e := purego.Dlsym(lib, b.name)
		if e != nil {
			return a, e
		}
		purego.RegisterFunc(b.fn, p)
	}
	return a, nil
}
func vaStatus(op string, status int32) error {
	if status != 0 {
		return fmt.Errorf("vaapi: %s status %#x", op, status)
	}
	return nil
}

// Processor converts/crops a DMA-BUF image to NV12 using VA VideoProc. It
// owns a small reusable output pool; callers hold exported read-only leases.
type Processor struct {
	mu               sync.Mutex
	d                *RenderDevice
	api              vppAPI
	exporter         exportAPI
	size             image.Point
	config, ctx      uint32
	ids              []uint32
	busy             []bool
	poisoned, closed bool
	stuck            []*Imported
}

func (d *RenderDevice) NewProcessor(size image.Point, slots int) (*Processor, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil, frame.ErrSurfaceReleased
	}
	if size.X < 2 || size.Y < 2 || size.X%2 != 0 || size.Y%2 != 0 || size.X > 65535 || size.Y > 65535 || int64(size.X)*int64(size.Y) > frame.DefaultMaxPixels || slots < 1 || slots > 8 {
		return nil, fmt.Errorf("vaapi: invalid VPP pool")
	}
	a, e := bindVPP(d.va)
	if e != nil {
		return nil, e
	}
	return d.newProcessor(size, slots, a, exportAPI{})
}
func (d *RenderDevice) newProcessor(size image.Point, slots int, a vppAPI, ex exportAPI) (*Processor, error) {
	p := &Processor{d: d, api: a, exporter: ex, size: size, config: math.MaxUint32, ctx: math.MaxUint32, ids: make([]uint32, slots), busy: make([]bool, slots)}
	for j := range p.ids {
		p.ids[j] = math.MaxUint32
	}
	if e := vaStatus("vaCreateConfig VideoProc", a.createConfig(d.display, -1, 10, 0, 0, &p.config)); e != nil {
		return nil, e
	}
	attr := attribute{Type: 1, Flags: 2, ValueType: 1, Value: drmNV12}
	if e := vaStatus("vaCreateSurfaces NV12", d.importer.api.create(d.display, 1, uint32(size.X), uint32(size.Y), &p.ids[0], uint32(slots), &attr, 1)); e != nil {
		_ = a.destroyConfig(d.display, p.config)
		return nil, e
	}
	if e := vaStatus("vaCreateContext VideoProc", a.createContext(d.display, p.config, int32(size.X), int32(size.Y), 1, &p.ids[0], int32(slots), &p.ctx)); e != nil {
		_ = d.importer.api.destroy(d.display, &p.ids[0], int32(slots))
		_ = a.destroyConfig(d.display, p.config)
		return nil, e
	}
	d.processors++
	return p, nil
}

// ErrPoolBusy means every output lease is currently retained. No allocation
// spill or CPU fallback occurs; the caller may skip/coalesce the next frame.
var ErrPoolBusy = errors.New("vaapi: VPP output pool busy")

// Convert performs synchronized GPU-only crop/scale/color conversion and
// exports the result as NV12. roi is in source pixels. The full image is used
// if roi is empty. Native surface failure is surfaced, never CPU fallback.
func (p *Processor) processLocked(ctx context.Context, source *frame.Surface, roi image.Rectangle, visible image.Point) (int, error) {
	if visible.X < 1 || visible.Y < 1 || visible.X > p.size.X || visible.Y > p.size.Y {
		return -1, frame.ErrSurfaceUnavailable
	}
	if p.closed || p.poisoned {
		return -1, frame.ErrSurfaceUnavailable
	}
	desc, e := source.Desc()
	if e != nil {
		return -1, e
	}
	bounds := image.Rectangle{Max: desc.Size}
	if roi.Empty() {
		roi = bounds
	}
	if !roi.In(bounds) || roi.Min.X < 0 || roi.Min.Y < 0 || roi.Min.X > math.MaxInt16 || roi.Min.Y > math.MaxInt16 {
		return -1, fmt.Errorf("vaapi: invalid VPP crop")
	}
	slot := -1
	for i, b := range p.busy {
		if !b {
			slot = i
			break
		}
	}
	if slot < 0 {
		return -1, ErrPoolBusy
	}
	in, e := p.d.Import(ctx, source)
	if e != nil {
		return -1, e
	}
	target := p.ids[slot]
	submitted := false
	e = in.Use(func(h Handle) error {
		sr := vaRectangle{X: int16(roi.Min.X), Y: int16(roi.Min.Y), Width: uint16(roi.Dx()), Height: uint16(roi.Dy())}
		dst := vaRectangle{Width: uint16(visible.X), Height: uint16(visible.Y)}
		var pin runtime.Pinner
		pin.Pin(&sr)
		pin.Pin(&dst)
		defer pin.Unpin()
		params := procPipeline{Surface: h.ID, SurfaceRegion: uintptr(unsafe.Pointer(&sr)), OutputRegion: uintptr(unsafe.Pointer(&dst)), OutputColor: 2}
		if visible != p.size {
			params.Background = 0xff000000
		}
		if desc.Format == frame.SurfaceNV12 {
			params.SurfaceColor = 2
		}
		// VA_SOURCE_RANGE_FULL=2, REDUCED=1; desktop BGRA is full range.
		params.InputColor[1] = 2
		params.OutputColorProps[1] = 1
		if desc.Format == frame.SurfaceNV12 {
			params.InputColor[1] = 0
		}
		b := uint32(math.MaxUint32)
		if err := vaStatus("vaCreateBuffer VideoProc", p.api.createBuffer(h.Display, p.ctx, 41, uint32(unsafe.Sizeof(params)), 1, unsafe.Pointer(&params), &b)); err != nil {
			return err
		}
		defer p.api.destroyBuffer(h.Display, b)
		if err := vaStatus("vaBeginPicture VideoProc", p.api.begin(h.Display, p.ctx, target)); err != nil {
			return err
		}
		submitted = true
		err := vaStatus("vaRenderPicture VideoProc", p.api.render(h.Display, p.ctx, &b, 1))
		endErr := vaStatus("vaEndPicture VideoProc", p.api.end(h.Display, p.ctx))
		runtime.KeepAlive(&params)
		runtime.KeepAlive(&sr)
		runtime.KeepAlive(&dst)
		return errors.Join(err, endErr)
	})
	if e != nil {
		if submitted && p.d.importer.api.sync(p.d.display, target) != 0 {
			p.poisoned = true
			p.stuck = append(p.stuck, in)
			return -1, e
		}
		return -1, errors.Join(e, in.Close())
	}
	if st := p.d.importer.api.sync(p.d.display, target); st != 0 {
		p.poisoned = true
		p.stuck = append(p.stuck, in)
		return -1, vaStatus("vaSyncSurface VPP", st)
	}
	if e = in.Close(); e != nil {
		p.poisoned = true
		p.stuck = append(p.stuck, in)
		return -1, e
	}
	p.busy[slot] = true
	return slot, nil
}

// Convert exports a leased NV12 result.
func (p *Processor) Convert(ctx context.Context, source *frame.Surface, roi image.Rectangle) (*frame.Surface, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.exporter.export == nil {
		a, e := loadExporter()
		if e != nil {
			return nil, e
		}
		p.exporter = *a
	}
	slot, e := p.processLocked(ctx, source, roi, p.size)
	if e != nil {
		return nil, e
	}
	target := p.ids[slot]

	// Export synchronizes ownership and uses PRIME2. Completion of the GPU
	// operation above allows the import to be freed before output is consumed.
	out, e := exportNV12(ctx, &p.exporter, Handle{Display: p.d.display, ID: target}, p.size, p.d.node, func() { p.mu.Lock(); p.busy[slot] = false; p.mu.Unlock() })
	if e != nil {
		p.busy[slot] = false
		return nil, e
	}
	return out, nil
}

// Process lends the NV12 target directly on the same VA display to a
// synchronous encoder. It never exports or imports the processed image.
func (p *Processor) Process(ctx context.Context, source *frame.Surface, roi image.Rectangle, visible image.Point, consume func(Handle) error) error {
	if consume == nil {
		return frame.ErrSurfaceUnavailable
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	slot, err := p.processLocked(ctx, source, roi, visible)
	if err != nil {
		return err
	}
	target := p.ids[slot]
	err = consume(Handle{Display: p.d.display, ID: target})
	if err != nil {
		if st := p.d.importer.api.sync(p.d.display, target); st != 0 {
			p.poisoned = true
			err = errors.Join(err, vaStatus("sync failed encode target", st))
		}
	}
	p.busy[slot] = false
	return err
}
func (p *Processor) Close() error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	for _, b := range p.busy {
		if b {
			return errors.New("vaapi: VPP output lease still active")
		}
	}
	for _, id := range p.ids {
		if e := vaStatus("vaSyncSurface before close", p.d.importer.api.sync(p.d.display, id)); e != nil {
			return e
		}
	}
	for _, in := range p.stuck {
		if e := in.Close(); e != nil {
			return e
		}
	}
	p.stuck = nil
	if p.ctx != math.MaxUint32 {
		if e := vaStatus("vaDestroyContext", p.api.destroyContext(p.d.display, p.ctx)); e != nil {
			return e
		}
		p.ctx = math.MaxUint32
	}
	if len(p.ids) > 0 {
		if e := vaStatus("vaDestroySurfaces", p.d.importer.api.destroy(p.d.display, &p.ids[0], int32(len(p.ids)))); e != nil {
			return e
		}
		p.ids = nil
	}
	if p.config != math.MaxUint32 {
		if e := vaStatus("vaDestroyConfig", p.api.destroyConfig(p.d.display, p.config)); e != nil {
			return e
		}
		p.config = math.MaxUint32
	}
	p.closed = true
	p.d.mu.Lock()
	p.d.processors--
	p.d.mu.Unlock()
	return nil
}
