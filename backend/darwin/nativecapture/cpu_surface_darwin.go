//go:build darwin && !ios

package nativecapture

import (
	"context"
	"errors"
	"fmt"
	"image"
	"sync"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	cpustore "github.com/VaalaCat/go-desktop/internal/framestore"
	sc "github.com/go-macos/screencapture"
)

// OpenCPUFromSurface is an explicit alternate capture candidate. It reuses
// the retained IOSurface mailbox path exercised successfully on an actual
// Mac P8 VideoToolbox capture. The native callback does no pixel mapping;
// a separate CPU worker losslessly copies the latest retained CVPixelBuffer
// into the immutable CPU store. No hardware encode/decode or lossy fallback.
// Unlike the direct callback mode, this may skip superseded native frames,
// therefore relative native dirty metadata is disallowed.
func OpenCPUFromSurface(ctx context.Context, display uint32, size image.Point, o Options) (CPUStream, error) {
	o = NewProvider(o).o
	if o.TrustNativeDirtyRects {
		return nil, errors.New("nativecapture: CPU surface reader cannot trust sequence-relative dirty metadata")
	}
	if !sc.Authorized() {
		return nil, fmt.Errorf("nativecapture: grant Screen Recording: %w", desktop.ErrPermissionRequired)
	}
	ctx, cancel := context.WithTimeout(ctx, o.StartupTimeout)
	defer cancel()
	d, e := open(ctx, display, size, o, false)
	if e != nil {
		return nil, e
	}
	src, ok := d.(*capture)
	if !ok {
		d.Close()
		return nil, errors.New("nativecapture: unexpected IOSurface source")
	}
	life, stop := context.WithCancel(context.Background())
	c := &cpuFromSurface{src: src, store: cpustore.NewStore(o.MaxPixels), stop: stop, done: make(chan struct{})}
	go c.pump(life)
	if _, _, e = c.PixelSnapshot(ctx); e != nil {
		c.Close()
		return nil, fmt.Errorf("nativecapture: first CPU surface snapshot: %w", e)
	}
	return c, nil
}

type cpuFromSurface struct {
	src      *capture
	store    *cpustore.Store
	stop     context.CancelFunc
	done     chan struct{}
	once     sync.Once
	closeErr error
}

func (c *cpuFromSurface) Backend() string {
	return "ScreenCaptureKit (retained IOSurface mailbox -> worker lossless CPU copy)"
}
func (c *cpuFromSurface) CaptureStats() desktop.CaptureStats { return c.src.CaptureStats() }
func (c *cpuFromSurface) CaptureCallbackStats() desktop.CaptureCallbackStats {
	return c.src.CaptureCallbackStats()
}
func (c *cpuFromSurface) Snapshot(ctx context.Context) (frame.Frame, <-chan struct{}, error) {
	return c.store.Snapshot(ctx)
}
func (c *cpuFromSurface) PixelSnapshot(ctx context.Context) (frame.PixelFrame, <-chan struct{}, error) {
	return c.store.PixelSnapshot(ctx)
}
func (c *cpuFromSurface) Close() error {
	c.once.Do(func() {
		c.stop()
		_ = c.store.Close()
		<-c.done // no worker-owned mapping or retained frame left
		c.closeErr = c.src.Close()
	})
	return c.closeErr
}
func (c *cpuFromSurface) pump(ctx context.Context) {
	defer close(c.done)
	fail := func(e error) {
		if ctx.Err() == nil {
			c.store.Fail(e)
		}
	}
	var seq uint64
	for {
		f, ch, e := c.src.SnapshotSurface(ctx)
		if e != nil {
			fail(e)
			return
		}
		if f.Sequence > seq {
			var pixels []byte
			e = f.Surface.Use(ctx, func(desc frame.SurfaceDesc, h any) error {
				pb, ok := h.(frame.CVPixelBufferHandle)
				if !ok || desc.Kind != frame.SurfaceCVPixelBuffer || desc.Format != frame.SurfaceBGRA || desc.Size != c.src.size {
					return errors.New("nativecapture: incompatible CPU surface")
				}
				var e error
				pixels, e = c.src.copyCPUSample(pb.PixelBuffer)
				return e
			})
			f.Close() // release worker lease before CPU publication
			if e != nil {
				fail(e)
				return
			}
			if e = c.store.PublishOwnedBGRA(pixels, c.src.size.X, c.src.size.Y, f.Time); e != nil {
				fail(e)
				return
			}
			seq = f.Sequence
		} else {
			f.Close()
		}
		select {
		case <-ctx.Done():
			return
		case <-ch:
		}
	}
}

var _ CPUStream = (*cpuFromSurface)(nil)
