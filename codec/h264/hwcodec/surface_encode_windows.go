//go:build windows && (amd64 || arm64)

package hwcodec

import (
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"math"
	"sync"
	"time"
	"unsafe"

	"github.com/VaalaCat/go-desktop/codec/h264"
	sys "github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/mfapi"
	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/mfwire"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
)

// SurfaceEncoderFactory selects only registered hardware encoder MFTs,
// requires D3D11 support and sends DXGI media samples. BGRA Desktop
// Duplication input is converted to NV12 on the source GPU, never mapped
// into Go. NV12 on the same compatible device can be wrapped directly.
func SurfaceEncoderFactory(o Options) h264.SurfaceEncoderFactory {
	if o.FPS == 0 {
		o.FPS = 30
	}
	if o.Bitrate == 0 {
		o.Bitrate = 4_000_000
	}
	if o.KeyframeInterval == 0 {
		o.KeyframeInterval = 60
	}
	return func(ctx context.Context, size image.Point) (h264.SurfaceEncoder, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := (frame.SurfaceDesc{Kind: frame.SurfaceD3D11Texture, Format: frame.SurfaceNV12, Size: size}).Validate(); err != nil {
			return nil, err
		}
		if size.X%2 != 0 || size.Y%2 != 0 || o.FPS < 1 || o.FPS > 120 || math.IsNaN(o.FPS) || o.Bitrate < 1000 || o.Bitrate > 100_000_000 || o.KeyframeInterval < 1 || o.KeyframeInterval > 10000 {
			return nil, errors.New("hwcodec: invalid native encoder settings")
		}
		w, err := startMF()
		if err != nil {
			return nil, err
		}
		spec, _ := mfSpec(media.H264)
		return &mfSurfaceEncoder{worker: w, size: size, o: o, spec: spec, fps: uint32(math.Round(o.FPS * 1000)), duration: int64(math.Round(10_000_000 / o.FPS))}, nil
	}
}

// SurfaceRegionEncoderFactory uses D3D11 VideoProcessorBlt source rect
// to produce an ROI-sized NV12 surface on the same GPU, without CPU Map.
func SurfaceRegionEncoderFactory(o Options) h264.SurfaceRegionEncoderFactory {
	return func(ctx context.Context, source image.Point, roi image.Rectangle) (h264.SurfaceEncoder, error) {
		if err := h264.ValidateRegionGeometry(source, roi); err != nil {
			return nil, err
		}
		enc, err := SurfaceEncoderFactory(o)(ctx, roi.Size())
		if err != nil {
			return nil, err
		}
		e := enc.(*mfSurfaceEncoder)
		e.sourceSize, e.region = source, roi
		return e, nil
	}
}
func (e *mfSurfaceEncoder) inputSize() image.Point {
	if !e.region.Empty() {
		return e.sourceSize
	}
	return e.size
}
func (e *mfSurfaceEncoder) inputRegion() image.Rectangle {
	if !e.region.Empty() {
		return e.region
	}
	return image.Rectangle{Max: e.size}
}

type mfSurfaceEncoder struct {
	mu                      sync.Mutex
	worker                  *mfWorker
	device                  *mfDevice
	transform               *mfTransform
	vpp                     *sys.VideoProcessor
	size                    image.Point
	sourceSize              image.Point
	region                  image.Rectangle
	o                       Options
	spec                    mfVideoSpec
	copyInput               bool
	fps                     uint32
	duration, pts           int64
	credit                  int
	header                  []byte
	lengthSize              int
	lastDTS                 int64
	hasDTS                  bool
	started, closed, failed bool
}

