//go:build linux && (amd64 || arm64)

// Package vaapi imports immutable Linux DMA-BUF leases into an externally
// managed, initialized VA display. It does not implement an H.264 codec.
package vaapi

import (
	"context"
	"errors"
	"fmt"
	"math"
	"runtime"
	"sync"
	"unsafe"

	"github.com/VaalaCat/go-desktop/frame"
	"github.com/ebitengine/purego"
)

const (
	drmARGB8888 = 0x34325241
	drmXRGB8888 = 0x34325258
	vaBGRA      = 0x41524742
	vaBGRX      = 0x58524742
	vaRGB32     = 0x00020000
	vaPrime2    = 0x40000000
)

type primeObject struct {
	FD       int32
	Size     uint32
	Modifier uint64
}
type primeLayer struct {
	Format, Planes             uint32
	ObjectIndex, Offset, Pitch [4]uint32
}
type primeDescriptor struct {
	FourCC, Width, Height, NumObjects uint32
	Objects                           [4]primeObject
	NumLayers                         uint32
	Layers                            [4]primeLayer
}
type attribute struct {
	Type      int32
	Flags     uint32
	ValueType int32
	_pad      uint32
	Value     uintptr
}
type api struct {
	create  func(uintptr, uint32, uint32, uint32, *uint32, uint32, *attribute, uint32) int32
	destroy func(uintptr, *uint32, int32) int32
	sync    func(uintptr, uint32) int32
}

// Importer holds the dynamic libva binding and borrows an initialized
// VADisplay from its caller. Keep that display alive until Close succeeds.
// It does not open a DRM node or select a GPU behind the caller's back.
type Importer struct {
	mu               sync.Mutex
	display, library uintptr
	api              api
	active           int
	closed           bool
}

// NewImporter takes an already initialized native VADisplay on the intended
// device. The caller must ensure the display remains valid and coordinate
// external VA operations with the codec/renderer owning that display.
func NewImporter(display uintptr) (*Importer, error) {
	if display == 0 {
		return nil, errors.New("vaapi: missing initialized VADisplay")
	}
	lib, err := purego.Dlopen("libva.so.2", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return nil, fmt.Errorf("vaapi: load libva.so.2: %w", err)
	}
	i := &Importer{display: display, library: lib}
	for _, binding := range []struct {
		name string
		fn   any
	}{
		{"vaCreateSurfaces", &i.api.create}, {"vaDestroySurfaces", &i.api.destroy}, {"vaSyncSurface", &i.api.sync},
	} {
		address, err := purego.Dlsym(lib, binding.name)
		if err != nil {
			_ = purego.Dlclose(lib)
			return nil, fmt.Errorf("vaapi: resolve %s: %w", binding.name, err)
		}
		purego.RegisterFunc(binding.fn, address)
	}
	return i, nil
}

func descriptor(d frame.SurfaceDesc, h frame.DMABufHandle) (primeDescriptor, error) {
	var out primeDescriptor
	l, err := layout(d, h)
	if err != nil {
		return out, err
	}
	if len(l.objects) == 0 || len(l.objects) > len(out.Objects) {
		return out, frame.ErrSurfaceUnavailable
	}
	switch h.FourCC {
	case drmARGB8888:
		out.FourCC = vaBGRA
	case drmXRGB8888:
		out.FourCC = vaBGRX
	case drmNV12:
		out.FourCC = drmNV12
	default:
		return out, frame.ErrSurfaceUnavailable
	}
	out.Width, out.Height = uint32(d.Size.X), uint32(d.Size.Y)
	out.NumObjects, out.NumLayers = uint32(len(l.objects)), 1
	out.Layers[0] = primeLayer{Format: h.FourCC, Planes: l.planes}
	for j, o := range l.objects {
		if o.fd < 0 || o.fd > math.MaxInt32 {
			return primeDescriptor{}, frame.ErrSurfaceUnavailable
		}
		out.Objects[j] = primeObject{FD: int32(o.fd), Size: uint32(o.size), Modifier: l.modifier}
	}
	for j := 0; j < int(l.planes); j++ {
		out.Layers[0].ObjectIndex[j] = uint32(l.objectIndex[j])
		out.Layers[0].Pitch[j] = uint32(l.strides[j])
		out.Layers[0].Offset[j] = uint32(l.planeOffset[j])
	}
	return out, nil
}

