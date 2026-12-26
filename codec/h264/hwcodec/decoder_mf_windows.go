//go:build windows && (amd64 || arm64)

package hwcodec

import (
	"context"
	"errors"
	"fmt"
	"github.com/VaalaCat/go-desktop/codec/h264"
	sys "github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/mfapi"
	"github.com/VaalaCat/go-desktop/frame"
	hw "github.com/shibukawa/hwmediacodec"
	"image"
	"sync"
	"unsafe"
)

// DecoderFactory preserves an available NVIDIA hardware decoder. For a known
// Media Foundation desktop geometry, use the same explicit complete-AU native
// decoder as the user's GPU path followed by an explicit CPU BGRA readback.
// It avoids the generic MF adapter's indefinite wait for output on first AU.
func DecoderFactory(ctx context.Context, size image.Point) (h264.Decoder, error) {
	if size.X <= 0 || size.Y <= 0 {
		return defaultDecoderFactory(ctx, size)
	}
	caps, e := hw.Probe(ctx)
	if e == nil {
		for _, c := range caps {
			if c.Hardware && c.Codec == hw.H264 && c.Direction == hw.Decode && c.Backend != "mediafoundation" {
				return defaultDecoderFactory(ctx, size)
			}
		}
	}
	d, err := MFCPUDecoderFactory(ctx, size)
	if err == nil {
		return d, nil
	}
	// Only pre-stream factory failure can select another hardware backend.
	// Do not silently change decoder midstream or manufacture a decoded frame.
	fallback, e := defaultDecoderFactory(ctx, size)
	if e != nil {
		return nil, errors.Join(err, e)
	}
	return fallback, nil
}
func MFCPUDecoderFactory(ctx context.Context, size image.Point) (h264.Decoder, error) {
	enc, e := SurfaceDecoderFactory(ctx, size)
	if e != nil {
		return nil, e
	}
	return &mfCPUDecoder{native: enc.(*mfSurfaceDecoder)}, nil
}

type mfCPUDecoder struct {
	mu       sync.Mutex
	native   *mfSurfaceDecoder
	readback mfCPUReadback
	closed   bool
}

func (d *mfCPUDecoder) Decode(ctx context.Context, au []byte) (out *frame.Buffer, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil, frame.ErrSurfaceUnavailable
	}
	f, e := d.native.DecodeSurface(ctx, au)
	if e != nil {
		return nil, fmt.Errorf("MF complete-AU decoder: %w", e)
	}
	defer f.Close()
	return d.readback.read(ctx, d.native, f.Surface)
}

// Shared by the legacy low-delay H264 adapter and the generic queued
// decoder. Only an explicit CPU output request maps this staging texture.
type mfCPUReadback struct {
	staging *sys.ID3D11Texture2D
	coded   image.Point
}

func (d *mfCPUReadback) read(ctx context.Context, n *mfSurfaceDecoder, surface *frame.Surface) (out *frame.Buffer, e error) {
	e = surface.Use(ctx, func(desc frame.SurfaceDesc, handle any) error {
		h, ok := handle.(frame.D3D11TextureHandle)
		if !ok || desc.Kind != frame.SurfaceD3D11Texture || desc.Format != frame.SurfaceNV12 {
			return frame.ErrSurfaceUnavailable
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		return n.worker.run(func() error {
			tex := (*sys.ID3D11Texture2D)(unsafe.Pointer(h.Texture))
			if tex == nil {
				return frame.ErrSurfaceUnavailable
			}
			var td sys.D3D11_TEXTURE2D_DESC
			tex.GetDesc(&td)
			w, hh := int(td.Width), int(td.Height)
			if td.Format != sys.DXGI_FORMAT_NV12 || td.MipLevels != 1 || td.SampleCount != 1 || h.Subresource >= td.ArraySize || w < desc.Size.X || hh < desc.Size.Y || w%2 != 0 || hh%2 != 0 {
				return fmt.Errorf("%w: unsupported readback geometry", frame.ErrSurfaceUnavailable)
			}
			if d.staging == nil || d.coded != image.Pt(w, hh) {
				d.staging.Release()
				d.staging = nil
				st := sys.D3D11_TEXTURE2D_DESC{Width: td.Width, Height: td.Height, MipLevels: 1, ArraySize: 1, Format: td.Format, SampleCount: 1, Usage: sys.D3D11_USAGE_STAGING, CPUAccessFlags: sys.D3D11_CPU_ACCESS_READ}
				if hr := n.device.dev.CreateTexture2D(&st, &d.staging); hr.Failed() || d.staging == nil {
					return mfUnavailable("NV12 staging", hr)
				}
				d.coded = image.Pt(w, hh)
			}
			n.device.imm.CopySubresource(d.staging, 0, tex, h.Subresource)
			var mapped sys.D3D11_MAPPED_SUBRESOURCE
			if hr := n.device.imm.Map(d.staging, 0, sys.D3D11_MAP_READ, 0, &mapped); hr.Failed() {
				return mfCheck("NV12 readback map", hr)
			}
			defer n.device.imm.Unmap(d.staging, 0)
			pitch := int(mapped.RowPitch)
			total := int64(pitch) * int64(hh+hh/2)
			if mapped.Data == nil || pitch < w || pitch > 1<<24 || total > 1<<30 {
				return fmt.Errorf("%w: invalid NV12 pitch", frame.ErrSurfaceUnavailable)
			}
			raw := unsafe.Slice(mapped.Data, int(total))
			// D3D11 NV12 subresource: Y rows followed by interleaved UV rows.
			off := pitch * hh
			var e error
			out, e = nv12BGRA(raw[:off], raw[off:], pitch, desc.Size.X, desc.Size.Y, n.rangeMode == 1, n.matrix == 2)
			return e
		})
	})
	return out, e
}
func (d *mfCPUReadback) close(n *mfSurfaceDecoder) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.worker != nil {
		_ = n.worker.run(func() error { d.staging.Release(); d.staging = nil; return nil })
	}
}
func (d *mfCPUDecoder) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil
	}
	d.closed = true
	d.readback.close(d.native)
	return d.native.Close()
}
