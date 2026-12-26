//go:build darwin

package hwcodec

import (
	"context"
	"fmt"
	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/roicheck"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
	"github.com/ebitengine/purego"
	"github.com/go-macos/objc"
	"image"
	"structs"
	"sync"
	"unsafe"
)

type metalRegionAPI struct {
	device                  func() uintptr
	pixelBuffer             func(uintptr, uintptr, uintptr, uint32, uintptr, *uintptr) int32
	cache                   func(uintptr, uintptr, uintptr, uintptr, *uintptr) int32
	texture                 func(uintptr, uintptr, uintptr, uintptr, uintptr, uintptr, uintptr, uintptr, *uintptr) int32
	metalTexture            func(uintptr) uintptr
	planeCount              func(uintptr) uintptr
	planeWidth, planeHeight func(uintptr, uintptr) uintptr
	getAttachment           func(uintptr, uintptr, *uint32) uintptr
	setAttachment           func(uintptr, uintptr, uintptr, uint32)
	removeAttachment        func(uintptr, uintptr)
	colorKeys               [3]uintptr
	blitCopy                metalBlit
}

var metalRegionLoad struct {
	once sync.Once
	a    metalRegionAPI
	err  error
}

func loadMetalRegion() (*metalRegionAPI, error) {
	metalRegionLoad.once.Do(func() {
		a := &metalRegionLoad.a
		var libs []uintptr
		metalRegionLoad.err = func() (err error) {
			defer func() {
				if v := recover(); v != nil {
					err = fmt.Errorf("native Metal crop loader: %v", v)
				}
			}()
			if e := objc.Load(objc.Foundation); e != nil {
				return e
			}
			for _, lib := range []struct {
				name    string
				symbols map[string]any
			}{
				{"CoreGraphics", nil}, // Metal requires CoreGraphics to provide the default macOS GPU.
				{"Metal", map[string]any{"MTLCreateSystemDefaultDevice": &a.device}},
				{"CoreVideo", map[string]any{"CVPixelBufferCreate": &a.pixelBuffer, "CVPixelBufferGetPlaneCount": &a.planeCount, "CVPixelBufferGetWidthOfPlane": &a.planeWidth, "CVPixelBufferGetHeightOfPlane": &a.planeHeight, "CVMetalTextureCacheCreate": &a.cache, "CVMetalTextureCacheCreateTextureFromImage": &a.texture, "CVMetalTextureGetTexture": &a.metalTexture, "CVBufferGetAttachment": &a.getAttachment, "CVBufferSetAttachment": &a.setAttachment, "CVBufferRemoveAttachment": &a.removeAttachment}},
			} {
				h, e := purego.Dlopen("/System/Library/Frameworks/"+lib.name+".framework/"+lib.name, purego.RTLD_LAZY|purego.RTLD_LOCAL)
				if e != nil {
					return e
				}
				libs = append(libs, h)
				if lib.name == "CoreVideo" {
					for i, name := range []string{"kCVImageBufferColorPrimariesKey", "kCVImageBufferTransferFunctionKey", "kCVImageBufferYCbCrMatrixKey"} {
						p, e := purego.Dlsym(h, name)
						if e != nil {
							return e
						}
						a.colorKeys[i] = *(*uintptr)(unsafe.Pointer(p))
					}
				}
				for name, target := range lib.symbols {
					p, e := purego.Dlsym(h, name)
					if e != nil {
						return e
					}
					purego.RegisterFunc(target, p)
				}
			}
			lib, e := purego.Dlopen("/usr/lib/libobjc.A.dylib", purego.RTLD_LAZY|purego.RTLD_LOCAL)
			if e != nil {
				return e
			}
			libs = append(libs, lib)
			p, e := purego.Dlsym(lib, "objc_msgSend")
			if e != nil {
				return e
			}
			a.blitCopy = registerMetalBlit(p)
			return nil
		}()
		if metalRegionLoad.err != nil {
			for _, h := range libs {
				_ = purego.Dlclose(h)
			}
		}
	})
	return &metalRegionLoad.a, metalRegionLoad.err
}

