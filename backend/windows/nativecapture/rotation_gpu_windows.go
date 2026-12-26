//go:build windows && (amd64 || arm64)

package nativecapture

import (
	"fmt"
	"image"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var d3dCompile = windows.NewLazySystemDLL("d3dcompiler_47.dll").NewProc("D3DCompile")

const rotationVertexShader = `float4 main(uint v:SV_VertexID):SV_Position {
    float2 p=float2((v==1)?3.0:-1.0,(v==2)?-3.0:1.0);
    return float4(p,0.0,1.0);
}`

func rotationPixelShader(r rotation) string {
	var source string
	switch r {
	case rotation90:
		source = "int2(p.y,int(h)-1-p.x)"
	case rotation180:
		source = "int2(int(w)-1-p.x,int(h)-1-p.y)"
	case rotation270:
		source = "int2(int(w)-1-p.y,p.x)"
	default:
		return ""
	}
	return `Texture2D<float4> inputImage:register(t0);
float4 main(float4 position:SV_Position):SV_Target {
    uint w,h; inputImage.GetDimensions(w,h);
    int2 p=int2(position.xy);
    return inputImage.Load(int3(` + source + `,0));
}`
}

type gpuRotator struct {
	vs, ps        uintptr
	texture, view uintptr
	raw, visible  image.Point
}

func compileRotationShader(device uintptr, slot uintptr, source, profile string) (uintptr, error) {
	if e := d3dCompile.Find(); e != nil {
		return 0, fmt.Errorf("nativecapture: GPU rotation compiler unavailable: %w", e)
	}
	code := []byte(source)
	entry, _ := syscall.BytePtrFromString("main")
	target, _ := syscall.BytePtrFromString(profile)
	var blob, diagnostic uintptr
	r, _, _ := d3dCompile.Call(uintptr(unsafe.Pointer(&code[0])), uintptr(len(code)), 0, 0, 0, uintptr(unsafe.Pointer(entry)), uintptr(unsafe.Pointer(target)), 0, 0, uintptr(unsafe.Pointer(&blob)), uintptr(unsafe.Pointer(&diagnostic)))
	runtime.KeepAlive(code)
	runtime.KeepAlive(entry)
	runtime.KeepAlive(target)
	defer release(diagnostic)
	defer release(blob)
	if e := hr("D3DCompile rotation", r); e != nil {
		return 0, e
	}
	if blob == 0 {
		return 0, fmt.Errorf("nativecapture: null shader bytecode")
	}
	ptr, n := com(blob, 3), com(blob, 4)
	if ptr == 0 || n == 0 || n > 1<<20 {
		return 0, fmt.Errorf("nativecapture: invalid shader bytecode")
	}
	var sh uintptr
	if e := hr("CreateShader rotation", com(device, slot, ptr, n, 0, uintptr(unsafe.Pointer(&sh)))); e != nil {
		return 0, e
	}
	if sh == 0 {
		return 0, fmt.Errorf("nativecapture: null rotation shader")
	}
	return sh, nil
}
func newGPURotator(dev uintptr, visible image.Point, r rotation) (out *gpuRotator, err error) {
	if !r.oriented() {
		return nil, fmt.Errorf("nativecapture: rotation render pass requested for identity")
	}
	g := &gpuRotator{raw: r.rawSize(visible), visible: visible}
	defer func() {
		if err != nil {
			g.close()
		}
	}()
	if g.vs, err = compileRotationShader(dev, 12, rotationVertexShader, "vs_4_0"); err != nil {
		return nil, err
	}
	if g.ps, err = compileRotationShader(dev, 15, rotationPixelShader(r), "ps_4_0"); err != nil {
		return nil, err
	}
	// The duplication texture's bind flags depend on the adapter. A
	// persistent GPU-only shader-readable scratch texture makes the render
	// path independent of the driver's original SRV flags. No staging.
	desc := textureDesc{Width: uint32(g.raw.X), Height: uint32(g.raw.Y), Mips: 1, ArraySize: 1, Format: 87, SampleCount: 1, BindFlags: d3d11BindShaderResource}
	if err = hr("CreateTexture2D rotation source", com(dev, 5, uintptr(unsafe.Pointer(&desc)), 0, uintptr(unsafe.Pointer(&g.texture)))); err != nil {
		return nil, err
	}
	if g.texture == 0 {
		return nil, fmt.Errorf("nativecapture: null rotation source texture")
	}
	if err = hr("CreateShaderResourceView rotation", com(dev, 7, g.texture, 0, uintptr(unsafe.Pointer(&g.view)))); err != nil {
		return nil, err
	}
	if g.view == 0 {
		return nil, fmt.Errorf("nativecapture: null rotation shader resource")
	}
	return g, nil
}
func (g *gpuRotator) close() {
	if g == nil {
		return
	}
	release(g.view)
	release(g.texture)
	release(g.ps)
	release(g.vs)
}
func (g *gpuRotator) draw(dev, imm, src, dst uintptr) error {
	var rtv uintptr
	if e := hr("CreateRenderTargetView rotation", com(dev, 9, dst, 0, uintptr(unsafe.Pointer(&rtv)))); e != nil {
		return e
	}
	if rtv == 0 {
		return fmt.Errorf("nativecapture: null rotation render target")
	}
	defer release(rtv)
	com(imm, 47, g.texture, src)
	// Fullscreen triangle, no blend, no depth, no interpolation sampler.
	// Texture2D.Load selects the exact source texel for each destination
	// pixel. Default D3D rasterizer state and triangle-list topology.
	com(imm, 24, 4) // IASetPrimitiveTopology TRIANGLELIST
	com(imm, 11, g.vs, 0, 0)
	com(imm, 9, g.ps, 0, 0)
	com(imm, 8, 0, 1, uintptr(unsafe.Pointer(&g.view)))
	com(imm, 33, 1, uintptr(unsafe.Pointer(&rtv)), 0)
	viewport := [6]float32{0, 0, float32(g.visible.X), float32(g.visible.Y), 0, 1}
	com(imm, 44, 1, uintptr(unsafe.Pointer(&viewport[0])))
	com(imm, 13, 3, 0)
	// Unbind both resources before the next copy and before shared
	// destination ownership is handed off. The caller fences completion
	// before ReleaseFrame and publishing the independently owned texture.
	var null uintptr
	com(imm, 8, 0, 1, uintptr(unsafe.Pointer(&null)))
	com(imm, 33, 0, 0, 0)
	return hr("GPU rotation device status", com(dev, 39))
}