func (e *mfSurfaceEncoder) open(input frame.D3D11TextureHandle) error {
	d, err := newMFDevice(&input)
	if err != nil {
		return err
	}
	e.device = d
	cands, err := enumerateMFCodec(e.spec.subtype, true, true)
	if err != nil {
		return err
	}
	defer func() {
		for _, a := range cands {
			a.Release()
		}
	}()
	var fails []error
	for _, a := range cands {
		m, err := attachMF(a, d, true)
		if err == nil {
			err = e.configure(m)
		}
		if err == nil {
			e.transform = m
			return nil
		}
		m.close()
		fails = append(fails, err)
	}
	return fmt.Errorf("%w: no compatible D3D11 hardware encoder: %w", frame.ErrSurfaceUnavailable, errors.Join(fails...))
}
func (e *mfSurfaceEncoder) configure(m *mfTransform) error {
	e.header = nil
	e.lengthSize = 4
	var api *sys.ICodecAPI
	if hr := m.t.Unknown().QueryInterface(&sys.IID_ICodecAPI, unsafe.Pointer(&api)); hr.Failed() || api == nil {
		return mfUnavailable("ICodecAPI low latency controls", hr)
	}
	defer api.Release()
	v := sys.VariantBool(true)
	if hr := api.SetValue(&sys.CODECAPI_AVLowLatencyMode, &v); hr.Failed() {
		v = sys.VariantUI4(1)
		if hr = api.SetValue(&sys.CODECAPI_AVLowLatencyMode, &v); hr.Failed() {
			if e.spec.codec == media.H264 {
				return mfUnavailable("low latency mode", hr)
			}
			v = sys.VariantBool(true)
			if hr = api.SetValue(&sys.CODECAPI_AVEncCommonLowLatency, &v); hr.Failed() {
				v = sys.VariantUI4(1)
				if hr = api.SetValue(&sys.CODECAPI_AVEncCommonLowLatency, &v); hr.Failed() {
					return mfUnavailable("low latency mode", hr)
				}
			}
		}
	}
	v = sys.VariantUI4(0)
	api.SetValue(&sys.CODECAPI_AVEncMPVDefaultBPictureCount, &v)
	v = sys.VariantUI4(uint32(e.o.KeyframeInterval))
	api.SetValue(&sys.CODECAPI_AVEncMPVGOPSize, &v)
	v = sys.VariantUI4(uint32(e.o.Bitrate))
	api.SetValue(&sys.CODECAPI_AVEncCommonMeanBitRate, &v)
	v = sys.VariantBool(true)
	api.SetValue(&sys.CODECAPI_AVEncCommonRealTime, &v)
	out, err := newMFType(&e.spec.subtype, e.size, e.fps)
	if err != nil {
		return err
	}
	defer out.Release()
	props := []sys.HRESULT{out.Attributes().SetUINT32(&sys.MF_MT_AVG_BITRATE, uint32(e.o.Bitrate))}
	if e.spec.profile != 0 {
		props = append(props, out.Attributes().SetUINT32(&sys.MF_MT_MPEG2_PROFILE, e.spec.profile))
	}
	for _, hr := range props {
		if hr.Failed() {
			return mfCheck("encoder output properties", hr)
		}
	}
	if hr := m.t.SetOutputType(m.out, out, 0); hr.Failed() {
		return mfCheck("encoder SetOutputType", hr)
	}
	in, err := newMFType(&sys.MFVideoFormat_NV12, e.size, e.fps)
	if err != nil {
		return err
	}
	defer in.Release()
	a := in.Attributes()
	for _, hr := range []sys.HRESULT{
		a.SetUINT32(&sys.MF_MT_DEFAULT_STRIDE, uint32(e.size.X)),
		a.SetUINT32(&sys.MF_MT_VIDEO_PRIMARIES, sys.MFVideoPrimaries_BT709),
		a.SetUINT32(&sys.MF_MT_TRANSFER_FUNCTION, sys.MFVideoTransFunc_709),
		a.SetUINT32(&sys.MF_MT_YUV_MATRIX, sys.MFVideoTransferMatrix_BT709),
		a.SetUINT32(&sys.MF_MT_VIDEO_NOMINAL_RANGE, sys.MFNominalRange_16_235),
	} {
		if hr.Failed() {
			return mfCheck("encoder input attributes", hr)
		}
	}
	if hr := m.t.SetInputType(m.in, in, 0); hr.Failed() {
		return mfCheck("encoder SetInputType NV12", hr)
	}
	if err = m.outputInfo(); err != nil {
		return err
	}
	e.readHeader(m)
	return m.start()
}
func (e *mfSurfaceEncoder) readHeader(m *mfTransform) {
	var mt *sys.IMFMediaType
	if hr := m.t.GetOutputCurrentType(m.out, &mt); hr.Failed() || mt == nil {
		return
	}
	defer mt.Release()
	if b, ok := mt.Attributes().Blob(&sys.MF_MT_MPEG_SEQUENCE_HEADER); ok {
		if h, n, err := mfCodecHeader(e.spec, b); err == nil {
			e.header, e.lengthSize = h, n
		}
	}
	if e.lengthSize == 0 {
		e.lengthSize = 4
	}
}
func (e *mfSurfaceEncoder) nextEvent(ctx context.Context, want uint32) error {
	if e.transform.events == nil {
		return nil
	}
	if want == sys.METransformNeedInput && e.credit > 0 {
		e.credit--
		return nil
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var ev *sys.IMFMediaEvent
		hr := e.transform.events.GetEvent(sys.MF_EVENT_FLAG_NO_WAIT, &ev)
		if hr == sys.MF_E_NO_EVENTS_AVAILABLE {
			if err := mfSleep(ctx); err != nil {
				return err
			}
			continue
		}
		if hr.Failed() || ev == nil {
			return mfCheck("encoder event", hr)
		}
		var typ uint32
		var status sys.HRESULT
		hr = ev.GetType(&typ)
		if hr == sys.S_OK {
			hr = ev.GetStatus(&status)
		}
		ev.Release()
		if hr.Failed() {
			return mfCheck("event decode", hr)
		}
		if status.Failed() {
			return mfCheck("encoder event status", status)
		}
		if typ == sys.MEError {
			return errors.New("hwcodec: encoder returned MEError")
		}
		if typ == want {
			return nil
		}
		if typ == sys.METransformNeedInput {
			e.credit++
			continue
		}
		if typ == sys.METransformHaveOutput {
			return errors.New("hwcodec: stale output ahead of input credit")
		}
	}
}
func (e *mfSurfaceEncoder) outputSample() (*sys.IMFSample, error) {
	m := e.transform
	if m.output.Flags&(sys.MFT_OUTPUT_STREAM_PROVIDES_SAMPLES|sys.MFT_OUTPUT_STREAM_CAN_PROVIDE_SAMPLES) != 0 {
		return nil, nil
	}
	n := m.output.Size
	if n == 0 {
		n = uint32(e.size.X * e.size.Y * 3 / 2)
	}
	if n > maxCompressedAU {
		return nil, errors.New("hwcodec: excessive encoder output buffer")
	}
	align := uint32(sys.MF_16_BYTE_ALIGNMENT)
	if m.output.Alignment > 1 {
		align = m.output.Alignment - 1
	}
	var b *sys.IMFMediaBuffer
	if hr := sys.MFCreateAlignedMemoryBuffer(n, align, &b); hr.Failed() {
		return nil, mfCheck("encoded buffer allocation", hr)
	}
	defer b.Release()
	var s *sys.IMFSample
	if hr := sys.MFCreateSample(&s); hr.Failed() {
		return nil, mfCheck("output sample allocation", hr)
	}
	if hr := s.AddBuffer(b); hr.Failed() {
		s.Release()
		return nil, mfCheck("output sample buffer", hr)
	}
	return s, nil
}
func (e *mfSurfaceEncoder) pull(pts int64, reset bool) ([]byte, error) {
	return e.pullCorrelated(func(actual int64) (bool, error) {
		if actual != pts {
			return false, errors.New("hwcodec: stale/delayed encoder sample")
		}
		return reset, nil
	}, false)
}

