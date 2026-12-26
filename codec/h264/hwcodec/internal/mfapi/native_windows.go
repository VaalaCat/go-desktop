//go:build windows && (amd64 || arm64)

package sys

import (
	"fmt"
	"image"
	"syscall"
	"unsafe"
)

var (
	procMFCreateDXGISurfaceBuffer = modMfplat.NewProc("MFCreateDXGISurfaceBuffer")
	iidIDXGIDevice                = guid(0x54ec77fa, 0x1377, 0x44e6, 0x8c, 0x32, 0x88, 0xfd, 0x5f, 0x44, 0xc8, 0x4c)
	iidID3D11VideoContext         = guid(0x61f21c45, 0x3c0e, 0x4a74, 0x9c, 0xea, 0x67, 0x10, 0x0d, 0x9a, 0xd5, 0xe4)
)

const (
	DXGI_FORMAT_B8G8R8A8_UNORM = 87
	D3D11_BIND_RENDER_TARGET   = 0x20
)

func nativeHR(operation string, hr HRESULT) error {
	if hr.Failed() {
		return fmt.Errorf("mfapi: %s: %s", operation, hr)
	}
	return nil
}

// MFCreateDXGISurfaceBuffer wraps a retained native texture, no pixel map.
func MFCreateDXGISurfaceBuffer(tex *ID3D11Texture2D, sub uint32, out **IMFMediaBuffer) HRESULT {
	if procMFCreateDXGISurfaceBuffer.Find() != nil {
		return E_NOTIMPL
	}
	r, _, _ := procMFCreateDXGISurfaceBuffer.Call(uintptr(unsafe.Pointer(&IID_ID3D11Texture2D)), uintptr(unsafe.Pointer(tex)), uintptr(sub), 0, uintptr(unsafe.Pointer(out)))
	return hres(r)
}
func (b *IMFMediaBuffer) MaxLength() (uint32, HRESULT) {
	var n uint32
	r, _, _ := syscall.SyscallN(b.vtbl.GetMaxLength, uintptr(unsafe.Pointer(b)), uintptr(unsafe.Pointer(&n)))
	return n, hres(r)
}

// Adapter obtains the same physical GPU as the source device. The caller
// releases the returned IDXGIAdapter reference.
func (d *ID3D11Device) Adapter() (*IUnknown, uint64, error) {
	var dx *IUnknown
	if hr := d.Unknown().QueryInterface(&iidIDXGIDevice, unsafe.Pointer(&dx)); hr.Failed() || dx == nil {
		return nil, 0, fmt.Errorf("mfapi: QI IDXGIDevice: %s", hr)
	}
	defer dx.Release()
	var a *IUnknown
	r, _, _ := syscall.SyscallN(slot(dx, 7), uintptr(unsafe.Pointer(dx)), uintptr(unsafe.Pointer(&a)))
	if hr := hres(r); hr.Failed() || a == nil {
		return nil, 0, fmt.Errorf("mfapi: GetAdapter: %s", hr)
	}
	var desc dxgiAdapterDesc
	r, _, _ = syscall.SyscallN(slot(a, 8), uintptr(unsafe.Pointer(a)), uintptr(unsafe.Pointer(&desc)))
	if hr := hres(r); hr.Failed() {
		a.Release()
		return nil, 0, nativeHR("GetDesc", hr)
	}
	luid := *(*uint64)(unsafe.Pointer(&desc.AdapterLuid[0]))
	return a, luid, nil
}
func D3D11CreateDeviceOnAdapter(adapter *IUnknown, device **ID3D11Device, ctx **ID3D11DeviceContext) HRESULT {
	var level uint32
	r, _, _ := procD3D11CreateDevice.Call(uintptr(unsafe.Pointer(adapter)), 0, 0, uintptr(D3D11_CREATE_DEVICE_VIDEO_SUPPORT|D3D11_CREATE_DEVICE_BGRA_SUPPORT), 0, 0, uintptr(D3D11_SDK_VERSION), uintptr(unsafe.Pointer(device)), uintptr(unsafe.Pointer(&level)), uintptr(unsafe.Pointer(ctx)))
	return hres(r)
}
func (d *ID3D11Device) OpenSharedTexture(handle uintptr) (*ID3D11Texture2D, error) {
	var t *ID3D11Texture2D
	r, _, _ := syscall.SyscallN(d.vtbl.OpenSharedResource, uintptr(unsafe.Pointer(d)), handle, uintptr(unsafe.Pointer(&IID_ID3D11Texture2D)), uintptr(unsafe.Pointer(&t)))
	if hr := hres(r); hr.Failed() || t == nil {
		return nil, fmt.Errorf("mfapi: OpenSharedResource: %s", hr)
	}
	return t, nil
}
func (t *ID3D11Texture2D) Device() *ID3D11Device {
	var d *ID3D11Device
	syscall.SyscallN(t.vtbl.GetDevice, uintptr(unsafe.Pointer(t)), uintptr(unsafe.Pointer(&d)))
	return d
}

