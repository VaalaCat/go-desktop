//go:build linux && (amd64 || arm64)

package vaapi

import (
	"image"
	"testing"
	"unsafe"
)

func TestRealGstVideoCropMeta(t *testing.T) {
	a, e := loadGst()
	if e != nil {
		t.Skipf("GStreamer runtime unavailable: %v", e)
	}
	crop, e := loadGstCrop()
	if e != nil {
		t.Fatal(e)
	}
	b := a.alloc(0, 16, 0)
	if b == 0 {
		t.Fatal("gst buffer allocation failed")
	}
	defer a.bufferUnref(b)
	roi := image.Rect(80, 40, 240, 136)
	if e = crop.addRegion(b, roi); e != nil {
		t.Fatal(e)
	}
	p := a.getMeta(b, a.cropType())
	if p == 0 {
		t.Fatal("crop metadata not visible")
	}
	m := (*gstVideoCropMeta)(unsafe.Pointer(p))
	if m.X != 80 || m.Y != 40 || m.Width != 160 || m.Height != 96 || m.Info != crop.info() {
		t.Fatal(*m)
	}
	t.Log("real GstBuffer crop metadata ABI and retrieval passed; not a GPU test")
}
