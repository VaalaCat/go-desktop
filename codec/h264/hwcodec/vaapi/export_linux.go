//go:build linux && (amd64 || arm64)

package vaapi

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math"
	"sync"
	"syscall"

	"github.com/VaalaCat/go-desktop/frame"
	"github.com/ebitengine/purego"
)

const (
	drmNV12              = 0x3231564e
	exportReadOnly       = 0x0001
	exportComposedLayers = 0x0008
)

type exportAPI struct {
	sync   func(uintptr, uint32) int32
	export func(uintptr, uint32, uint32, uint32, *primeDescriptor) int32
}

var exportLib struct {
	once sync.Once
	api  exportAPI
	err  error
}

func loadExporter() (*exportAPI, error) {
	exportLib.once.Do(func() {
		lib, err := purego.Dlopen("libva.so.2", purego.RTLD_NOW|purego.RTLD_LOCAL)
		if err != nil {
			exportLib.err = err
			return
		}
		for _, sym := range []struct {
			name string
			fn   any
		}{{"vaSyncSurface", &exportLib.api.sync}, {"vaExportSurfaceHandle", &exportLib.api.export}} {
			p, err := purego.Dlsym(lib, sym.name)
			if err != nil {
				exportLib.err = err
				_ = purego.Dlclose(lib)
				return
			}
			purego.RegisterFunc(sym.fn, p)
		}
	})
	return &exportLib.api, exportLib.err
}

// ExportNV12 exports a completed decoder-owned native VA surface read-only
// to a DMA-BUF lease. The caller must pin the native surface/pool against reuse
// until release runs. Ownership of release transfers ONLY when successful.
// The native VA display must remain valid during export. No image is mapped.
func ExportNV12(ctx context.Context, h Handle, size image.Point, device string, release func()) (*frame.Surface, error) {
	a, err := loadExporter()
	if err != nil {
		return nil, fmt.Errorf("vaapi: load exporter: %w", err)
	}
	return exportNV12(ctx, a, h, size, device, release)
}

func closePrimeFDs(d *primeDescriptor) {
	// A successful export owns one FD per object. Initialize unused slots to -1
	// so defensive cleanup handles malformed descriptor counts.
	seen := make(map[int32]struct{}, 4)
	n := min(int(d.NumObjects), len(d.Objects))
	for _, o := range d.Objects[:n] {
		if o.FD < 0 {
			continue
		}
		if _, ok := seen[o.FD]; ok {
			continue
		}
		seen[o.FD] = struct{}{}
		_ = syscall.Close(int(o.FD))
	}
}

func primeNV12(d *primeDescriptor, size image.Point) (frame.DMABufHandle, error) {
	var out frame.DMABufHandle
	if d.Width < uint32(size.X) || d.Height < uint32(size.Y) || d.FourCC != drmNV12 || d.NumObjects == 0 || d.NumObjects > 4 || d.NumLayers != 1 {
		return out, errors.New("vaapi: expected composed NV12 PRIME2 image at negotiated size")
	}
	l := d.Layers[0]
	if l.Format != drmNV12 || l.Planes != 2 {
		return out, errors.New("vaapi: NV12 export requires exactly two composed planes")
	}
	for p := 0; p < 2; p++ {
		if l.ObjectIndex[p] >= d.NumObjects {
			return out, errors.New("vaapi: invalid plane object index")
		}
		o := d.Objects[l.ObjectIndex[p]]
		if o.FD < 0 || o.Size == 0 || l.Pitch[p] == 0 || l.Offset[p] >= o.Size {
			return out, errors.New("vaapi: invalid PRIME2 object/plane")
		}
		if p == 0 {
			out.Modifier = o.Modifier
		} else if o.Modifier != out.Modifier {
			return out, errors.New("vaapi: mixed per-object modifiers unsupported")
		}
		if o.Modifier == 0 {
			h := uint64(size.Y)
			row := uint64(size.X)
			if p == 1 {
				h = (h + 1) / 2
				row = (row + 1) / 2 * 2
			}
			if uint64(l.Pitch[p]) < row || uint64(l.Offset[p])+uint64(l.Pitch[p])*(h-1)+row > uint64(o.Size) {
				return out, errors.New("vaapi: NV12 plane bounds invalid")
			}
		}
		out.Planes = append(out.Planes, frame.DMABufPlane{FD: int(o.FD), Stride: l.Pitch[p], Offset: l.Offset[p]})
	}
	// Invalid/unknown modifier cannot safely be represented to consumers.
	if out.Modifier == 0x00ffffffffffffff || out.Modifier == math.MaxUint64 {
		return out, errors.New("vaapi: unspecified DRM modifier")
	}
	out.FourCC = drmNV12
	return out, nil
}

func exportNV12(ctx context.Context, a *exportAPI, h Handle, size image.Point, device string, release func()) (*frame.Surface, error) {
	if h.Display == 0 || h.ID == math.MaxUint32 || release == nil {
		return nil, errors.New("vaapi: missing native VA surface ownership")
	}
	desc := frame.SurfaceDesc{Kind: frame.SurfaceDMABuf, Format: frame.SurfaceNV12, Size: size, Device: device}
	if err := desc.Validate(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if status := a.sync(h.Display, h.ID); status != 0 {
		return nil, fmt.Errorf("vaapi: vaSyncSurface %#x", status)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var d primeDescriptor
	for j := range d.Objects {
		d.Objects[j].FD = -1
	}
	if status := a.export(h.Display, h.ID, vaPrime2, exportReadOnly|exportComposedLayers, &d); status != 0 {
		// libva transfers FD ownership only on successful export.
		return nil, fmt.Errorf("vaapi: vaExportSurfaceHandle PRIME2 %#x", status)
	}
	for _, o := range d.Objects[:min(int(d.NumObjects), len(d.Objects))] {
		if o.FD >= 0 {
			syscall.CloseOnExec(int(o.FD))
		}
	}
	out, err := primeNV12(&d, size)
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		closePrimeFDs(&d)
		return nil, err
	}
	s, err := frame.NewSurface(desc, out, nil, func() { closePrimeFDs(&d); release() })
	if err != nil {
		closePrimeFDs(&d)
		return nil, err
	}
	return s, nil
}
