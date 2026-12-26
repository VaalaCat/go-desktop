//go:build windows && (amd64 || arm64)

package hwcodec

import (
	"context"
	"errors"
	"sync/atomic"

	"github.com/VaalaCat/go-desktop/codec/video"
	"github.com/VaalaCat/go-desktop/media"
)

// OpenMFVideoCPUDecoder uses the complete-access-unit native MF decoder
// followed by explicit BGRA readback. This avoids the generic MF dependency's
// lack of compressed NAL-span metadata. Use only for known picture geometry;
// the provider can select a different backend before starting a stream.
func OpenMFVideoCPUDecoder(ctx context.Context, cfg video.DecoderConfig) (video.Decoder, error) {
	cfg, err := cfg.Normalize()
	if err != nil {
		return nil, err
	}
	if cfg.Native || cfg.Size.X == 0 || cfg.Size.Y == 0 {
		return nil, video.ErrUnsupported
	}
	cfg.Native = true
	dec, err := OpenMFNativeDecoder(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &mfVideoCPUDecoder{dec: dec.(*mfVideoDecoder), max: int32(cfg.MaxPictures)}, nil
}

type mfVideoCPUDecoder struct {
	dec      *mfVideoDecoder
	readback mfCPUReadback
	leases   atomic.Int32
	max      int32
	closed   bool
}

func (d *mfVideoCPUDecoder) Send(ctx context.Context, s media.Sample) error {
	if d.closed {
		return video.ErrClosed
	}
	if d.leases.Load() >= d.max {
		return video.ErrAgain
	}
	// Reconfiguration may replace the native device/worker. Release staging
	// first, while its owner is still live. The returned CPU pictures own
	// separate byte storage and survive a reconfiguration.
	if d.dec.flushed || d.dec.started && (s.Discontinuity || s.Configuration) {
		d.readback.close(d.dec.core)
	}
	return d.dec.Send(ctx, s)
}
func (d *mfVideoCPUDecoder) Receive(ctx context.Context) (*video.Picture, error) {
	if d.closed {
		return nil, video.ErrClosed
	}
	if d.leases.Load() >= d.max {
		return nil, video.ErrAgain
	}
	p, err := d.dec.Receive(ctx)
	if err != nil {
		return nil, err
	}
	defer p.Close()
	if p.Surface == nil {
		return nil, errors.New("hwcodec: expected native picture for CPU readback")
	}
	b, err := d.readback.read(ctx, d.dec.core, p.Surface)
	if err != nil {
		return nil, err
	}
	d.leases.Add(1)
	out, err := video.NewPixels(b, p.PTS, p.TimeScale, func() { d.leases.Add(-1) })
	if err != nil {
		d.leases.Add(-1)
	}
	return out, err
}
func (d *mfVideoCPUDecoder) Flush(ctx context.Context) error {
	if d.closed {
		return video.ErrClosed
	}
	return d.dec.Flush(ctx)
}
func (d *mfVideoCPUDecoder) Close() error {
	if d.closed {
		return nil
	}
	d.closed = true
	d.readback.close(d.dec.core)
	return d.dec.Close()
}