// MTLOrigin and MTLSize both consist of three NSUInteger values.
type metalXYZ struct {
	_       structs.HostLayout
	X, Y, Z uintptr
}

// Verify the exact ABI representation on both supported Darwin architectures.
type metalBlit func(uintptr, uintptr, uintptr, uintptr, uintptr, metalXYZ, metalXYZ, uintptr, uintptr, uintptr, metalXYZ)

var (
	_ [24 - unsafe.Sizeof(metalXYZ{})]byte
	_ [unsafe.Sizeof(metalXYZ{}) - 24]byte
	_ [8 - unsafe.Alignof(metalXYZ{})]byte
	_ [unsafe.Alignof(metalXYZ{}) - 8]byte
	_ [8 - unsafe.Offsetof(metalXYZ{}.Y)]byte
	_ [unsafe.Offsetof(metalXYZ{}.Y) - 8]byte
	_ [16 - unsafe.Offsetof(metalXYZ{}.Z)]byte
	_ [unsafe.Offsetof(metalXYZ{}.Z) - 16]byte
)

const (
	metalBGRA8Unorm = 80
	metalR8Unorm    = 10
	metalRG8Unorm   = 30
	cvBGRA          = 0x42475241
	cvNV12Full      = 0x34323066
	metalTexture2D  = 2
)

type macRegionEncoder struct {
	mu             sync.Mutex
	api            *metalRegionAPI
	cv             *vtNativeAPI
	enc            h264.SurfaceEncoder
	source         image.Point
	roi            image.Rectangle
	device, queue  objc.ID
	cache, dst     uintptr
	format         uint32
	closed, failed bool
}

