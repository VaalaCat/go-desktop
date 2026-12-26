//go:build windows && (amd64 || arm64)

package nativecapture

import (
	"image"
	"runtime"
	"testing"
	"unsafe"
)

type initialTextureData struct {
	ptr               uintptr
	pitch, slicePitch uint32
}

// An isolated actual D3D11 WARP render test. No physical screen, driver
// changes or input. WARP is used only by this test; production is hardware.
func TestRotationGPUWarp(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if d3d.Find() != nil || d3dCompile.Find() != nil {
		t.Skip("D3D11/D3DCompiler unavailable")
	}
	var dev, imm uintptr
	var feature uint32
	r, _, _ := d3d.Call(0, 5, 0, 0x20, 0, 0, 7, uintptr(unsafe.Pointer(&dev)), uintptr(unsafe.Pointer(&feature)), uintptr(unsafe.Pointer(&imm)))
	if e := hr("D3D11CreateDevice WARP", r); e != nil {
		t.Skip(e)
	}
	defer release(dev)
	defer release(imm)
	raw := image.Pt(3, 2)
	pix := []byte{11, 22, 33, 44, 55, 66, 77, 88, 99, 111, 122, 133, 144, 155, 166, 177, 188, 199, 211, 222, 233, 244, 255, 1}
	sourceDesc := textureDesc{Width: 3, Height: 2, Mips: 1, ArraySize: 1, Format: 87, SampleCount: 1}
	data := initialTextureData{ptr: uintptr(unsafe.Pointer(&pix[0])), pitch: 12, slicePitch: 24}
	var src uintptr
	if e := hr("CreateTexture2D WARP input", com(dev, 5, uintptr(unsafe.Pointer(&sourceDesc)), uintptr(unsafe.Pointer(&data)), uintptr(unsafe.Pointer(&src)))); e != nil {
		t.Fatal(e)
	}
	runtime.KeepAlive(pix)
	defer release(src)
	for _, rot := range []rotation{rotation90, rotation180, rotation270} {
		func() {
			visible := rot.rawSize(raw)
			g, e := newGPURotator(dev, visible, rot)
			if e != nil {
				t.Fatal(e)
			}
			defer g.close()
			desc := textureDesc{Width: uint32(visible.X), Height: uint32(visible.Y), Mips: 1, ArraySize: 1, Format: 87, SampleCount: 1, BindFlags: d3d11BindRenderTarget}
			var dst, stage uintptr
			if e = hr("CreateTexture2D WARP output", com(dev, 5, uintptr(unsafe.Pointer(&desc)), 0, uintptr(unsafe.Pointer(&dst)))); e != nil {
				t.Fatal(e)
			}
			defer release(dst)
			if e = g.draw(dev, imm, src, dst); e != nil {
				t.Fatal(e)
			}
			desc.BindFlags = 0
			desc.Usage = 3
			desc.CPUAccess = 0x20000
			if e = hr("CreateTexture2D WARP test readback", com(dev, 5, uintptr(unsafe.Pointer(&desc)), 0, uintptr(unsafe.Pointer(&stage)))); e != nil {
				t.Fatal(e)
			}
			defer release(stage)
			com(imm, 47, stage, dst)
			var m mappedSubresourceNative
			if e = hr("Map WARP test readback", com(imm, 14, stage, 0, 1, 0, uintptr(unsafe.Pointer(&m)))); e != nil {
				t.Fatal(e)
			}
			defer com(imm, 15, stage, 0)
			if m.Data == 0 || m.RowPitch < uint32(visible.X*4) {
				t.Fatal("invalid mapping")
			}
			got := unsafe.Slice((*byte)(unsafe.Pointer(m.Data)), int(m.RowPitch)*visible.Y)
			for y := 0; y < visible.Y; y++ {
				for x := 0; x < visible.X; x++ {
					p := rot.sourcePoint(image.Pt(x, y), raw)
					i, j := (p.Y*raw.X+p.X)*4, y*int(m.RowPitch)+x*4
					for c := 0; c < 4; c++ {
						if got[j+c] != pix[i+c] {
							t.Fatalf("rotation=%d pixel=(%d,%d) channel=%d got=%d want=%d", rot, x, y, c, got[j+c], pix[i+c])
						}
					}
				}
			}
		}()
	}
}
