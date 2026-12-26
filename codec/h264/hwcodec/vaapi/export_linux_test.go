//go:build linux && (amd64 || arm64)

package vaapi

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"os"
	"testing"
	"time"
	"unsafe"

	"github.com/VaalaCat/go-desktop/frame"
	"github.com/shibukawa/hwmediacodec/mediaformat/annexb"
	"golang.org/x/sys/unix"
)

func fakePrime(t *testing.T) (primeDescriptor, int) {
	t.Helper()
	fd, err := unix.MemfdCreate("va-decode-lease", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err = unix.Ftruncate(fd, 4096); err != nil {
		t.Fatal(err)
	}
	d := primeDescriptor{FourCC: drmNV12, Width: 64, Height: 32, NumObjects: 1, NumLayers: 1}
	d.Objects[0] = primeObject{FD: int32(fd), Size: 4096}
	d.Layers[0] = primeLayer{Format: drmNV12, Planes: 2, Pitch: [4]uint32{64, 64}, Offset: [4]uint32{0, 2048}}
	return d, fd
}

func TestExportRetainsFDAndProducer(t *testing.T) {
	d, fd := fakePrime(t)
	released, syncs, exports := 0, 0, 0
	a := &exportAPI{
		sync: func(display uintptr, id uint32) int32 {
			if display != 22 || id != 7 {
				t.Fatal("wrong handle")
			}
			syncs++
			return 0
		},
		export: func(display uintptr, id, typ, flags uint32, out *primeDescriptor) int32 {
			if syncs != 1 || display != 22 || id != 7 || typ != vaPrime2 || flags != exportReadOnly|exportComposedLayers {
				t.Fatal("wrong export call")
			}
			*out = d
			exports++
			return 0
		},
	}
	producer := func() { released++ }
	s, err := exportNV12(context.Background(), a, Handle{22, 7}, image.Pt(64, 32), "test", producer)
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.Retain()
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	if released != 0 || exports != 1 {
		t.Fatal("released while retained")
	}
	err = r.Use(context.Background(), func(d frame.SurfaceDesc, h any) error {
		p := h.(frame.DMABufHandle)
		if d.Format != frame.SurfaceNV12 || d.Device != "test" || p.FourCC != drmNV12 || len(p.Planes) != 2 || p.Planes[0].FD != fd || p.Planes[1].FD != fd || p.Planes[1].Offset != 2048 {
			return fmt.Errorf("bad export %+v %+v", d, p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); err != nil || flags&unix.FD_CLOEXEC == 0 {
		t.Fatal("exported FD missing close-on-exec", flags, err)
	}
	var st unix.Stat_t
	if err = unix.Fstat(fd, &st); err != nil {
		t.Fatal("FD prematurely closed", err)
	}
	_ = r.Close()
	if released != 1 || unix.Fstat(fd, &st) != unix.EBADF {
		t.Fatal("FD/producer leak")
	}
}

func TestExportInvalidMetadataCleanup(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*primeDescriptor)
	}{
		{"offset", func(d *primeDescriptor) { d.Layers[0].Offset[1] = 4096 }},
		{"stride", func(d *primeDescriptor) { d.Layers[0].Pitch[0] = 1 }},
		{"format", func(d *primeDescriptor) { d.FourCC = 1 }},
		{"modifier", func(d *primeDescriptor) { d.Objects[0].Modifier = 0x00ffffffffffffff }},
		{"index", func(d *primeDescriptor) { d.Layers[0].ObjectIndex[1] = 1 }},
		{"size", func(d *primeDescriptor) { d.Width = 63 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, fd := fakePrime(t)
			tc.mutate(&d)
			a := &exportAPI{sync: func(uintptr, uint32) int32 { return 0 }, export: func(_ uintptr, _, _, _ uint32, out *primeDescriptor) int32 { *out = d; return 0 }}
			released := false
			if _, err := exportNV12(context.Background(), a, Handle{22, 7}, image.Pt(64, 32), "", func() { released = true }); err == nil {
				t.Fatal("accepted malformed metadata")
			}
			var st unix.Stat_t
			if released || unix.Fstat(fd, &st) != unix.EBADF {
				t.Fatal("invalid export ownership not preserved")
			}
		})
	}
}

func TestCropABI(t *testing.T) {
	var c cropMeta
	if unsafe.Offsetof(c.info) != 8 || unsafe.Offsetof(c.x) != 16 || unsafe.Sizeof(c) != 32 {
		t.Fatal("incorrect GstVideoCropMeta prefix ABI")
	}
}

func TestNativeRuntime(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	d, err := GStreamerSurfaceDecoderFactory(ctx, image.Pt(320, 180))
	required := os.Getenv("GO_DESKTOP_TEST_VA_HW") == "1"
	if err != nil {
		if required {
			t.Fatal(err)
		}
		t.Logf("native VA decoder capability unavailable (expected without hardware): %v", err)
		return
	}
	defer d.Close()
	data, err := os.ReadFile("../testdata/synthetic-2frames.h264")
	if err != nil {
		t.Fatal(err)
	}
	reader := annexb.NewReader(bytes.NewReader(data), "h264")
	var frames []frame.SurfaceFrame
	defer func() {
		for _, f := range frames {
			_ = f.Close()
		}
	}()
	for range 2 {
		au, err := reader.Next()
		if err != nil {
			t.Fatal(err)
		}
		f, err := d.DecodeSurface(ctx, au)
		if err != nil {
			if required {
				t.Fatal(err)
			}
			t.Logf("native VA decoder started but hardware decode/export unavailable: %v", err)
			return
		}
		frames = append(frames, f)
	}
	if err = d.Close(); err != nil {
		t.Fatal(err)
	}
	for i, f := range frames {
		if err = f.Surface.Use(ctx, func(desc frame.SurfaceDesc, h any) error {
			lease, ok := h.(frame.DMABufHandle)
			if !ok || desc.Kind != frame.SurfaceDMABuf || desc.Format != frame.SurfaceNV12 || desc.Size != image.Pt(320, 180) || len(lease.Planes) != 2 || f.Sequence != uint64(i+1) {
				return fmt.Errorf("wrong native frame %+v %+v", desc, h)
			}
			for _, p := range lease.Planes {
				var st unix.Stat_t
				if err := unix.Fstat(p.FD, &st); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	t.Log("native VA decoder exported both access units; FDs valid after decoder Close")
}

func TestDecoderLeaseDefersPipelineShutdown(t *testing.T) {
	stopped, unrefs, sampleUnrefs := 0, 0, 0
	pushed, pulled := 0, 0
	a := &gstAPI{
		alloc:            func(uintptr, uintptr, uintptr) uintptr { return 5 },
		fill:             func(_, _ uintptr, _ *byte, size uintptr) uintptr { return size },
		push:             func(_, _ uintptr) int32 { pushed++; return 0 },
		pull:             func(uintptr, uint64) uintptr { pulled++; return 6 },
		pop:              func(uintptr, uint32) uintptr { return 0 },
		sampleBuffer:     func(uintptr) uintptr { return 7 },
		sampleCaps:       func(uintptr) uintptr { return 8 },
		capsFeatures:     func(uintptr, uint32) uintptr { return 9 },
		capsStruct:       func(uintptr, uint32) uintptr { return 10 },
		featuresContains: func(uintptr, string) int32 { return 1 },
		getString:        func(uintptr, string) string { return "NV12" },
		getInt: func(_ uintptr, k string, v *int32) int32 {
			if k == "width" {
				*v = 64
			} else {
				*v = 32
			}
			return 1
		},
		getMeta:       func(uintptr, uintptr) uintptr { return 0 },
		cropType:      func() uintptr { return 1 },
		bufferSurface: func(uintptr) uint32 { return 7 },
		bufferDisplay: func(uintptr) uintptr { return 22 },
		displayNative: func(uintptr) uintptr { return 22 },
		sampleUnref:   func(uintptr) { sampleUnrefs++ },
		state: func(_ uintptr, mode int32) int32 {
			if mode != gstStateNull {
				t.Fatal("bad terminal mode")
			}
			stopped++
			return 1
		},
		unref: func(uintptr) { unrefs++ },
	}
	var fds []int
	d := &decoder{api: a, pipeline: 1, source: 2, sink: 3, bus: 4, size: image.Pt(64, 32), export: func(ctx context.Context, h Handle, size image.Point, device string, release func()) (*frame.Surface, error) {
		p, fd := fakePrime(t)
		fds = append(fds, fd)
		mock := &exportAPI{sync: func(uintptr, uint32) int32 { return 0 }, export: func(_ uintptr, _, _, _ uint32, out *primeDescriptor) int32 { *out = p; return 0 }}
		return exportNV12(ctx, mock, h, size, device, release)
	}}
	f1, err := d.DecodeSurface(context.Background(), []byte{1})
	if err != nil {
		t.Fatal(err)
	}
	f2, err := d.DecodeSurface(context.Background(), []byte{2})
	if err != nil {
		t.Fatal(err)
	}
	if f1.Sequence != 1 || f2.Sequence != 2 || pushed != 2 || pulled != 2 {
		t.Fatal("wrong frame count")
	}
	_ = d.Close()
	if stopped != 0 || sampleUnrefs != 0 || unrefs != 0 {
		t.Fatal("pipeline shutdown invalidated leases")
	}
	_ = f1.Close()
	if stopped != 0 || sampleUnrefs != 1 {
		t.Fatal("shutdown before final lease")
	}
	var st unix.Stat_t
	if unix.Fstat(fds[1], &st) != nil {
		t.Fatal("second FD discarded")
	}
	_ = f2.Close()
	if stopped != 1 || sampleUnrefs != 2 || unrefs != 4 || unix.Fstat(fds[1], &st) != unix.EBADF {
		t.Fatal("pipeline/FD leak")
	}
	_ = d.Close()
	if stopped != 1 {
		t.Fatal("duplicate shutdown")
	}
}