// VideoProcessor is a native BGRA/NV12 -> NV12 converter. Input/output
// resources stay on D3D11; this only schedules a GPU video blit.
type VideoProcessor struct {
	enumerator, processor, context *IUnknown
	device                         *ID3D11VideoDevice
	width, height                  uint32
}
type videoContentDesc struct {
	inputFrameFormat, inputNum, inputDen, inputWidth, inputHeight uint32
	outputNum, outputDen, outputWidth, outputHeight, usage        uint32
}
type inputViewDesc struct{ fourCC, dimension, mip, slice uint32 }
type outputViewDesc struct{ dimension, mip, firstSlice, arraySize uint32 }
type videoStream struct {
	enable, outputIndex, inputFrame, past, future                           uint32
	_                                                                       uint32
	pastSurfaces, input, futureSurfaces, pastRight, inputRight, futureRight *IUnknown
}

var (
	_ [40 - unsafe.Sizeof(videoContentDesc{})]byte
	_ [unsafe.Sizeof(videoContentDesc{}) - 40]byte
	_ [72 - unsafe.Sizeof(videoStream{})]byte
	_ [unsafe.Sizeof(videoStream{}) - 72]byte
)

// callIUnknown uses the checked ID3D11VideoContext/VideoProcessor,
// IDXGIDevice and Enumerator vtable indices from the Windows SDK header.
//
//go:uintptrescapes
func callIUnknown(p *IUnknown, slot int, args ...uintptr) uintptr {
	vtable := uintptr(unsafe.Pointer(p.vtbl))
	f := *(*uintptr)(unsafe.Pointer(vtable + uintptr(slot)*unsafe.Sizeof(uintptr(0))))
	args = append([]uintptr{uintptr(unsafe.Pointer(p))}, args...)
	r, _, _ := syscall.SyscallN(f, args...)
	return r
}
func NewVideoProcessor(d *ID3D11VideoDevice, c *ID3D11DeviceContext, w, h, num, den uint32) (*VideoProcessor, error) {
	return NewVideoProcessorRegion(d, c, w, h, w, h, num, den)
}

// NewVideoProcessorRegion binds the full source and the cropped output
// dimensions separately, so source coordinates remain in the native texture.
func NewVideoProcessorRegion(d *ID3D11VideoDevice, c *ID3D11DeviceContext, srcW, srcH, w, h, num, den uint32) (p *VideoProcessor, err error) {
	p = &VideoProcessor{device: d, width: w, height: h}
	d.Unknown().AddRef()
	defer func() {
		if err != nil {
			p.Close()
			p = nil
		}
	}()
	if hr := c.Unknown().QueryInterface(&iidID3D11VideoContext, unsafe.Pointer(&p.context)); hr.Failed() || p.context == nil {
		return p, fmt.Errorf("mfapi: QI VideoContext: %s", hr)
	}
	desc := videoContentDesc{0, num, den, srcW, srcH, num, den, w, h, 1}
	r, _, _ := syscall.SyscallN(d.vtbl.CreateVideoProcessorEnumerator, uintptr(unsafe.Pointer(d)), uintptr(unsafe.Pointer(&desc)), uintptr(unsafe.Pointer(&p.enumerator)))
	if err = nativeHR("CreateVideoProcessorEnumerator", hres(r)); err != nil {
		return p, err
	}
	if p.enumerator == nil {
		return p, fmt.Errorf("mfapi: nil video processor enumerator")
	}
	// Check NV12 output before allocating native resources.
	var flags uint32
	r = callIUnknown(p.enumerator, 8, uintptr(DXGI_FORMAT_NV12), uintptr(unsafe.Pointer(&flags)))
	if hr := hres(r); hr.Failed() || flags&2 == 0 {
		return p, fmt.Errorf("mfapi: NV12 video processor output unsupported")
	}
	r, _, _ = syscall.SyscallN(d.vtbl.CreateVideoProcessor, uintptr(unsafe.Pointer(d)), uintptr(unsafe.Pointer(p.enumerator)), 0, uintptr(unsafe.Pointer(&p.processor)))
	if err = nativeHR("CreateVideoProcessor", hres(r)); err != nil {
		return p, err
	}
	if p.processor == nil {
		return p, fmt.Errorf("mfapi: null video processor")
	}
	callIUnknown(p.context, 27, uintptr(unsafe.Pointer(p.processor)), 0, 0) // progressive
	callIUnknown(p.context, 37, uintptr(unsafe.Pointer(p.processor)), 0, 0) // no automatic filters
	return p, nil
}

