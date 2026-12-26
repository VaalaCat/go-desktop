//go:build windows && (amd64 || arm64)

package hwcodec

import (
	"context"
	"errors"
	"fmt"
	"image"
	"runtime"
	"time"
	"unsafe"

	sys "github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/mfapi"
	"github.com/VaalaCat/go-desktop/frame"
	"golang.org/x/sys/windows"
)

// A dedicated MTA apartment owns every transform, manager and sample release.
// A decoder keeps its worker alive until its final native texture lease closes.
type mfWorker struct {
	calls chan func()
	done  chan struct{}
}

func startMF() (*mfWorker, error) {
	w := &mfWorker{calls: make(chan func()), done: make(chan struct{})}
	ready := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(w.done)
		err := windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED)
		if err != nil && err != windows.Errno(sys.S_FALSE) {
			ready <- err
			return
		}
		defer windows.CoUninitialize()
		if err = sys.Load(); err != nil {
			ready <- err
			return
		}
		ready <- nil
		for work := range w.calls {
			work()
		}
	}()
	if err := <-ready; err != nil {
		<-w.done
		return nil, fmt.Errorf("%w: Media Foundation: %v", frame.ErrSurfaceUnavailable, err)
	}
	return w, nil
}
func (w *mfWorker) run(fn func() error) error {
	result := make(chan error, 1)
	w.calls <- func() { result <- fn() }
	return <-result
}
func (w *mfWorker) close() { close(w.calls); <-w.done }
func mfCheck(op string, hr sys.HRESULT) error {
	if hr.Failed() {
		return fmt.Errorf("hwcodec: Media Foundation %s: %s", op, hr)
	}
	return nil
}
func mfUnavailable(op string, hr sys.HRESULT) error {
	return fmt.Errorf("%w: Media Foundation %s: %s", frame.ErrSurfaceUnavailable, op, hr)
}

type mfDevice struct {
	dev     *sys.ID3D11Device
	imm     *sys.ID3D11DeviceContext
	video   *sys.ID3D11VideoDevice
	manager *sys.IMFDXGIDeviceManager
	luid    uint64
}