// pullCorrelated shares exact compressed output parsing with the bounded AV1
// queue. A caller may distinguish no current output from hard errors.
var errMFEncoderNoOutput = errors.New("hwcodec: encoder needs more input")

func (e *mfSurfaceEncoder) pullCorrelated(match func(int64) (bool, error), allowDelay bool) ([]byte, error) {
	m := e.transform
	for i := 0; i < 4; i++ {
		own, err := e.outputSample()
		if err != nil {
			return nil, err
		}
		s, hr, status := m.processOutput(own)
		if hr == sys.MF_E_TRANSFORM_STREAM_CHANGE || (hr == sys.S_OK && s == nil && status&sys.MFT_OUTPUT_DATA_BUFFER_NO_SAMPLE == sys.MFT_OUTPUT_DATA_BUFFER_FORMAT_CHANGE) {
			s.Release()
			err = m.chooseOutput(&e.spec.subtype, func(mt *sys.IMFMediaType) error {
				v, ok := mt.Attributes().UINT64(&sys.MF_MT_FRAME_SIZE)
				if ok && v != uint64(e.size.X)<<32|uint64(e.size.Y) {
					return errors.New("hwcodec: encoder resized unexpectedly")
				}
				return nil
			})
			if err != nil {
				return nil, err
			}
			e.readHeader(m)
			// Asynchronous MFTs require a new HaveOutput event after this
			// ProcessOutput call. Do not consume a second output credit.
			if allowDelay && m.events != nil {
				return nil, errMFEncoderNoOutput
			}
			continue
		}
		if allowDelay && (hr == sys.MF_E_TRANSFORM_NEED_MORE_INPUT || hr == sys.S_OK && s == nil) {
			s.Release()
			return nil, errMFEncoderNoOutput
		}
		if hr.Failed() || s == nil {
			s.Release()
			return nil, fmt.Errorf("hwcodec: encoder did not provide one access unit: %s", hr)
		}
		defer s.Release()
		if status&sys.MFT_OUTPUT_DATA_BUFFER_INCOMPLETE != 0 {
			return nil, errors.New("hwcodec: incomplete encoder access unit")
		}
		var actual int64
		if s.GetSampleTime(&actual) != sys.S_OK {
			return nil, errors.New("hwcodec: encoder sample missing timestamp")
		}
		reset, err := match(actual)
		if err != nil {
			return nil, err
		}
		var b *sys.IMFMediaBuffer
		if hr := s.ConvertToContiguousBuffer(&b); hr.Failed() || b == nil {
			return nil, mfCheck("encoded buffer", hr)
		}
		defer b.Release()
		var p *byte
		var cap, n uint32
		if hr := b.Lock(&p, &cap, &n); hr.Failed() {
			return nil, mfCheck("compressed output read", hr)
		}
		if p == nil || n == 0 || n > cap || n > maxCompressedAU {
			b.Unlock()
			return nil, errors.New("hwcodec: invalid encoded buffer size")
		}
		packet := append([]byte(nil), unsafe.Slice(p, int(n))...)
		b.Unlock()
		if reset {
			e.readHeader(m)
		}
		packet, err = mfNormalizePacket(e.spec, packet, e.header, e.lengthSize, reset)
		if err != nil {
			return nil, err
		}
		// Keep real sequence parameters from the compressed picture, even
		// when the MFT omits its output media-type sequence header.
		if e.spec.codec == media.AV1 {
			if h, er := mfwire.AV1Parameters(packet); er == nil && len(h) > 0 {
				e.header = h
			}
		} else if e.spec.codec == media.H265 {
			if h, er := mfwire.HEVCParameters(packet); er == nil && len(h) > 0 {
				_, _, v, s, p, er := mfwire.HEVCShape(h)
				if er == nil && v && s && p {
					e.header = h
				}
			}
		}
		v, ok := s.Attributes().UINT64(&sys.MFSampleExtension_DecodeTimestamp)
		e.hasDTS = ok
		e.lastDTS = int64(v)
		return packet, nil
	}
	return nil, errors.New("hwcodec: repeated encoder stream change")
}

