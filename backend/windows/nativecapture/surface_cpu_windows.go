//go:build windows && (amd64 || arm64)

package nativecapture

import (
	"context"
	"errors"
	"fmt"
	"image"
	"runtime"
	"time"
	"unsafe"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	cpustore "github.com/VaalaCat/go-desktop/internal/framestore"
)

var dxgiDeviceIID = guid{0x54ec77fa, 0x1377, 0x44e6, [8]byte{0x8c, 0x32, 0x88, 0xfd, 0x5f, 0x44, 0xc8, 0x4c}}

// lazyReadback owns a separate immediate context on the same adapter. It
// never uses or maps the capture worker's resource/context directly. The
// desktop duplication source publishes a completed shared GPU texture; only
// explicit CPU/paired consumers request this staging copy.
type lazyReadback struct {
	dev, imm, staging uintptr
	luid              uint64
	size              image.Point
}

func (r *lazyReadback) close() {
	release(r.staging)
	release(r.imm)
	release(r.dev)
	*r = lazyReadback{}
}
func (r *lazyReadback) open(h frame.D3D11TextureHandle, size image.Point) (err error) {
	if r.dev != 0 && r.luid == h.AdapterLUID && r.size == size {
		return nil
	}
	r.close()
	if h.Device == 0 || h.SharedHandle == 0 {
		return frame.ErrSurfaceUnavailable
	}
	x, err := qi(h.Device, &dxgiDeviceIID)
	if err != nil {
		return err
	}
	defer release(x)
	var adapter uintptr
	if err = hr("GetAdapter", com(x, 7, uintptr(unsafe.Pointer(&adapter)))); err != nil {
		return err
	}
	if adapter == 0 {
		return errors.New("nativecapture: null readback adapter")
	}
	defer release(adapter)
	defer func() {
		if err != nil {
			r.close()
		}
	}()
	var level uint32
	res, _, _ := d3d.Call(adapter, 0, 0, 0x20, 0, 0, 7, uintptr(unsafe.Pointer(&r.dev)), uintptr(unsafe.Pointer(&level)), uintptr(unsafe.Pointer(&r.imm)))
	if err = hr("D3D11CreateDevice readback", res); err != nil {
		return err
	}
	if r.dev == 0 || r.imm == 0 {
		return errors.New("nativecapture: no readback context")
	}
	desc := textureDesc{Width: uint32(size.X), Height: uint32(size.Y), Mips: 1, ArraySize: 1, Format: 87, SampleCount: 1, Usage: 3, CPUAccess: 0x20000}
	if err = hr("CreateTexture2D staging", com(r.dev, 5, uintptr(unsafe.Pointer(&desc)), 0, uintptr(unsafe.Pointer(&r.staging)))); err != nil {
		return err
	}
	if r.staging == 0 {
		return errors.New("nativecapture: null readback staging texture")
	}
	r.size, r.luid = size, h.AdapterLUID
	return nil
}
func (c *capture) readNativePatches(ctx context.Context, f frame.SurfaceFrame, rects []image.Rectangle, full bool) ([]cpustore.Patch, error) {
	var result []cpustore.Patch
	err := f.Surface.Use(ctx, func(d frame.SurfaceDesc, native any) error {
		h, ok := native.(frame.D3D11TextureHandle)
		if !ok || d.Kind != frame.SurfaceD3D11Texture || d.Format != frame.SurfaceBGRA || h.Subresource != 0 {
			return frame.ErrSurfaceUnavailable
		}
		if err := d.Validate(); err != nil {
			return err
		}
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		r := &c.readback
		if err := r.open(h, d.Size); err != nil {
			return err
		}
		var texture uintptr
		if err := hr("OpenSharedResource readback", com(r.dev, 28, h.SharedHandle, uintptr(unsafe.Pointer(&textureIID)), uintptr(unsafe.Pointer(&texture)))); err != nil {
			return err
		}
		if texture == 0 {
			return frame.ErrSurfaceUnavailable
		}
		defer release(texture)
		var desc textureDesc
		com(texture, 10, uintptr(unsafe.Pointer(&desc)))
		if desc.Format != 87 || image.Pt(int(desc.Width), int(desc.Height)) != d.Size || desc.ArraySize != 1 || desc.Mips != 1 || desc.SampleCount != 1 {
			return errors.New("nativecapture: unexpected readback texture geometry")
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if full {
			com(r.imm, 47, r.staging, texture)
		} else {
			for _, q := range rects {
				box := boxNative{Left: uint32(q.Min.X), Top: uint32(q.Min.Y), Right: uint32(q.Max.X), Bottom: uint32(q.Max.Y), Back: 1}
				com(r.imm, 46, r.staging, 0, uintptr(q.Min.X), uintptr(q.Min.Y), 0, texture, 0, uintptr(unsafe.Pointer(&box)))
			}
		}
		patches, err := copyReadback(d.Size, rects, func() (mappedReadback, error) {
			var m mappedSubresourceNative
			if e := hr("Map readback", com(r.imm, 14, r.staging, 0, 1, 0, uintptr(unsafe.Pointer(&m)))); e != nil {
				c.mu.Lock()
				c.raw.CPUMapErrors++
				c.mu.Unlock()
				return mappedReadback{}, e
			}
			c.mu.Lock()
			c.raw.CPUMaps++
			c.mu.Unlock()
			mapping := mappedReadback{unmap: func() { com(r.imm, 15, r.staging, 0); c.mu.Lock(); c.raw.CPUUnmaps++; c.mu.Unlock() }}
			stride := int(m.RowPitch)
			if m.Data == 0 || stride < d.Size.X*4 || stride > 1<<24 || int64(stride)*int64(d.Size.Y) > 1<<30 {
				return mapping, fmt.Errorf("nativecapture: invalid staged pitch")
			}
			mapping.bytes = unsafe.Slice((*byte)(unsafe.Pointer(m.Data)), stride*d.Size.Y)
			mapping.stride = stride
			return mapping, nil
		})
		if err != nil {
			return err
		}
		result = patches

		return ctx.Err()
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}
func (c *capture) CaptureCallbackStats() desktop.CaptureCallbackStats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.raw
}

// PixelSnapshot is the row-view CPU path: no materialization for protocols.
func (c *capture) PixelSnapshot(ctx context.Context) (frame.PixelFrame, <-chan struct{}, error) {
	p, f, ch, e := c.VisualSnapshot(ctx)
	f.Close()
	return p, ch, e
}

func (c *capture) VisualSnapshot(ctx context.Context) (frame.PixelFrame, frame.SurfaceFrame, <-chan struct{}, error) {
	c.cpuMu.Lock()
	defer c.cpuMu.Unlock()
	f, ch, err := c.SnapshotSurface(ctx)
	if err != nil {
		return frame.PixelFrame{}, frame.SurfaceFrame{}, ch, err
	}
	fail := func(e error) (frame.PixelFrame, frame.SurfaceFrame, <-chan struct{}, error) {
		f.Close()
		return frame.PixelFrame{}, frame.SurfaceFrame{}, ch, e
	}
	if c.cpu.Buffer != nil && c.cpu.Sequence == f.Sequence {
		return c.cpu, f, ch, nil
	}
	desc, err := f.Surface.Desc()
	if err != nil {
		return fail(err)
	}
	plan := lazyReadbackPlan(desc.Size, c.cpu.Sequence, f, c.cpuBaseline, time.Now())
	if c.cpu.Buffer == nil || c.cpu.Buffer.Bounds().Size() != desc.Size {
		plan = fullLazyPlan(desc.Size, false, false)
	}
	var patches []cpustore.Patch
	if len(plan.rects) > 0 {
		patches, err = c.readNativePatches(ctx, f, plan.rects, plan.full)
		if err != nil {
			return fail(err)
		}
	}
	if c.cpuStore == nil {
		c.cpuStore = cpustore.NewStore(frame.DefaultMaxPixels)
	}
	if plan.full {
		if len(patches) != 1 {
			return fail(errors.New("nativecapture: incomplete full readback"))
		}
		if err = c.cpuStore.PublishOwnedBGRA(patches[0].Pix, desc.Size.X, desc.Size.Y, f.Time); err != nil {
			return fail(err)
		}
	} else if len(patches) > 0 {
		if err = c.cpuStore.PublishPatches(patches, f.Time); err != nil {
			return fail(err)
		}
	}
	p, _, err := c.cpuStore.PixelSnapshot(ctx)
	if err != nil {
		// Store may have published a generation, but caller's previous
		// CPU metadata must not describe it. Force full next repair.
		c.cpu = frame.PixelFrame{}
		c.cpuBaseline = damageBaseline{}
		return fail(err)
	}
	p.Sequence, p.Time = f.Sequence, f.Time
	p.Motion = frame.NewMotionHints(c.cpu.Sequence, f.Motion.Since(c.cpu.Sequence))
	p.DamageBase = 0
	p.Damage = nil
	p.DamageTrail = nil
	if plan.full {
		c.cpuBaseline.full(time.Now())
	} else {
		p.DamageBase = c.cpu.Sequence
		p.Damage = append([]image.Rectangle{}, plan.rects...)
		p.DamageTrail = frame.ExtendDamageTrail(c.cpu.DamageTrail, p.DamageBase, p.Sequence, p.Damage)
		c.cpuBaseline.patch()
	}
	c.cpu = p
	c.mu.Lock()
	var bytes uint64
	for _, q := range plan.rects {
		bytes += uint64(q.Dx()) * uint64(q.Dy()) * 4
	}
	c.raw.DirtyCopiedBytes += bytes
	if plan.full {
		c.raw.DirtyFullFrames++
		if plan.fallback {
			c.raw.DirtyFallbackFrames++
		}
		if plan.reconcile {
			c.raw.DirtyReconcileFrames++
		}
	} else if len(plan.rects) > 0 {
		c.raw.DirtyPatchFrames++
		c.raw.DirtyPatchRects += uint64(len(plan.rects))
	}
	c.mu.Unlock()
	return p, f, ch, nil
}

var _ desktop.PixelSource = (*capture)(nil)

// All three representations are selected from the same SurfaceStore, so
// native-only and lazy CPU reads use precisely the same sequence domain.
func (c *capture) SnapshotModesCoherent() bool { return true }
func (c *capture) SnapshotFrame(ctx context.Context, mode frame.SnapshotMode) (frame.Snapshot, <-chan struct{}, error) {
	return desktop.ReadLegacySnapshot(ctx, c, mode)
}

var _ desktop.SnapshotSource = (*capture)(nil)