// Handle is borrowed for Imported.Use. It is local to the VADisplay.
type Handle struct {
	Display uintptr
	ID      uint32
}
type Imported struct {
	mu     sync.Mutex
	owner  *Importer
	id     uint32
	source *frame.Surface
}

// Import waits for producer synchronization, then creates a VA surface
// referencing the DMA-BUF object. No image map, upload, or pixel copy is
// performed by this adapter. The caller must check driver support.
func (i *Importer) Import(ctx context.Context, source *frame.Surface) (*Imported, error) {
	lease, err := source.Retain()
	if err != nil {
		return nil, err
	}
	var result *Imported
	err = lease.Use(ctx, func(d frame.SurfaceDesc, native any) error {
		h, ok := native.(frame.DMABufHandle)
		if !ok {
			return errors.New("vaapi: expected frame.DMABufHandle")
		}
		desc, err := descriptor(d, h)
		if err != nil {
			return err
		}
		var pin runtime.Pinner
		pin.Pin(&desc)
		defer pin.Unpin()
		attrs := []attribute{
			{Type: 1, Flags: 2, ValueType: 1, Value: uintptr(desc.FourCC)},
			{Type: 6, Flags: 2, ValueType: 1, Value: vaPrime2},
			{Type: 7, Flags: 2, ValueType: 3, Value: uintptr(unsafe.Pointer(&desc))},
		}
		i.mu.Lock()
		defer i.mu.Unlock()
		if i.closed {
			return frame.ErrSurfaceReleased
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		id := uint32(math.MaxUint32)
		rtFormat := uint32(vaRGB32)
		if d.Format == frame.SurfaceNV12 {
			rtFormat = 1 /* VA_RT_FORMAT_YUV420 */
		}
		status := i.api.create(i.display, rtFormat, desc.Width, desc.Height, &id, 1, &attrs[0], uint32(len(attrs)))
		runtime.KeepAlive(&desc)
		if status != 0 {
			return fmt.Errorf("vaapi: vaCreateSurfaces PRIME2 status %#x", status)
		}
		if id == math.MaxUint32 {
			return errors.New("vaapi: driver reported invalid surface")
		}
		result = &Imported{owner: i, id: id, source: lease}
		i.active++
		return nil
	})
	if err != nil {
		_ = lease.Close()
		return nil, err
	}
	return result, nil
}

// Use borrows the imported VA surface through fn. Keep Imported alive until
// asynchronous GPU accesses have finished. Treat the image as read-only.
func (s *Imported) Use(fn func(Handle) error) error {
	if fn == nil {
		return errors.New("vaapi: missing consumer")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.source == nil {
		return frame.ErrSurfaceReleased
	}
	return fn(Handle{Display: s.owner.display, ID: s.id})
}

// Sync waits for VA work on this surface. Native driver synchronization
// may block. External GPU consumers must also synchronize their own work.
func (s *Imported) Sync() error {
	return s.Use(func(h Handle) error {
		if status := s.owner.api.sync(h.Display, h.ID); status != 0 {
			return fmt.Errorf("vaapi: vaSyncSurface status %#x", status)
		}
		return nil
	})
}

// Close destroys the VA surface, then releases its source lease. Call only
// after all GPU access is complete. A native destroy error preserves both
// resources so the caller can address pending work and retry.
func (s *Imported) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	if s.source == nil {
		s.mu.Unlock()
		return nil
	}
	i := s.owner
	i.mu.Lock()
	if status := i.api.destroy(i.display, &s.id, 1); status != 0 {
		i.mu.Unlock()
		s.mu.Unlock()
		return fmt.Errorf("vaapi: vaDestroySurfaces status %#x", status)
	}
	i.active--
	i.mu.Unlock()
	lease := s.source
	s.source = nil
	s.mu.Unlock()
	return lease.Close()
}

// Close unloads libva only after every imported surface has closed. It does
// not terminate the caller's VADisplay.
func (i *Importer) Close() error {
	if i == nil {
		return nil
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.closed {
		return nil
	}
	if i.active != 0 {
		return errors.New("vaapi: imported surfaces still active")
	}
	if i.library != 0 {
		if err := purego.Dlclose(i.library); err != nil {
			return err
		}
	}
	i.closed = true
	return nil
}
