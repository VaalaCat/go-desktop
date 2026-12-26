//go:build windows && (amd64 || arm64)

package hwcodec

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"io"
	"sync"
	"time"
	"unsafe"

	"github.com/VaalaCat/go-desktop/codec/h264"
	sys "github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/mfapi"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
)

// SurfaceDecoderFactory configures a D3D11-aware decoder MFT and requires
// a compatible DXVA H264 hardware profile and native NV12 output samples.
// No CPU-buffer fallback is implemented. The renderer receives the texture
// and array subresource and retains the sample until GPU completion.
func SurfaceDecoderFactory(ctx context.Context, size image.Point) (h264.SurfaceDecoder, error) {
	if err := (frame.SurfaceDesc{Kind: frame.SurfaceD3D11Texture, Format: frame.SurfaceNV12, Size: size}).Validate(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	w, err := startMF()
	if err != nil {
		return nil, err
	}
	spec, _ := mfSpec(media.H264)
	d := &mfSurfaceDecoder{worker: w, size: size, spec: spec}
	err = w.run(func() error {
		dev, err := newMFDevice(nil)
		if err != nil {
			return err
		}
		d.device = dev
		if !dev.supportsH264(size) {
			return fmt.Errorf("%w: no DXVA NV12 H264 profile at %v", frame.ErrSurfaceUnavailable, size)
		}
		cands, err := enumerateMF(false)
		if err != nil {
			return err
		}
		defer func() {
			for _, a := range cands {
				a.Release()
			}
		}()
		var failures []error
		for _, a := range cands {
			m, err := attachMF(a, dev, false)
			if err == nil {
				err = d.configure(m)
			}
			if err == nil {
				d.transform = m
				return nil
			}
			m.close()
			failures = append(failures, err)
		}
		return fmt.Errorf("%w: no native H264 decoder: %w", frame.ErrSurfaceUnavailable, errors.Join(failures...))
	})
	if err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

type mfSurfaceDecoder struct {
	mu                sync.Mutex
	worker            *mfWorker
	device            *mfDevice
	transform         *mfTransform
	size              image.Point
	spec              mfVideoSpec
	sequence          uint64
	active            int
	closed, failed    bool
	lowLatencyHR      sys.HRESULT
	rangeMode, matrix uint32
}

func (d *mfSurfaceDecoder) configure(m *mfTransform) error {
	d.lowLatencyHR = sys.E_NOTIMPL
	var decAPI *sys.ICodecAPI
	if m.t.Unknown().QueryInterface(&sys.IID_ICodecAPI, unsafe.Pointer(&decAPI)) == sys.S_OK && decAPI != nil {
		v := sys.VariantUI4(1)
		if d.spec.codec == media.H264 {
			decAPI.SetValue(&sys.CODECAPI_AVDecVideoAcceleration_H264, &v)
		}
		d.lowLatencyHR = decAPI.SetValue(&sys.CODECAPI_AVLowLatencyMode, &v)
		decAPI.Release()
	}
	mt, err := newMFType(&d.spec.subtype, d.size, 0)
	if err != nil {
		return err
	}
	defer mt.Release()
	// Our real-time desktop transport carries complete primary pictures.
	// Explicit NAL length metadata informs Microsoft MFT of AU boundaries.
	if d.spec.nal {
		if hr := mt.Attributes().SetUINT32(&sys.MF_NALU_LENGTH_SET, 1); hr.Failed() {
			return mfCheck("decoder MF_NALU_LENGTH_SET", hr)
		}
	}
	if d.spec.codec == media.H265 {
		if hr := mt.Attributes().SetUINT32(&sys.MF_MT_MPEG2_PROFILE, d.spec.profile); hr.Failed() {
			return mfCheck("decoder HEVC Main profile", hr)
		}
	}
	mt.Attributes().SetUINT32(&sys.MF_MT_INTERLACE_MODE, sys.MFVideoInterlace_Progressive)
	if hr := m.t.SetInputType(m.in, mt, 0); hr.Failed() {
		return mfCheck("decoder SetInputType", hr)
	}
	if err = d.selectOutput(m); err != nil {
		return err
	}
	return m.start()
}

// Reject non-origin crop; texture descriptor uses visible size at origin.
func (d *mfSurfaceDecoder) geometry(mt *sys.IMFMediaType) error {
	a := mt.Attributes()
	if size, ok := a.UINT64(&sys.MF_MT_FRAME_SIZE); ok {
		w, h := int(size>>32), int(uint32(size))
		if w < d.size.X || h < d.size.Y || w > d.size.X+64 || h > d.size.Y+64 {
			return errors.New("hwcodec: unexpected decoded size")
		}
	}
	for _, key := range []*sys.GUID{&sys.MF_MT_MINIMUM_DISPLAY_APERTURE, &sys.MF_MT_GEOMETRIC_APERTURE} {
		if b, ok := a.Blob(key); ok {
			if len(b) != 16 || binary.LittleEndian.Uint32(b[:4]) != 0 || binary.LittleEndian.Uint32(b[4:8]) != 0 || int(binary.LittleEndian.Uint32(b[8:12])) != d.size.X || int(binary.LittleEndian.Uint32(b[12:16])) != d.size.Y {
				return errors.New("hwcodec: unsupported decoder crop")
			}
			break
		}
	}
	return nil
}
func (d *mfSurfaceDecoder) selectOutput(m *mfTransform) error {
	if err := m.chooseOutput(&sys.MFVideoFormat_NV12, d.geometry); err != nil {
		return err
	}
	if m.output.Flags&(sys.MFT_OUTPUT_STREAM_PROVIDES_SAMPLES|sys.MFT_OUTPUT_STREAM_CAN_PROVIDE_SAMPLES) == 0 {
		return fmt.Errorf("%w: decoder does not provide native samples", frame.ErrSurfaceUnavailable)
	}
	var mt *sys.IMFMediaType
	if m.t.GetOutputCurrentType(m.out, &mt) == sys.S_OK && mt != nil {
		d.rangeMode, _ = mt.Attributes().UINT32(&sys.MF_MT_VIDEO_NOMINAL_RANGE)
		d.matrix, _ = mt.Attributes().UINT32(&sys.MF_MT_YUV_MATRIX)
		mt.Release()
	}
	return nil
}
func (d *mfSurfaceDecoder) DecodeSurface(ctx context.Context, au []byte) (out frame.SurfaceFrame, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.failed {
		return out, io.ErrClosedPipe
	}
	if err = ctx.Err(); err != nil {
		return out, err
	}
	if d.active >= 8 {
		return out, fmt.Errorf("%w: Windows native decode leases exhausted", frame.ErrSurfaceUnavailable)
	}
	if len(au) == 0 || len(au) > maxCompressedAU {
		return out, errors.New("hwcodec: invalid compressed access unit")
	}
	if d.sequence == 0 {
		if err = h264.ValidateStart(au); err != nil {
			return out, err
		}
	}
	_, _, payload, idr, err := surfaceAU(au)
	if err != nil || len(payload) == 0 {
		return out, errors.New("hwcodec: expected complete H264 picture")
	}
	sampleData, naluInfo, err := mfNALSample(au)
	if err != nil {
		return out, err
	}
	pts := int64(d.sequence) * 333333
	err = d.worker.run(func() error {
		m := d.transform
		s, err := compressedSample(sampleData, pts)
		if err != nil {
			return err
		}
		defer s.Release()
		if hr := s.Attributes().SetBlob(&sys.MF_NALU_LENGTH_INFORMATION, naluInfo); hr.Failed() {
			return mfCheck("decoder NAL length info", hr)
		}
		if idr {
			s.Attributes().SetUINT32(&sys.MFSampleExtension_CleanPoint, 1)
		}
		if d.sequence == 0 {
			s.Attributes().SetUINT32(&sys.MFSampleExtension_Discontinuity, 1)
		}
		if hr := m.t.ProcessInput(m.in, s, 0); hr.Failed() {
			return mfCheck("decoder ProcessInput", hr)
		}
		for i := 0; i < 4; i++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			got, hr, status := m.processOutput(nil)
			if hr == sys.MF_E_TRANSFORM_STREAM_CHANGE || (hr == sys.S_OK && got == nil && status&sys.MFT_OUTPUT_DATA_BUFFER_NO_SAMPLE == sys.MFT_OUTPUT_DATA_BUFFER_FORMAT_CHANGE) {
				got.Release()
				if err = d.selectOutput(m); err != nil {
					return err
				}
				continue
			}
			if hr.Failed() || got == nil {
				got.Release()
				return fmt.Errorf("hwcodec: decoder did not return one low-delay picture: %s (NAL metadata supplied, low-latency property %s)", hr, d.lowLatencyHR)
			}
			var actual int64
			if got.GetSampleTime(&actual) != sys.S_OK || actual != pts {
				got.Release()
				return errors.New("hwcodec: delayed/stale MF decoded sample")
			}
			out, err = d.leaseOutput(got)
			return err
		}
		return errors.New("hwcodec: repeated decoder stream change")
	})
	if err != nil {
		d.failed = true
	}
	return out, err
}

// leaseOutput consumes got on success and failure; called under d.mu on the
// worker. Keep the actual IMFSample and texture alive until all Surface leases
// close, not merely until the generic Picture is closed.
func (d *mfSurfaceDecoder) leaseOutput(got *sys.IMFSample) (frame.SurfaceFrame, error) {
	var b *sys.IMFMediaBuffer
	if hr := got.GetBufferByIndex(0, &b); hr.Failed() || b == nil {
		got.Release()
		return frame.SurfaceFrame{}, mfUnavailable("decoded media buffer", hr)
	}
	defer b.Release()
	var dx *sys.IMFDXGIBuffer
	if hr := b.Unknown().QueryInterface(&sys.IID_IMFDXGIBuffer, unsafe.Pointer(&dx)); hr.Failed() || dx == nil {
		got.Release()
		return frame.SurfaceFrame{}, mfUnavailable("decoder returned non-DXGI memory", hr)
	}
	defer dx.Release()
	var tex *sys.ID3D11Texture2D
	if hr := dx.GetResource(&sys.IID_ID3D11Texture2D, unsafe.Pointer(&tex)); hr.Failed() || tex == nil {
		got.Release()
		return frame.SurfaceFrame{}, mfUnavailable("decoded D3D11 texture", hr)
	}
	var sub uint32
	if hr := dx.GetSubresourceIndex(&sub); hr.Failed() {
		tex.Release()
		got.Release()
		return frame.SurfaceFrame{}, mfCheck("GetSubresourceIndex", hr)
	}
	actualDevice := tex.Device()
	if !sameMFDevice(actualDevice, d.device.dev) {
		actualDevice.Release()
		tex.Release()
		got.Release()
		return frame.SurfaceFrame{}, fmt.Errorf("%w: decoder returned texture on unexpected D3D11 device", frame.ErrSurfaceUnavailable)
	}
	actualDevice.Release()
	var desc sys.D3D11_TEXTURE2D_DESC
	tex.GetDesc(&desc)
	if desc.Format != sys.DXGI_FORMAT_NV12 || desc.Width < uint32(d.size.X) || desc.Height < uint32(d.size.Y) || desc.Width > uint32(d.size.X+64) || desc.Height > uint32(d.size.Y+64) || desc.MipLevels != 1 || desc.SampleCount != 1 || desc.CPUAccessFlags != 0 || sub >= desc.ArraySize {
		tex.Release()
		got.Release()
		return frame.SurfaceFrame{}, fmt.Errorf("%w: invalid native NV12 output", frame.ErrSurfaceUnavailable)
	}
	// Retain the entire IMFSample, not merely its texture. The MFT
	// must not recycle this array slice until the renderer is done.
	h := frame.D3D11TextureHandle{Device: uintptr(unsafe.Pointer(d.device.dev)), Texture: uintptr(unsafe.Pointer(tex)), AdapterLUID: d.device.luid, Subresource: sub}
	lease, err := frame.NewSurface(frame.SurfaceDesc{Kind: frame.SurfaceD3D11Texture, Format: frame.SurfaceNV12, Size: d.size, Device: fmt.Sprintf("%016x", d.device.luid)}, h, nil, func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		_ = d.worker.run(func() error { tex.Release(); got.Release(); return nil })
		d.active--
		if d.closed && d.active == 0 {
			d.shutdown()
		}
	})
	if err != nil {
		tex.Release()
		got.Release()
		return frame.SurfaceFrame{}, err
	}
	d.active++
	d.sequence++
	return frame.SurfaceFrame{Surface: lease, Sequence: d.sequence, Time: time.Now()}, nil
}
func (d *mfSurfaceDecoder) shutdown() {
	if d.worker == nil {
		return
	}
	_ = d.worker.run(func() error { d.transform.close(); d.device.close(); return nil })
	d.worker.close()
	d.worker = nil
}
func (d *mfSurfaceDecoder) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil
	}
	d.closed = true
	if d.active == 0 {
		d.shutdown()
	}
	return nil
}