// sampleTexture returns an independently retained compatible texture and
// its subresource. The temporary VPP result has exact visible dimensions.
func (e *mfSurfaceEncoder) sampleTexture(d frame.SurfaceDesc, h frame.D3D11TextureHandle) (*sys.ID3D11Texture2D, uint32, error) {
	t, err := e.device.importTexture(h)
	if err != nil {
		return nil, 0, err
	}
	actual := t.Device()
	if !sameMFDevice(actual, e.device.dev) {
		actual.Release()
		t.Release()
		return nil, 0, fmt.Errorf("%w: source texture device mismatch", frame.ErrSurfaceUnavailable)
	}
	actual.Release()
	var desc sys.D3D11_TEXTURE2D_DESC
	t.GetDesc(&desc)
	if desc.Width < uint32(e.inputSize().X) || desc.Height < uint32(e.inputSize().Y) || desc.MipLevels != 1 || h.Subresource >= desc.ArraySize || desc.SampleCount != 1 || desc.CPUAccessFlags != 0 {
		t.Release()
		return nil, 0, fmt.Errorf("%w: invalid D3D11 native texture layout", frame.ErrSurfaceUnavailable)
	}
	if !e.copyInput && e.region.Empty() && d.Format == frame.SurfaceNV12 && desc.Format == sys.DXGI_FORMAT_NV12 && desc.Width == uint32(e.size.X) && desc.Height == uint32(e.size.Y) {
		return t, h.Subresource, nil
	}
	defer t.Release()
	if !(d.Format == frame.SurfaceBGRA && desc.Format == sys.DXGI_FORMAT_B8G8R8A8_UNORM || d.Format == frame.SurfaceNV12 && desc.Format == sys.DXGI_FORMAT_NV12) {
		return nil, 0, fmt.Errorf("%w: unexpected texture format", frame.ErrSurfaceUnavailable)
	}
	// The generic encoder owns the MFT input texture until the transform
	// releases its COM sample. For an exact NV12 view, copy on the GPU
	// without a video-processor color conversion; no CPU mapping/upload.
	if e.copyInput && e.region.Empty() && d.Format == frame.SurfaceNV12 && desc.Format == sys.DXGI_FORMAT_NV12 &&
		desc.Width == uint32(e.size.X) && desc.Height == uint32(e.size.Y) && desc.MipLevels == 1 {
		td := sys.D3D11_TEXTURE2D_DESC{Width: desc.Width, Height: desc.Height, MipLevels: 1, ArraySize: 1, Format: desc.Format, SampleCount: 1, Usage: sys.D3D11_USAGE_DEFAULT, BindFlags: sys.D3D11_BIND_RENDER_TARGET}
		var owned *sys.ID3D11Texture2D
		if hr := e.device.dev.CreateTexture2D(&td, &owned); hr.Failed() || owned == nil {
			return nil, 0, mfUnavailable("NV12 GPU snapshot texture allocation", hr)
		}
		e.device.imm.CopySubresource(owned, 0, t, h.Subresource)
		return owned, 0, nil
	}
	if e.vpp == nil {
		e.vpp, err = sys.NewVideoProcessorRegion(e.device.video, e.device.imm, uint32(e.inputSize().X), uint32(e.inputSize().Y), uint32(e.size.X), uint32(e.size.Y), e.fps, 1000)
		if err != nil {
			return nil, 0, err
		}
	}
	outDesc := sys.D3D11_TEXTURE2D_DESC{Width: uint32(e.size.X), Height: uint32(e.size.Y), MipLevels: 1, ArraySize: 1, Format: sys.DXGI_FORMAT_NV12, SampleCount: 1, Usage: sys.D3D11_USAGE_DEFAULT, BindFlags: sys.D3D11_BIND_RENDER_TARGET}
	var out *sys.ID3D11Texture2D
	if hr := e.device.dev.CreateTexture2D(&outDesc, &out); hr.Failed() || out == nil {
		return nil, 0, mfUnavailable("NV12 GPU texture allocation", hr)
	}
	if err = e.vpp.ConvertRegion(t, out, h.Subresource, e.inputRegion()); err != nil {
		out.Release()
		return nil, 0, err
	}
	return out, 0, nil
}
func (e *mfSurfaceEncoder) EncodeSurface(ctx context.Context, f frame.SurfaceFrame, reset bool) ([]byte, error) {
	return e.encodeSurfaceAt(ctx, f, reset, nil)
}
func (e *mfSurfaceEncoder) encodeSurfaceAt(ctx context.Context, f frame.SurfaceFrame, reset bool, timestamp *int64) (packet []byte, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed || e.failed {
		return nil, io.ErrClosedPipe
	}
	lease, err := f.Surface.Retain()
	if err != nil {
		return nil, err
	}
	defer lease.Close()
	returnPacket := func(d frame.SurfaceDesc, native any) error {
		h, ok := native.(frame.D3D11TextureHandle)
		if !ok || d.Kind != frame.SurfaceD3D11Texture || d.Size != e.inputSize() {
			return fmt.Errorf("%w: incompatible encoder surface", frame.ErrSurfaceUnavailable)
		}
		return e.worker.run(func() (err error) {
			defer func() {
				if err != nil {
					e.failed = true
					e.shutdownNative()
				}
			}()
			if reset && e.transform != nil {
				e.shutdownNative()
			}
			if e.transform == nil {
				if err = e.open(h); err != nil {
					return err
				}
			}
			wait, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			if err = e.nextEvent(wait, sys.METransformNeedInput); err != nil {
				return fmt.Errorf("native MF encoder waiting for input credit: %w", err)
			}
			cancel()
			tex, sub, err := e.sampleTexture(d, h)
			if err != nil {
				return err
			}
			defer tex.Release()
			// GPU VPP and MFT use the same protected device. Native sample
			// takes a COM reference; source lease survives until output or
			// flush on error, preventing producer texture reuse.
			pts := e.pts
			if timestamp != nil {
				pts = *timestamp
			}
			s, err := nativeTextureSample(tex, sub, pts, e.duration)
			if err != nil {
				return err
			}
			defer s.Release()
			if !e.started {
				s.Attributes().SetUINT32(&sys.MFSampleExtension_Discontinuity, 1)
			}
			if hr := e.transform.t.ProcessInput(e.transform.in, s, 0); hr.Failed() {
				return mfCheck("encoder native ProcessInput", hr)
			}
			outWait, outCancel := context.WithTimeout(ctx, 3*time.Second)
			defer outCancel()
			if err = e.nextEvent(outWait, sys.METransformHaveOutput); err != nil {
				return fmt.Errorf("native MF encoder waiting for output after ProcessInput: %w", err)
			}
			packet, err = e.pull(pts, !e.started || reset)
			if err != nil {
				return err
			}
			e.started = true
			if timestamp == nil {
				e.pts += e.duration
			}
			return nil
		})
	}
	err = lease.Use(ctx, returnPacket)
	if err != nil {
		return nil, err
	}
	return packet, nil
}
func (e *mfSurfaceEncoder) shutdownNative() {
	e.transform.close()
	e.transform = nil
	if e.vpp != nil {
		e.vpp.Close()
		e.vpp = nil
	}
	e.device.close()
	e.device = nil
	e.credit = 0
	e.header = nil
	e.lengthSize = 4
	e.pts = 0
	e.started = false
	e.hasDTS = false
	e.lastDTS = 0
}
func (e *mfSurfaceEncoder) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil
	}
	e.closed = true
	_ = e.worker.run(func() error { e.shutdownNative(); return nil })
	e.worker.close()
	return nil
}
