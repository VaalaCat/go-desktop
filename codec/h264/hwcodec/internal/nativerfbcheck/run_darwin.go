//go:build darwin

package nativerfbcheck

import (
	"context"
	"errors"
	"fmt"
	"image"
	"net"
	"os"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/VaalaCat/go-desktop/backend/darwin/nativecapture"
	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/checkpattern"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
	"github.com/ebitengine/purego"
)

// Run tests actual ScreenCaptureKit→native VideoToolbox encoder→RFB ID50
// stream→native VideoToolbox decoder on a local in-memory duplex connection.
// ONLY the diagnostic verifier maps the final decoded NV12 texture to inspect
// visible terminal colors; the SDK server and native client paths do not map.
func Run(displayID string, r *Report) (err error) {
	r.Result = "not verified"
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	restore, e := checkpattern.Prepare()
	if e != nil {
		return fmt.Errorf("native RFB test requires visible interactive terminal: %w", e)
	}
	defer restore()
	provider := nativecapture.NewProvider(nativecapture.Options{FPS: 15, ShowsCursor: true})
	d, e := provider.Open(ctx, desktop.Spec{DisplayID: displayID})
	if e != nil {
		return e
	}
	native, ok := d.(frame.SurfaceSource)
	if !ok {
		_ = d.Close()
		return errors.New("diagnostic: capture did not provide native surface")
	}
	probe := &strictNativeSource{native: native}
	defer func() {
		if e := d.Close(); e != nil {
			r.CloseError = e.Error()
			err = errors.Join(err, e)
			r.Result = "not verified: capture cleanup failed"
		}
		if v, ok := d.(desktop.CaptureCallbackStatsSource); ok {
			r.ServerCallbacks = v.CaptureCallbackStats()
		}
		r.ServerCPUReadbackCalls = probe.calls.Load()
		if v, ok := d.(desktop.CaptureStatsSource); ok {
			r.ServerCapture = v.CaptureStats()
		}
	}()
	a, b := net.Pipe()
	done := make(chan error, 1)
	s := rfb.NewServer(probe, rfb.ServerConfig{AllowNone: true, ReadOnly: true, H264SurfaceEncoder: hwcodec.SurfaceEncoderFactory(hwcodec.Options{FPS: 15, Bitrate: 6_000_000})})
	go func() { done <- s.ServeConn(ctx, a) }()
	defer func() {
		_ = b.Close()
		_ = a.Close()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	}()
	c, e := rfb.Connect(ctx, b, rfb.ClientConfig{AllowNone: true, H264SurfaceDecoder: hwcodec.SurfaceDecoderFactory})
	if e != nil {
		return e
	}
	defer c.Close()
	bounds := image.Rect(0, 0, c.Info().Width, c.Info().Height)
	inspect, e := newInspector()
	if e != nil {
		return e
	}
	defer inspect.close()
	checkpattern.Begin(os.Stdout)
	defer checkpattern.End(os.Stdout)
	requested := false
	waitPattern := func(previous *frame.Buffer, from, to checkpattern.Phase, first bool) (*frame.Buffer, int, error) {
		checkpattern.Paint(os.Stdout, to)
		_ = b.SetDeadline(time.Now().Add(10 * time.Second))
		defer b.SetDeadline(time.Time{})
		for {
			if !requested {
				if e := c.Request(bounds, !first); e != nil {
					return nil, 0, e
				}
				requested = true
			}
			u, e := c.ReadSurfaceUpdate()
			requested = false
			if e != nil {
				return nil, 0, e
			}
			if u.Resized || u.Bounds != bounds {
				u.Close()
				return nil, 0, errors.New("native RFB diagnostic display changed")
			}
			if u.Frame.Surface == nil {
				u.Close()
				continue
			}
			desc, e := u.Frame.Surface.Desc()
			if e != nil {
				u.Close()
				return nil, 0, e
			}
			r.LastDecodedSurface = desc
			decoded, e := inspect.copyNV12(ctx, u.Frame.Surface)
			u.Close()
			if e != nil {
				return nil, 0, e
			}
			r.Frames++
			r.ClientDiagnosticMaps++
			n := checkpattern.Count(decoded, to)
			if previous != nil {
				n = checkpattern.Between(previous, decoded, from, to)
			}
			if n >= checkpattern.MinimumPixels {
				return decoded, n, nil
			}
			first = false
		}
	}
	aPixels, n, e := waitPattern(nil, checkpattern.Magenta, checkpattern.Magenta, true)
	r.MagentaPixels = n
	if e != nil {
		return fmt.Errorf("native RFB A: %w", e)
	}
	bPixels, n, e := waitPattern(aPixels, checkpattern.Magenta, checkpattern.Green, false)
	r.MagentaToGreenPixels = n
	if e != nil {
		return fmt.Errorf("native RFB B: %w", e)
	}
	// Hold one incremental request on a stationary-ish source, then change
	// content after a bounded idle. No raw repair path exists in this test.
	if e = c.Request(bounds, true); e != nil {
		return e
	}
	requested = true
	idle := time.Now()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(1250 * time.Millisecond):
	}
	r.IdleWaitMS = time.Since(idle).Milliseconds()
	_, n, e = waitPattern(bPixels, checkpattern.Green, checkpattern.Cyan, false)
	r.GreenToCyanPixels = n
	if e != nil {
		return fmt.Errorf("native RFB C after idle: %w", e)
	}
	if probe.calls.Load() != 0 {
		return errors.New("native RFB invoked diagnostic forbidden CPU snapshot")
	}
	if v, ok := d.(desktop.CaptureCallbackStatsSource); ok && v.CaptureCallbackStats().CPUMaps != 0 {
		return fmt.Errorf("native server unexpectedly mapped capture pixels")
	}
	r.Result = "PASS actual ScreenCaptureKit -> VideoToolbox native encode -> RFB ID50 -> VideoToolbox native texture decode; A/B/idle/C fixture verified"
	return nil
}