// SupportsInputFormat queries the actual configured hardware video-processor
// enumerator; converter availability is not inferred merely from creation.
func (p *VideoProcessor) SupportsInputFormat(format uint32) bool {
	if p == nil || p.enumerator == nil {
		return false
	}
	var flags uint32
	hr := hres(callIUnknown(p.enumerator, 8, uintptr(format), uintptr(unsafe.Pointer(&flags))))
	return !hr.Failed() && flags&1 != 0
}
func (p *VideoProcessor) Close() {
	p.processor.Release()
	p.enumerator.Release()
	p.context.Release()
	p.device.Release()
}
func (p *VideoProcessor) Convert(source, destination *ID3D11Texture2D, sub uint32, srcW, srcH uint32) error {
	return p.ConvertRegion(source, destination, sub, image.Rect(0, 0, int(srcW), int(srcH)))
}

// ConvertRegion requests a hardware blit of an explicit source rectangle.
func (p *VideoProcessor) ConvertRegion(source, destination *ID3D11Texture2D, sub uint32, roi image.Rectangle) error {
	var tex D3D11_TEXTURE2D_DESC
	source.GetDesc(&tex)
	if tex.MipLevels == 0 || sub >= tex.MipLevels*tex.ArraySize || roi.Empty() || !roi.In(image.Rect(0, 0, int(tex.Width), int(tex.Height))) || roi.Dx() != int(p.width) || roi.Dy() != int(p.height) {
		return fmt.Errorf("mfapi: invalid native source subresource")
	}
	var flags uint32
	if hr := hres(callIUnknown(p.enumerator, 8, uintptr(tex.Format), uintptr(unsafe.Pointer(&flags)))); hr.Failed() || flags&1 == 0 {
		return fmt.Errorf("mfapi: no video processor input format %d", tex.Format)
	}
	inDesc := inputViewDesc{0, 1, sub % tex.MipLevels, sub / tex.MipLevels}
	var iv *IUnknown
	r, _, _ := syscall.SyscallN(p.device.vtbl.CreateVideoProcessorInputView, uintptr(unsafe.Pointer(p.device)), uintptr(unsafe.Pointer(source)), uintptr(unsafe.Pointer(p.enumerator)), uintptr(unsafe.Pointer(&inDesc)), uintptr(unsafe.Pointer(&iv)))
	if hr := hres(r); hr.Failed() || iv == nil {
		return fmt.Errorf("mfapi: CreateVideoProcessorInputView: %s (format=%d bind=%#x usage=%d misc=%#x samples=%d texture=%dx%d array=%d mip=%d sub=%d)", hr, tex.Format, tex.BindFlags, tex.Usage, tex.MiscFlags, tex.SampleCount, tex.Width, tex.Height, tex.ArraySize, tex.MipLevels, sub)
	}
	defer iv.Release()
	outDesc := outputViewDesc{dimension: 1}
	var ov *IUnknown
	r, _, _ = syscall.SyscallN(p.device.vtbl.CreateVideoProcessorOutputView, uintptr(unsafe.Pointer(p.device)), uintptr(unsafe.Pointer(destination)), uintptr(unsafe.Pointer(p.enumerator)), uintptr(unsafe.Pointer(&outDesc)), uintptr(unsafe.Pointer(&ov)))
	if hr := hres(r); hr.Failed() || ov == nil {
		return fmt.Errorf("mfapi: CreateVideoProcessorOutputView: %s", hr)
	}
	defer ov.Release()
	sourceRect := [4]int32{int32(roi.Min.X), int32(roi.Min.Y), int32(roi.Max.X), int32(roi.Max.Y)}
	destRect := [4]int32{0, 0, int32(p.width), int32(p.height)}
	proc := uintptr(unsafe.Pointer(p.processor))
	callIUnknown(p.context, 30, proc, 0, 1, uintptr(unsafe.Pointer(&sourceRect)))
	callIUnknown(p.context, 31, proc, 0, 1, uintptr(unsafe.Pointer(&destRect)))
	callIUnknown(p.context, 13, proc, 1, uintptr(unsafe.Pointer(&destRect)))
	// DXGI video processor color space: RGB full range, BT.709 matrix;
	// output YCbCr studio range. No CPU color conversion.
	inputCS, outputCS := uint32(4|32), uint32(4|16)
	if tex.Format == DXGI_FORMAT_NV12 {
		inputCS = 4 | 16
	}
	callIUnknown(p.context, 28, proc, 0, uintptr(unsafe.Pointer(&inputCS)))
	callIUnknown(p.context, 15, proc, uintptr(unsafe.Pointer(&outputCS)))
	stream := videoStream{enable: 1, input: iv}
	r = callIUnknown(p.context, 53, proc, uintptr(unsafe.Pointer(ov)), 0, 1, uintptr(unsafe.Pointer(&stream)))
	return nativeHR("VideoProcessorBlt", hres(r))
}