// SurfaceRegionEncoderFactory crops a retained IOSurface via an actual Metal
// texture-to-texture blit into an IOSurface-backed CVPixelBuffer. The encoder
// then submits that cropped pixel buffer to hardware VideoToolbox. The crop is
// a device-side copy, not zero GPU copies or a CPU upload.
func SurfaceRegionEncoderFactory(o Options) h264.SurfaceRegionEncoderFactory {
	return macNativeRegionFactory(o, media.H264)
}
func macNativeRegionFactory(o Options, codec media.Codec) h264.SurfaceRegionEncoderFactory {
	return func(ctx context.Context, source image.Point, roi image.Rectangle) (h264.SurfaceEncoder, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := h264.ValidateRegionGeometry(source, roi); err != nil {
			return nil, err
		}
		roicheck.Stage(ctx, "load native VideoToolbox")
		cv, err := loadVTNative()
		if err != nil {
			return nil, err
		}
		roicheck.Stage(ctx, "load Metal crop ABI")
		api, err := loadMetalRegion()
		if err != nil {
			return nil, fmt.Errorf("%w: %v", frame.ErrSurfaceUnavailable, err)
		}
		roicheck.Stage(ctx, "open native cropped video encoder")
		enc, err := macNativeEncoderFactory(o, codec)(ctx, roi.Size())
		if err != nil {
			return nil, err
		}
		e := &macRegionEncoder{api: api, cv: cv, enc: enc, source: source, roi: roi}
		objc.AutoreleasePool(func() {
			roicheck.Stage(ctx, "create default Metal device")
			e.device = objc.ID(api.device())
			if e.device == 0 {
				err = frame.ErrSurfaceUnavailable
				return
			}
			roicheck.Stage(ctx, "create Metal command queue")
			e.queue = e.device.Send(objc.Sel("newCommandQueue"))
			if e.queue == 0 {
				err = frame.ErrSurfaceUnavailable
				return
			}
			roicheck.Stage(ctx, "create CVMetalTextureCache")
			if st := api.cache(0, 0, uintptr(e.device), 0, &e.cache); st != 0 || e.cache == 0 {
				err = fmt.Errorf("%w: CVMetalTextureCacheCreate status %d", frame.ErrSurfaceUnavailable, st)
			}
		})
		if err != nil {
			e.Close()
			return nil, err
		}
		return e, nil
	}
}
func (e *macRegionEncoder) outputBuffer(format uint32, reset bool) error {
	if e.dst != 0 && e.format == format {
		return nil
	}
	if e.dst != 0 && !reset {
		return fmt.Errorf("%w: pixel format changed without reset", frame.ErrSurfaceUnavailable)
	}
	if e.dst != 0 {
		e.cv.release(e.dst)
		e.dst = 0
	}
	attrs := e.cv.newDict()
	if attrs == 0 {
		return frame.ErrSurfaceUnavailable
	}
	defer e.cv.release(attrs)
	ioProps := e.cv.newDict()
	if ioProps == 0 {
		return frame.ErrSurfaceUnavailable
	}
	defer e.cv.release(ioProps)
	e.cv.set(attrs, e.cv.iosurfaceKey, ioProps)
	if e.cv.metalKey == 0 {
		return frame.ErrSurfaceUnavailable
	}
	e.cv.set(attrs, e.cv.metalKey, e.cv.trueRef)
	st := e.api.pixelBuffer(0, uintptr(e.roi.Dx()), uintptr(e.roi.Dy()), format, attrs, &e.dst)
	if st != 0 || e.dst == 0 || e.cv.iosurface(e.dst) == 0 {
		return fmt.Errorf("%w: cropped IOSurface allocation status %d", frame.ErrSurfaceUnavailable, st)
	}
	if e.cv.width(e.dst) != uintptr(e.roi.Dx()) || e.cv.height(e.dst) != uintptr(e.roi.Dy()) || e.cv.format(e.dst) != format {
		return fmt.Errorf("%w: allocated cropped pixel buffer geometry/format mismatch", frame.ErrSurfaceUnavailable)
	}
	e.format = format
	return nil
}
func (e *macRegionEncoder) texture(pb uintptr, pixelFormat uintptr, w, h, plane int) (uintptr, objc.ID, error) {
	// Validate the actual CVPixelBuffer plane dimensions, not merely the
	// requested view. Metal may terminate on invalid native blit geometry.
	count := e.api.planeCount(pb)
	if count == 0 {
		if plane != 0 || e.cv.width(pb) != uintptr(w) || e.cv.height(pb) != uintptr(h) {
			return 0, 0, fmt.Errorf("%w: packed CVPixelBuffer plane geometry", frame.ErrSurfaceUnavailable)
		}
	} else if count != 2 || plane < 0 || uintptr(plane) >= count ||
		e.api.planeWidth(pb, uintptr(plane)) != uintptr(w) || e.api.planeHeight(pb, uintptr(plane)) != uintptr(h) {
		return 0, 0, fmt.Errorf("%w: planar CVPixelBuffer plane geometry", frame.ErrSurfaceUnavailable)
	}
	var ref uintptr
	st := e.api.texture(0, e.cache, pb, 0, pixelFormat, uintptr(w), uintptr(h), uintptr(plane), &ref)
	if st != 0 || ref == 0 {
		if ref != 0 {
			e.cv.release(ref)
		}
		return 0, 0, fmtError("CVMetalTextureCacheCreateTextureFromImage", st)
	}
	tex := objc.ID(e.api.metalTexture(ref))
	if tex == 0 {
		e.cv.release(ref)
		return 0, 0, frame.ErrSurfaceUnavailable
	}
	// Check the actual MTLTexture view before encoding. A mismatched view
	// must be an observed unavailable result, not a fatal Metal assertion.
	if objc.Msg0(tex, objc.Sel("textureType")) != metalTexture2D ||
		objc.Msg0(tex, objc.Sel("pixelFormat")) != pixelFormat ||
		objc.Msg0(tex, objc.Sel("width")) != uintptr(w) ||
		objc.Msg0(tex, objc.Sel("height")) != uintptr(h) ||
		objc.Msg0(tex, objc.Sel("sampleCount")) != 1 ||
		objc.Msg0(tex, objc.Sel("arrayLength")) != 1 ||
		objc.Msg0(tex, objc.Sel("mipmapLevelCount")) < 1 ||
		byte(objc.Msg0(tex, objc.Sel("isFramebufferOnly"))) != 0 {
		e.cv.release(ref)
		return 0, 0, fmt.Errorf("%w: Metal texture view not usable for blit", frame.ErrSurfaceUnavailable)
	}
	return ref, tex, nil
}
func fmtError(op string, status int32) error {
	return fmt.Errorf("%w: %s status %d", frame.ErrSurfaceUnavailable, op, status)
}
func (e *macRegionEncoder) blit(ctx context.Context, pb uintptr, format uint32) error {
	type plane struct {
		pixel uintptr
		div   int
		idx   int
	}
	planes := []plane{{metalBGRA8Unorm, 1, 0}}
	if format != cvBGRA {
		planes = []plane{{metalR8Unorm, 1, 0}, {metalRG8Unorm, 2, 1}}
	}
	var src, dst [2]objc.ID
	for i, p := range planes {
		roicheck.Stage(ctx, [...]string{"create source Metal texture plane 0", "create source Metal texture plane 1"}[p.idx])
		r, t, err := e.texture(pb, p.pixel, e.source.X/p.div, e.source.Y/p.div, p.idx)
		if err != nil {
			return fmt.Errorf("native crop texture plane %d: %w", p.idx, err)
		}
		defer e.cv.release(r)
		src[i] = t
		roicheck.Stage(ctx, [...]string{"create destination Metal texture plane 0", "create destination Metal texture plane 1"}[p.idx])
		r, t, err = e.texture(e.dst, p.pixel, e.roi.Dx()/p.div, e.roi.Dy()/p.div, p.idx)
		if err != nil {
			return fmt.Errorf("native crop texture plane %d: %w", p.idx, err)
		}
		defer e.cv.release(r)
		dst[i] = t
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	roicheck.Stage(ctx, "create Metal command buffer")
	cmd := e.queue.Send(objc.Sel("commandBuffer"))
	if cmd == 0 {
		return frame.ErrSurfaceUnavailable
	}
	roicheck.Stage(ctx, "create Metal blit encoder")
	blit := cmd.Send(objc.Sel("blitCommandEncoder"))
	if blit == 0 {
		return frame.ErrSurfaceUnavailable
	}
	for i, p := range planes {
		// Source/destination slice and mip level are zero. Plane subsampling
		// divides offsets and dimensions exactly; ROI/source even geometry checked.
		roicheck.Stage(ctx, [...]string{"Metal blit copy plane 0", "Metal blit copy plane 1"}[p.idx])
		e.api.blitCopy(uintptr(blit), uintptr(objc.Sel("copyFromTexture:sourceSlice:sourceLevel:sourceOrigin:sourceSize:toTexture:destinationSlice:destinationLevel:destinationOrigin:")),
			uintptr(src[i]), 0, 0, metalXYZ{X: uintptr(e.roi.Min.X / p.div), Y: uintptr(e.roi.Min.Y / p.div)},
			metalXYZ{X: uintptr(e.roi.Dx() / p.div), Y: uintptr(e.roi.Dy() / p.div), Z: 1}, uintptr(dst[i]), 0, 0, metalXYZ{})
	}
	roicheck.Stage(ctx, "Metal blit endEncoding")
	blit.Send(objc.Sel("endEncoding"))
	roicheck.Stage(ctx, "Metal command commit")
	cmd.Send(objc.Sel("commit"))
	// Do not return before completion even if context cancels. Source and
	// destination CVMetalTexture references must survive asynchronous work.
	roicheck.Stage(ctx, "Metal command completion fence")
	cmd.Send(objc.Sel("waitUntilCompleted"))
	if status := objc.Msg0(cmd, objc.Sel("status")); status != 4 {
		return fmt.Errorf("%w: Metal blit command status %d", frame.ErrSurfaceUnavailable, status)
	}
	return ctx.Err()
}
func (e *macRegionEncoder) EncodeSurface(ctx context.Context, f frame.SurfaceFrame, reset bool) ([]byte, error) {
	return e.encodeSurfaceAt(ctx, f, reset, nil)
}
func (e *macRegionEncoder) encodeSurfaceAt(ctx context.Context, f frame.SurfaceFrame, reset bool, clock *nativeVTClock) (out []byte, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed || e.failed {
		return nil, frame.ErrSurfaceUnavailable
	}
	// Borrow producer lease through blit. Once complete VideoToolbox reads
	// only our own destination, retained until its existing fence completes.
	err = f.Surface.Use(ctx, func(d frame.SurfaceDesc, h any) error {
		pb, ok := h.(CVPixelBuffer)
		if !ok || d.Kind != frame.SurfaceCVPixelBuffer || d.Size != e.source || pb.PixelBuffer == 0 || pb.IOSurface == 0 || e.cv.iosurface(pb.PixelBuffer) != pb.IOSurface || image.Pt(int(e.cv.width(pb.PixelBuffer)), int(e.cv.height(pb.PixelBuffer))) != e.source {
			return frame.ErrSurfaceUnavailable
		}
		format := e.cv.format(pb.PixelBuffer)
		if format == cvBGRA && d.Format != frame.SurfaceBGRA || (format == nv12VideoRange || format == cvNV12Full) && (d.Format != frame.SurfaceNV12 || e.source.X%2 != 0 || e.source.Y%2 != 0) || format != cvBGRA && format != nv12VideoRange && format != cvNV12Full {
			return frame.ErrSurfaceUnavailable
		}
		var result error
		objc.AutoreleasePool(func() {
			roicheck.Stage(ctx, "allocate or reuse cropped CVPixelBuffer")
			if result = e.outputBuffer(format, reset); result == nil {
				roicheck.Stage(ctx, "copy native crop color metadata")
				// Preserve only color metadata, not the source's full-image
				// clean aperture / display geometry. Reused dst must not
				// retain old color attachments if absent on the new input.
				for _, key := range e.api.colorKeys {
					if key == 0 {
						continue
					}
					var mode uint32
					if v := e.api.getAttachment(pb.PixelBuffer, key, &mode); v != 0 {
						e.api.setAttachment(e.dst, key, v, mode)
					} else {
						e.api.removeAttachment(e.dst, key)
					}
				}
				result = e.blit(ctx, pb.PixelBuffer, format)
			}
		})
		return result
	})
	if err != nil {
		e.failed = true
		return nil, err
	}
	roicheck.Stage(ctx, "import cropped CVPixelBuffer")
	lease, err := ImportCVPixelBuffer(e.dst)
	if err != nil {
		e.failed = true
		return nil, err
	}
	defer lease.Close()
	roicheck.Stage(ctx, "native VideoToolbox cropped encode")
	cropped := frame.SurfaceFrame{Surface: lease, Sequence: f.Sequence, Time: f.Time}
	if clock != nil {
		enc, ok := e.enc.(*macSurfaceEncoder)
		if !ok {
			return nil, frame.ErrSurfaceUnavailable
		}
		out, err = enc.encodeSurfaceAt(ctx, cropped, reset, clock)
	} else {
		out, err = e.enc.EncodeSurface(ctx, cropped, reset)
	}
	if err != nil {
		e.failed = true
	}
	return out, err
}
func (e *macRegionEncoder) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil
	}
	e.closed = true
	err := e.enc.Close()
	objc.AutoreleasePool(func() {
		if e.dst != 0 {
			e.cv.release(e.dst)
			e.dst = 0
		}
		if e.cache != 0 {
			e.cv.release(e.cache)
			e.cache = 0
		}
		if e.queue != 0 {
			e.queue.Send(objc.Sel("release"))
			e.queue = 0
		}
		if e.device != 0 {
			e.device.Send(objc.Sel("release"))
			e.device = 0
		}
	})
	return err
}
