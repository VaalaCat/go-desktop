//go:build linux && (amd64 || arm64)

package vaapi

import (
	"bytes"
	"context"
	"image"
	"os"
	"testing"
	"time"
	"unsafe"

	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/shibukawa/hwmediacodec/mediaformat/annexb"
	"golang.org/x/sys/unix"
)

func testDMA(t *testing.T, size int) int {
	t.Helper()
	fd, err := unix.MemfdCreate("go-desktop-layout-test", unix.MFD_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	if err = unix.Ftruncate(fd, int64(size)); err != nil {
		unix.Close(fd)
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Close(fd) })
	return fd
}
func TestNativeInputLayout(t *testing.T) {
	fd := testDMA(t, 8192)
	fd2 := testDMA(t, 4096)
	d := frame.SurfaceDesc{Kind: frame.SurfaceDMABuf, Format: frame.SurfaceNV12, Size: image.Pt(64, 32)}
	h := frame.DMABufHandle{FourCC: drmNV12, Planes: []frame.DMABufPlane{{FD: fd, Stride: 128, Offset: 128}, {FD: fd, Stride: 128, Offset: 4224}}}
	l, e := layout(d, h)
	if e != nil || len(l.objects) != 1 || l.offsets[1] != 4224 {
		t.Fatal(l, e)
	}
	h.Planes[1].FD = fd2
	h.Planes[1].Offset = 128
	l, e = layout(d, h)
	if e != nil || len(l.objects) != 2 || l.offsets[1] != 8320 {
		t.Fatal(l, e)
	}
	h.Planes[1].Offset = 4000
	if _, e = layout(d, h); e == nil {
		t.Fatal("out of bounds accepted")
	}
	h.Planes[1].Offset = 128
	h.YInverted = true
	if _, e = layout(d, h); e == nil {
		t.Fatal("inverted input accepted")
	}
	h.YInverted = false
	h.Modifier = 0x00ffffffffffffff
	if _, e = layout(d, h); e == nil {
		t.Fatal("implicit modifier accepted")
	}
	h.Modifier = 0x0100000000000002
	l, e = layout(d, h)
	if e != nil || l.caps(d.Size, 30000) != "video/x-raw(memory:DMABuf),format=DMA_DRM,drm-format=(string)NV12:0x0100000000000002,width=64,height=32,framerate=30000/1000" {
		t.Fatal(l, e)
	}
}
func TestRealGstDMABufMemoryLifetime(t *testing.T) {
	a, err := loadGst()
	if err != nil {
		t.Skip(err)
	}
	e, err := loadGstEncoder()
	if err != nil {
		t.Skip(err)
	}
	alloc := e.allocator()
	if alloc == 0 {
		t.Fatal("allocator unavailable")
	}
	defer a.unref(alloc)
	fd := testDMA(t, 8192)
	d := frame.SurfaceDesc{Kind: frame.SurfaceDMABuf, Format: frame.SurfaceBGRA, Size: image.Pt(64, 32)}
	h := frame.DMABufHandle{FourCC: drmARGB8888, Planes: []frame.DMABufPlane{{FD: fd, Stride: 256}}}
	l, err := layout(d, h)
	if err != nil {
		t.Fatal(err)
	}
	closed := make(chan struct{})
	drop := make(chan struct{})
	s, err := frame.NewSurface(d, h, nil, func() { close(closed) })
	if err != nil {
		t.Fatal(err)
	}
	b, err := makeNativeBuffer(a, e, alloc, l, d, s, func() { close(drop) })
	if err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()
	select {
	case <-closed:
		t.Fatal("lease closed with native memory still held")
	default:
	}
	if got := e.size(b); got != 8192 {
		t.Fatal(got)
	}
	a.bufferUnref(b)
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("native memory did not release producer")
	}
	select {
	case <-drop:
	case <-time.After(time.Second):
		t.Fatal("budget not released")
	}
	t.Log("real GStreamer DMA-BUF allocator retained and released Go producer lease; memfd fixture, no GPU")
}
func TestNativeEncodeRoundTrip(t *testing.T) {
	if os.Getenv("GO_DESKTOP_TEST_VA_HW") != "1" {
		t.Skip("requires VA hardware")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	size := image.Pt(320, 180)
	data, err := os.ReadFile("../testdata/synthetic-2frames.h264")
	if err != nil {
		t.Fatal(err)
	}
	d, err := GStreamerSurfaceDecoderFactory(ctx, size)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	e, err := GStreamerSurfaceEncoderFactory(EncoderOptions{})(ctx, size)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	verifier, err := GStreamerSurfaceDecoderFactory(ctx, size)
	if err != nil {
		t.Fatal(err)
	}
	defer verifier.Close()
	r := annexb.NewReader(bytes.NewReader(data), "h264")
	for i := 0; i < 2; i++ {
		au, err := r.Next()
		if err != nil {
			t.Fatal(err)
		}
		f, err := d.DecodeSurface(ctx, au)
		if err != nil {
			t.Fatal(err)
		}
		p, err := e.EncodeSurface(ctx, f, i == 0)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if err = h264.ValidateStart(p); err != nil {
				t.Fatal(err)
			}
		}
		decoded, err := verifier.DecodeSurface(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		desc, err := decoded.Surface.Desc()
		decoded.Close()
		if err != nil || desc.Size != size {
			t.Fatal(desc, err)
		}
		t.Logf("hardware VA decode -> DMA-BUF -> VA encode -> VA decode frame %d: %d bytes", i+1, len(p))
	}
}

func TestRealGstNativeInfoABI(t *testing.T) {
	if _, err := loadGst(); err != nil {
		t.Skip(err)
	}
	a, err := loadNativeImport()
	if err != nil {
		t.Skip(err)
	}
	fd := testDMA(t, 8192)
	d := frame.SurfaceDesc{Kind: frame.SurfaceDMABuf, Format: frame.SurfaceNV12, Size: image.Pt(64, 32)}
	h := frame.DMABufHandle{FourCC: drmNV12, Planes: []frame.DMABufPlane{{FD: fd, Stride: 128, Offset: 16}, {FD: fd, Stride: 128, Offset: 4096}}}
	l, err := layout(d, h)
	if err != nil {
		t.Fatal(err)
	}
	info, err := configureNativeInfo(a, l, d.Size, 30000)
	if err != nil {
		t.Fatal(err)
	}
	defer a.freeInfo(info)
	// Real GstVideoInfoDmaDrm allocation and public C prefix layout.
	v := (*gstVideoInfoPrefix)(unsafe.Pointer(info))
	if v.width != 64 || v.height != 32 || v.fpsD == 0 || int64(v.fpsN) != 30*int64(v.fpsD) || v.offset != l.offsets || v.stride != l.strides || v.size != 8192 {
		t.Fatalf("unexpected ABI %+v", v)
	}
	t.Log("GStreamer native DMA_DRM video info parsed; validated width, height, stride, plane offsets and size")
}