func newMFDevice(input *frame.D3D11TextureHandle) (d *mfDevice, err error) {
	d = &mfDevice{}
	defer func() {
		if err != nil {
			d.close()
			d = nil
		}
	}()
	if input == nil {
		var level uint32
		if hr := sys.D3D11CreateDevice(sys.D3D_DRIVER_TYPE_HARDWARE, sys.D3D11_CREATE_DEVICE_VIDEO_SUPPORT|sys.D3D11_CREATE_DEVICE_BGRA_SUPPORT, nil, &d.dev, &level, &d.imm); hr.Failed() {
			return d, mfUnavailable("D3D11CreateDevice", hr)
		}
	} else {
		if input.Device == 0 || input.Texture == 0 {
			return d, fmt.Errorf("%w: missing native D3D11 handle", frame.ErrSurfaceUnavailable)
		}
		src := (*sys.ID3D11Device)(unsafe.Pointer(input.Device))
		// A decoded NV12 texture can use the exact same device. Desktop
		// Duplication's BGRA texture may belong to a capture-only device;
		// open its legacy shared handle on a video device on the same GPU.
		if hr := src.Unknown().QueryInterface(&sys.IID_ID3D11VideoDevice, unsafe.Pointer(&d.video)); hr == sys.S_OK && d.video != nil && input.SharedHandle == 0 {
			d.dev = src
			src.Unknown().AddRef()
			src.GetImmediateContext(&d.imm)
		} else {
			d.video.Release()
			d.video = nil
			if input.SharedHandle == 0 {
				return d, fmt.Errorf("%w: original GPU cannot provide video processing", frame.ErrSurfaceUnavailable)
			}
			adapter, luid, e := src.Adapter()
			if e != nil {
				return d, e
			}
			defer adapter.Release()
			if input.AdapterLUID != 0 && input.AdapterLUID != luid {
				return d, errors.New("hwcodec: source adapter mismatch")
			}
			if hr := sys.D3D11CreateDeviceOnAdapter(adapter, &d.dev, &d.imm); hr.Failed() {
				return d, mfUnavailable("D3D11CreateDeviceOnAdapter", hr)
			}
		}
	}
	if d.dev == nil || d.imm == nil {
		return d, errors.New("hwcodec: invalid D3D11 device")
	}
	if d.video == nil {
		if hr := d.dev.Unknown().QueryInterface(&sys.IID_ID3D11VideoDevice, unsafe.Pointer(&d.video)); hr.Failed() || d.video == nil {
			return d, mfUnavailable("ID3D11VideoDevice", hr)
		}
	}
	var mt *sys.ID3D10Multithread
	if hr := d.imm.Unknown().QueryInterface(&sys.IID_ID3D10Multithread, unsafe.Pointer(&mt)); hr.Failed() || mt == nil {
		if hr := d.dev.Unknown().QueryInterface(&sys.IID_ID3D10Multithread, unsafe.Pointer(&mt)); hr.Failed() || mt == nil {
			return d, mfUnavailable("ID3D10Multithread", hr)
		}
	}
	mt.SetMultithreadProtected(true)
	mt.Release()
	adapter, luid, e := d.dev.Adapter()
	if e != nil {
		return d, e
	}
	adapter.Release()
	d.luid = luid
	if input != nil && input.AdapterLUID != 0 && input.AdapterLUID != d.luid {
		return d, errors.New("hwcodec: selected wrong GPU adapter")
	}
	var token uint32
	if hr := sys.MFCreateDXGIDeviceManager(&token, &d.manager); hr.Failed() || d.manager == nil {
		return d, mfUnavailable("MFCreateDXGIDeviceManager", hr)
	}
	if hr := d.manager.ResetDevice(d.dev, token); hr.Failed() {
		return d, mfUnavailable("ResetDevice", hr)
	}
	return d, nil
}
func (d *mfDevice) close() {
	if d == nil {
		return
	}
	d.manager.Release()
	d.video.Release()
	d.imm.Release()
	d.dev.Release()
}
func (d *mfDevice) supportsH264(size image.Point) bool {
	return d.supportsProfile(sys.D3D11_DECODER_PROFILE_H264_VLD_NOFGT, size)
}
func (d *mfDevice) supportsProfile(profile sys.GUID, size image.Point) bool {
	for i, n := uint32(0), d.video.GetVideoDecoderProfileCount(); i < n; i++ {
		var id sys.GUID
		if d.video.GetVideoDecoderProfile(i, &id) != sys.S_OK || id != profile {
			continue
		}
		var supported int32
		if d.video.CheckVideoDecoderFormat(&id, sys.DXGI_FORMAT_NV12, &supported).Failed() || supported == 0 {
			continue
		}
		desc := sys.D3D11_VIDEO_DECODER_DESC{Guid: id, SampleWidth: uint32(size.X), SampleHeight: uint32(size.Y), OutputFormat: sys.DXGI_FORMAT_NV12}
		var count uint32
		if d.video.GetVideoDecoderConfigCount(&desc, &count) == sys.S_OK && count > 0 {
			return true
		}
	}
	return false
}

// COM identity is defined by IUnknown, not necessarily interface pointer
// equality. Retain/release both queried identities on the owning MTA.
func sameMFDevice(a, b *sys.ID3D11Device) bool {
	if a == nil || b == nil {
		return false
	}
	if a == b {
		return true
	}
	var ua, ub *sys.IUnknown
	if hr := a.Unknown().QueryInterface(&sys.IID_IUnknown, unsafe.Pointer(&ua)); hr.Failed() || ua == nil {
		ua.Release()
		return false
	}
	defer ua.Release()
	if hr := b.Unknown().QueryInterface(&sys.IID_IUnknown, unsafe.Pointer(&ub)); hr.Failed() || ub == nil {
		ub.Release()
		return false
	}
	defer ub.Release()
	return ua == ub
}
func (d *mfDevice) importTexture(h frame.D3D11TextureHandle) (*sys.ID3D11Texture2D, error) {
	if h.Device == 0 || h.Texture == 0 || h.AdapterLUID != 0 && h.AdapterLUID != d.luid {
		return nil, fmt.Errorf("%w: incompatible D3D11 adapter", frame.ErrSurfaceUnavailable)
	}
	if uintptr(unsafe.Pointer(d.dev)) == h.Device {
		t := (*sys.ID3D11Texture2D)(unsafe.Pointer(h.Texture))
		t.Unknown().AddRef()
		return t, nil
	}
	if h.SharedHandle == 0 {
		return nil, fmt.Errorf("%w: no same-adapter texture share handle", frame.ErrSurfaceUnavailable)
	}
	return d.dev.OpenSharedTexture(h.SharedHandle)
}

