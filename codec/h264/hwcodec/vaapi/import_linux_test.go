//go:build linux && (amd64 || arm64)

package vaapi

import (
	"context"
	"image"
	"testing"
	"unsafe"

	"github.com/VaalaCat/go-desktop/frame"
	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

func TestNativeABI(t *testing.T) {
	var d primeDescriptor
	var a attribute
	if unsafe.Sizeof(d) != 312 || unsafe.Offsetof(d.Objects) != 16 || unsafe.Offsetof(d.NumLayers) != 80 || unsafe.Offsetof(d.Layers) != 84 || unsafe.Sizeof(primeLayer{}) != 56 || unsafe.Sizeof(primeObject{}) != 16 || unsafe.Sizeof(a) != 24 || unsafe.Offsetof(a.Value) != 16 {
		t.Fatal("not the 64-bit libva PRIME2 ABI")
	}
}

func source(t *testing.T, mutate func(*frame.DMABufHandle)) (*frame.Surface, *int, *int) {
	t.Helper()
	fd, err := unix.MemfdCreate("test-vaapi", unix.MFD_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	if err = unix.Ftruncate(fd, 64*32*4); err != nil {
		_ = unix.Close(fd)
		t.Fatal(err)
	}
	h := frame.DMABufHandle{FourCC: drmARGB8888, Planes: []frame.DMABufPlane{{FD: fd, Stride: 64 * 4}}}
	if mutate != nil {
		mutate(&h)
	}
	released, waits := new(int), new(int)
	s, err := frame.NewSurface(frame.SurfaceDesc{Kind: frame.SurfaceDMABuf, Format: frame.SurfaceBGRA, Size: image.Pt(64, 32)}, h, func(context.Context) error { *waits++; return nil }, func() { *released++; _ = unix.Close(fd) })
	if err != nil {
		_ = unix.Close(fd)
		t.Fatal(err)
	}
	return s, released, waits
}

func TestImportLease(t *testing.T) {
	s, released, waits := source(t, nil)
	creates, destroys, syncs := 0, 0, 0
	failDestroy := true
	i := &Importer{display: 22, api: api{
		create: func(display uintptr, format, w, h uint32, id *uint32, n uint32, a *attribute, count uint32) int32 {
			creates++
			attrs := unsafe.Slice(a, count)
			if display != 22 || format != vaRGB32 || w != 64 || h != 32 || n != 1 || count != 3 || attrs[0].Value != vaBGRA || attrs[1].Value != vaPrime2 || attrs[2].ValueType != 3 || attrs[2].Value == 0 {
				t.Fatal("incorrect libva call")
			}
			*id = 7
			return 0
		},
		sync: func(display uintptr, id uint32) int32 {
			if display != 22 || id != 7 {
				t.Fatal("wrong sync handle")
			}
			syncs++
			return 0
		},
		destroy: func(display uintptr, id *uint32, n int32) int32 {
			if display != 22 || *id != 7 || n != 1 {
				t.Fatal("wrong destroy handle")
			}
			destroys++
			if failDestroy {
				return -1
			}
			return 0
		},
	}}
	out, err := i.Import(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	if creates != 1 || *waits != 1 || *released != 0 {
		t.Fatal("source ownership lost")
	}
	if err = i.Close(); err == nil {
		t.Fatal("importer closed prematurely")
	}
	if err = out.Use(func(h Handle) error {
		if h.ID != 7 || h.Display != 22 {
			t.Fatal("wrong handle")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err = out.Sync(); err != nil || syncs != 1 {
		t.Fatal(err)
	}
	if err = out.Close(); err == nil || *released != 0 {
		t.Fatal("destroy error discarded source")
	}
	failDestroy = false
	if err = out.Close(); err != nil {
		t.Fatal(err)
	}
	if err = out.Close(); err != nil || *released != 1 || destroys != 2 {
		t.Fatal("wrong release count")
	}
	if err = i.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestImportValidation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*frame.DMABufHandle)
	}{
		{"inverted", func(h *frame.DMABufHandle) { h.YInverted = true }},
		{"modifier", func(h *frame.DMABufHandle) { h.Modifier = 0x00ffffffffffffff }},
		{"stride", func(h *frame.DMABufHandle) { h.Planes[0].Stride = 1 }},
		{"bounds", func(h *frame.DMABufHandle) { h.Planes[0].Offset = 500 }},
		{"format", func(h *frame.DMABufHandle) { h.FourCC = 1 }},
		{"planes", func(h *frame.DMABufHandle) { h.Planes = append(h.Planes, h.Planes[0]) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, released, _ := source(t, tc.mutate)
			i := &Importer{display: 22, api: api{create: func(uintptr, uint32, uint32, uint32, *uint32, uint32, *attribute, uint32) int32 {
				t.Fatal("invalid metadata sent to driver")
				return -1
			}}}
			if _, err := i.Import(context.Background(), s); err == nil {
				t.Fatal("accepted invalid metadata")
			}
			_ = s.Close()
			if *released != 1 {
				t.Fatal("lost source reference")
			}
		})
	}
}

func TestDescriptor(t *testing.T) {
	s, _, _ := source(t, nil)
	defer s.Close()
	err := s.Use(context.Background(), func(d frame.SurfaceDesc, h any) error {
		p, err := descriptor(d, h.(frame.DMABufHandle))
		if err != nil {
			return err
		}
		if p.Width != 64 || p.Height != 32 || p.NumObjects != 1 || p.NumLayers != 1 || p.Objects[0].Size != 8192 || p.Layers[0].Format != drmARGB8888 || p.Layers[0].Pitch[0] != 256 {
			t.Fatal("descriptor mismatch")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestLibvaSymbolsIfInstalled(t *testing.T) {
	// Exercise real dynamic symbol resolution, not a native call on this
	// sentinel. An actual initialized display requires a physical driver.
	lib, err := purego.Dlopen("libva.so.2", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		t.Skip("libva not installed")
	}
	_ = purego.Dlclose(lib)
	i, err := NewImporter(1)
	if err != nil {
		t.Fatal(err)
	}
	if err = i.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestCreateFailureReleasesLease(t *testing.T) {
	s, released, _ := source(t, nil)
	i := &Importer{display: 22, api: api{create: func(uintptr, uint32, uint32, uint32, *uint32, uint32, *attribute, uint32) int32 { return -1 }}}
	if _, err := i.Import(context.Background(), s); err == nil {
		t.Fatal("native failure swallowed")
	}
	_ = s.Close()
	if *released != 1 {
		t.Fatal("source leak")
	}
	if err := i.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestDirectNV12MultipleObjects(t *testing.T) {
	fd, e := unix.MemfdCreate("y", unix.MFD_CLOEXEC)
	if e != nil {
		t.Fatal(e)
	}
	defer unix.Close(fd)
	unix.Ftruncate(fd, 2048)
	uv, e := unix.MemfdCreate("uv", unix.MFD_CLOEXEC)
	if e != nil {
		t.Fatal(e)
	}
	defer unix.Close(uv)
	unix.Ftruncate(uv, 1024)
	d := frame.SurfaceDesc{Kind: frame.SurfaceDMABuf, Format: frame.SurfaceNV12, Size: image.Pt(64, 32)}
	h := frame.DMABufHandle{FourCC: drmNV12, Planes: []frame.DMABufPlane{{FD: fd, Stride: 64}, {FD: uv, Stride: 64}}}
	p, e := descriptor(d, h)
	if e != nil {
		t.Fatal(e)
	}
	if p.NumObjects != 2 || p.Layers[0].Planes != 2 || p.Layers[0].ObjectIndex[1] != 1 || p.Objects[1].Size != 1024 {
		t.Fatalf("bad NV12 descriptor %+v", p)
	}
	h.Modifier = 0x100000000000001
	p, e = descriptor(d, h)
	if e != nil || p.Objects[0].Modifier != h.Modifier || p.Objects[1].Modifier != h.Modifier {
		t.Fatal("modifier lost", e)
	}
	h.Planes[1].Offset = 2048
	if _, e = descriptor(d, h); e == nil {
		t.Fatal("bad plane accepted")
	}
}
func TestOpenRenderDeviceRejectsWrongPath(t *testing.T) {
	if _, e := OpenRenderDevice("/tmp/fixture"); e == nil {
		t.Fatal("not a DRM render node")
	}
}