// This diagnostic source explicitly traps any CPU fallback through the
// RFB API even if the underlying platform also supports lazy CPU Snapshot.
type strictNativeSource struct {
	native frame.SurfaceSource
	calls  atomic.Uint64
}

func (s *strictNativeSource) Snapshot(context.Context) (frame.Frame, <-chan struct{}, error) {
	s.calls.Add(1)
	return frame.Frame{}, nil, errors.New("diagnostic: forbidden server CPU readback")
}
func (s *strictNativeSource) SnapshotSurface(ctx context.Context) (frame.SurfaceFrame, <-chan struct{}, error) {
	return s.native.SnapshotSurface(ctx)
}

// Inspector is diagnostic-only; no production decoder or RFB API reads a
// native surface back to host memory. It checks actual native output pixels.
type inspector struct {
	h             uintptr
	lock, unlock  func(uintptr, uint64) int32
	planes        func(uintptr) uintptr
	base          func(uintptr, uintptr) unsafe.Pointer
	stride        func(uintptr, uintptr) uintptr
	width, height func(uintptr, uintptr) uintptr
}

func newInspector() (*inspector, error) {
	h, e := purego.Dlopen("/System/Library/Frameworks/CoreVideo.framework/CoreVideo", purego.RTLD_LAZY|purego.RTLD_LOCAL)
	if e != nil {
		return nil, e
	}
	i := &inspector{h: h}
	for _, b := range []struct {
		n string
		d any
	}{
		{"CVPixelBufferLockBaseAddress", &i.lock}, {"CVPixelBufferUnlockBaseAddress", &i.unlock},
		{"CVPixelBufferGetPlaneCount", &i.planes}, {"CVPixelBufferGetBaseAddressOfPlane", &i.base}, {"CVPixelBufferGetBytesPerRowOfPlane", &i.stride},
		{"CVPixelBufferGetWidthOfPlane", &i.width}, {"CVPixelBufferGetHeightOfPlane", &i.height},
	} {
		p, e := purego.Dlsym(h, b.n)
		if e != nil {
			i.close()
			return nil, e
		}
		purego.RegisterFunc(b.d, p)
	}
	return i, nil
}
func (i *inspector) close() { _ = purego.Dlclose(i.h) }
func clamp(v int) byte {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return byte(v)
}
func (i *inspector) copyNV12(ctx context.Context, s *frame.Surface) (out *frame.Buffer, err error) {
	desc, e := s.Desc()
	if e != nil {
		return nil, e
	}
	b, e := frame.New(desc.Size.X, desc.Size.Y, 0)
	if e != nil {
		return nil, e
	}
	e = s.Use(ctx, func(desc frame.SurfaceDesc, h any) (err error) {
		pb, ok := h.(frame.CVPixelBufferHandle)
		if !ok || desc.Kind != frame.SurfaceCVPixelBuffer || desc.Format != frame.SurfaceNV12 || pb.PixelBuffer == 0 || pb.IOSurface == 0 {
			return errors.New("diagnostic: expected native IOSurface NV12 output")
		}
		p := pb.PixelBuffer
		if i.lock(p, 1) != 0 {
			return errors.New("diagnostic: CPU verifier could not map native output")
		}
		defer func() {
			if st := i.unlock(p, 1); st != 0 {
				err = errors.Join(err, fmt.Errorf("diagnostic: verifier unlock %d", st))
			}
		}()
		if i.planes(p) != 2 || b.Width%2 != 0 || b.Height%2 != 0 {
			return errors.New("diagnostic: unsupported NV12 layout")
		}
		if i.width(p, 0) != uintptr(b.Width) || i.height(p, 0) != uintptr(b.Height) || i.width(p, 1) != uintptr(b.Width/2) || i.height(p, 1) != uintptr(b.Height/2) {
			return errors.New("diagnostic: unexpected NV12 plane sizes")
		}
		yStride, uvStride := int(i.stride(p, 0)), int(i.stride(p, 1))
		yBase, uvBase := i.base(p, 0), i.base(p, 1)
		if yBase == nil || uvBase == nil || yStride < b.Width || uvStride < b.Width || yStride > 1<<24 || uvStride > 1<<24 || int64(yStride)*int64(b.Height) > 1<<30 || int64(uvStride)*int64(b.Height/2) > 1<<30 {
			return errors.New("diagnostic: invalid NV12 stride")
		}
		yPlane := unsafe.Slice((*byte)(yBase), yStride*b.Height)
		uvPlane := unsafe.Slice((*byte)(uvBase), uvStride*(b.Height/2))
		for y := 0; y < b.Height; y++ {
			row := b.Row(y, 0, b.Width)
			for x := 0; x < b.Width; x++ {
				yy := int(yPlane[y*yStride+x]) - 16
				j := (y/2)*uvStride + (x/2)*2
				u, v := int(uvPlane[j])-128, int(uvPlane[j+1])-128
				k := x * 4
				// Approximate limited-range BT.709 for robust diagnostic color
				// classification. The renderer itself receives native planes.
				row[k] = clamp((298*yy + 541*u + 128) >> 8)
				row[k+1] = clamp((298*yy - 55*u - 136*v + 128) >> 8)
				row[k+2] = clamp((298*yy + 459*v + 128) >> 8)
				row[k+3] = 255
			}
		}
		return nil
	})
	if e != nil {
		return nil, e
	}
	return b, nil
}