type mfTransform struct {
	t          *sys.IMFTransform
	activation *sys.IMFActivate
	events     *sys.IMFMediaEventGenerator
	in, out    uint32
	output     sys.MFT_OUTPUT_STREAM_INFO
}

func enumerateMF(encoder bool) ([]*sys.IMFActivate, error) {
	return enumerateMFCodec(sys.MFVideoFormat_H264, encoder, false)
}
func enumerateMFCodec(subtype sys.GUID, encoder, hardwareOnly bool) ([]*sys.IMFActivate, error) {
	category := sys.MFT_CATEGORY_VIDEO_DECODER
	in := sys.MFT_REGISTER_TYPE_INFO{MajorType: sys.MFMediaType_Video, Subtype: subtype}
	out := sys.MFT_REGISTER_TYPE_INFO{MajorType: sys.MFMediaType_Video, Subtype: sys.MFVideoFormat_NV12}
	flags := sys.MFT_ENUM_FLAG_SYNCMFT | sys.MFT_ENUM_FLAG_LOCALMFT | sys.MFT_ENUM_FLAG_HARDWARE | sys.MFT_ENUM_FLAG_SORTANDFILTER
	if hardwareOnly {
		flags = sys.MFT_ENUM_FLAG_HARDWARE | sys.MFT_ENUM_FLAG_SORTANDFILTER
	}
	if encoder {
		category = sys.MFT_CATEGORY_VIDEO_ENCODER
		in, out = out, in
		flags = sys.MFT_ENUM_FLAG_HARDWARE | sys.MFT_ENUM_FLAG_SORTANDFILTER
	}
	var arr **sys.IMFActivate
	var n uint32
	if hr := sys.MFTEnumEx(category, flags, &in, &out, &arr, &n); hr.Failed() {
		return nil, mfUnavailable("MFTEnumEx", hr)
	}
	if arr != nil {
		defer sys.CoTaskMemFree(unsafe.Pointer(arr))
	}
	if n == 0 || arr == nil {
		return nil, fmt.Errorf("%w: no appropriate codec MFT", frame.ErrSurfaceUnavailable)
	}
	return append([]*sys.IMFActivate(nil), unsafe.Slice(arr, n)...), nil
}
func attachMF(a *sys.IMFActivate, d *mfDevice, encoder bool) (*mfTransform, error) {
	return attachMFMode(a, d, encoder, false)
}
func attachMFMode(a *sys.IMFActivate, d *mfDevice, encoder, allowAsync bool) (m *mfTransform, err error) {
	m = &mfTransform{}
	defer func() {
		if err != nil {
			m.close()
			m = nil
		}
	}()
	if hr := a.ActivateObject(&sys.IID_IMFTransform, unsafe.Pointer(&m.t)); hr.Failed() || m.t == nil {
		return m, mfUnavailable("activate MFT", hr)
	}
	m.activation = a
	a.Attributes().Unknown().AddRef()
	var attrs *sys.IMFAttributes
	if hr := m.t.GetAttributes(&attrs); hr.Failed() || attrs == nil {
		return m, mfUnavailable("GetAttributes", hr)
	}
	defer attrs.Release()
	aware, _ := attrs.UINT32(&sys.MF_SA_D3D11_AWARE)
	if aware == 0 {
		return m, fmt.Errorf("%w: MFT is not D3D11 aware", frame.ErrSurfaceUnavailable)
	}
	async, _ := attrs.UINT32(&sys.MF_TRANSFORM_ASYNC)
	if async != 0 {
		if !encoder && !allowAsync {
			return m, fmt.Errorf("%w: synchronous low-delay H264 decoder required", frame.ErrSurfaceUnavailable)
		}
		if hr := attrs.SetUINT32(&sys.MF_TRANSFORM_ASYNC_UNLOCK, 1); hr.Failed() {
			return m, mfUnavailable("unlock async transform", hr)
		}
		if hr := m.t.Unknown().QueryInterface(&sys.IID_IMFMediaEventGenerator, unsafe.Pointer(&m.events)); hr.Failed() || m.events == nil {
			return m, mfUnavailable("query async event generator", hr)
		}
	}
	attrs.SetUINT32(&sys.MF_LOW_LATENCY, 1)
	if hr := m.t.SetD3DManager(d.manager); hr.Failed() {
		return m, mfUnavailable("SetD3DManager", hr)
	}
	if hr := m.t.GetStreamIDs(1, &m.in, 1, &m.out); hr.Failed() && hr != sys.E_NOTIMPL {
		return m, mfCheck("GetStreamIDs", hr)
	}
	return m, nil
}
func (m *mfTransform) close() {
	if m == nil {
		return
	}
	if m.t != nil {
		m.t.ProcessMessage(sys.MFT_MESSAGE_COMMAND_FLUSH, 0)
		m.t.ProcessMessage(sys.MFT_MESSAGE_NOTIFY_END_STREAMING, 0)
	}
	m.events.Release()
	if m.activation != nil {
		m.activation.ShutdownObject()
		m.activation.Release()
	}
	m.t.Release()
}
func (m *mfTransform) start() error {
	for _, v := range []uint32{sys.MFT_MESSAGE_NOTIFY_BEGIN_STREAMING, sys.MFT_MESSAGE_NOTIFY_START_OF_STREAM} {
		if hr := m.t.ProcessMessage(v, 0); hr.Failed() && hr != sys.E_NOTIMPL {
			return mfCheck("start stream", hr)
		}
	}
	return nil
}
func (m *mfTransform) outputInfo() error {
	return mfCheck("GetOutputStreamInfo", m.t.GetOutputStreamInfo(m.out, &m.output))
}
func (m *mfTransform) chooseOutput(sub *sys.GUID, validate func(*sys.IMFMediaType) error) error {
	for i := uint32(0); i < 128; i++ {
		var mt *sys.IMFMediaType
		hr := m.t.GetOutputAvailableType(m.out, i, &mt)
		if hr == sys.MF_E_NO_MORE_TYPES {
			break
		}
		if hr.Failed() || mt == nil {
			return mfCheck("GetOutputAvailableType", hr)
		}
		s, ok := mt.Attributes().GUID(&sys.MF_MT_SUBTYPE)
		if ok && s == *sub && validate(mt) == nil {
			hr = m.t.SetOutputType(m.out, mt, 0)
			mt.Release()
			if hr == sys.S_OK {
				return m.outputInfo()
			}
			continue
		}
		mt.Release()
	}
	return fmt.Errorf("%w: compatible MFT output unavailable", frame.ErrSurfaceUnavailable)
}
func newMFType(sub *sys.GUID, size image.Point, fps uint32) (*sys.IMFMediaType, error) {
	var mt *sys.IMFMediaType
	if hr := sys.MFCreateMediaType(&mt); hr.Failed() {
		return nil, mfCheck("MFCreateMediaType", hr)
	}
	a := mt.Attributes()
	for _, hr := range []sys.HRESULT{
		a.SetGUID(&sys.MF_MT_MAJOR_TYPE, &sys.MFMediaType_Video),
		a.SetGUID(&sys.MF_MT_SUBTYPE, sub),
		a.SetUINT64(&sys.MF_MT_FRAME_SIZE, uint64(size.X)<<32|uint64(size.Y)),
		a.SetUINT32(&sys.MF_MT_INTERLACE_MODE, sys.MFVideoInterlace_Progressive),
	} {
		if hr.Failed() {
			mt.Release()
			return nil, mfCheck("set media type", hr)
		}
	}
	if fps != 0 {
		for _, hr := range []sys.HRESULT{a.SetUINT64(&sys.MF_MT_FRAME_RATE, uint64(fps)<<32|1000), a.SetUINT64(&sys.MF_MT_PIXEL_ASPECT_RATIO, 1<<32|1)} {
			if hr.Failed() {
				mt.Release()
				return nil, mfCheck("set frame rate", hr)
			}
		}
	}
	return mt, nil
}
func sampleWithBuffer(buf *sys.IMFMediaBuffer, pts, duration int64) (*sys.IMFSample, error) {
	var s *sys.IMFSample
	if hr := sys.MFCreateSample(&s); hr.Failed() || s == nil {
		return nil, mfCheck("MFCreateSample", hr)
	}
	for _, hr := range []sys.HRESULT{s.AddBuffer(buf), s.SetSampleTime(pts)} {
		if hr.Failed() {
			s.Release()
			return nil, mfCheck("sample buffer/time", hr)
		}
	}
	if duration != 0 {
		if hr := s.SetSampleDuration(duration); hr.Failed() {
			s.Release()
			return nil, mfCheck("sample duration", hr)
		}
	}
	return s, nil
}
func compressedSample(data []byte, pts int64) (*sys.IMFSample, error) {
	if len(data) == 0 || len(data) > maxCompressedAU {
		return nil, errors.New("hwcodec: invalid compressed data")
	}
	var b *sys.IMFMediaBuffer
	if hr := sys.MFCreateMemoryBuffer(uint32(len(data)), &b); hr.Failed() {
		return nil, mfCheck("MFCreateMemoryBuffer", hr)
	}
	defer b.Release()
	var p *byte
	var capacity, actual uint32
	if hr := b.Lock(&p, &capacity, &actual); hr.Failed() {
		return nil, mfCheck("Lock compressed input", hr)
	}
	if p == nil || capacity < uint32(len(data)) {
		b.Unlock()
		return nil, errors.New("hwcodec: short compressed input")
	}
	copy(unsafe.Slice(p, len(data)), data)
	b.Unlock()
	if hr := b.SetCurrentLength(uint32(len(data))); hr.Failed() {
		return nil, mfCheck("SetCurrentLength", hr)
	}
	return sampleWithBuffer(b, pts, 0)
}
func nativeTextureSample(t *sys.ID3D11Texture2D, sub uint32, pts, duration int64) (*sys.IMFSample, error) {
	var b *sys.IMFMediaBuffer
	if hr := sys.MFCreateDXGISurfaceBuffer(t, sub, &b); hr.Failed() || b == nil {
		return nil, mfUnavailable("MFCreateDXGISurfaceBuffer", hr)
	}
	defer b.Release()
	n, hr := b.MaxLength()
	if hr.Failed() || n == 0 {
		return nil, fmt.Errorf("hwcodec: native sample length: %s", hr)
	}
	if hr := b.SetCurrentLength(n); hr.Failed() {
		return nil, mfCheck("native sample length", hr)
	}
	return sampleWithBuffer(b, pts, duration)
}
func (m *mfTransform) processOutput(own *sys.IMFSample) (*sys.IMFSample, sys.HRESULT, uint32) {
	out := sys.MFT_OUTPUT_DATA_BUFFER{StreamID: m.out, Sample: own}
	var status uint32
	hr := m.t.ProcessOutput(0, 1, &out, &status)
	out.Events.Release()
	if own != out.Sample {
		own.Release()
	}
	if hr.Failed() {
		out.Sample.Release()
		out.Sample = nil
	}
	return out.Sample, hr, out.Status
}
func mfSleep(ctx context.Context) error {
	t := time.NewTimer(time.Millisecond)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
