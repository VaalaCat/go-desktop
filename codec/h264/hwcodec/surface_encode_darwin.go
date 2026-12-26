//go:build darwin

package hwcodec

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"math"
	"sync"
	"unsafe"

	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
	"github.com/ebitengine/purego"
	"github.com/shibukawa/hwmediacodec/mediaformat/annexb"
)

// ImportCVPixelBuffer retains a trusted live CoreVideo buffer supplied by
// host/native capture code (e.g. an SCStream output callback). Only
// IOSurface-backed BGRA/NV12 buffers are accepted. A pointer received from
// untrusted input is never valid; caller guarantees it is a CVPixelBufferRef
// and that producer work has completed before this import.
func ImportCVPixelBuffer(pb uintptr) (*frame.Surface, error) {
	if pb == 0 {
		return nil, frame.ErrSurfaceUnavailable
	}
	a, e := loadVTNative()
	if e != nil {
		return nil, e
	}
	s := a.iosurface(pb)
	if s == 0 {
		return nil, fmt.Errorf("%w: CVPixelBuffer has no IOSurface", frame.ErrSurfaceUnavailable)
	}
	var format frame.SurfaceFormat
	switch a.format(pb) {
	case nv12VideoRange, 0x34323066:
		format = frame.SurfaceNV12 // 420v/420f
	case 0x42475241:
		format = frame.SurfaceBGRA // BGRA
	default:
		return nil, fmt.Errorf("%w: unsupported CVPixelBuffer format", frame.ErrSurfaceUnavailable)
	}
	desc := frame.SurfaceDesc{Kind: frame.SurfaceCVPixelBuffer, Format: format, Size: image.Pt(int(a.width(pb)), int(a.height(pb)))}
	a.retain(pb)
	lease, e := frame.NewSurface(desc, CVPixelBuffer{PixelBuffer: pb, IOSurface: s}, nil, func() { a.release(pb) })
	if e != nil {
		a.release(pb)
	}
	return lease, e
}

type vtNativeEncoderAPI struct {
	create                                                                                                 func(uintptr, int32, int32, uint32, uintptr, uintptr, uintptr, uintptr, uintptr, *uintptr) int32
	prepare                                                                                                func(uintptr) int32
	encode                                                                                                 func(uintptr, uintptr, cmTime, cmTime, uintptr, uintptr, *uint32) int32
	complete                                                                                               func(uintptr, cmTime) int32
	invalidate                                                                                             func(uintptr)
	property                                                                                               func(uintptr, uintptr, uintptr) int32
	dataBuffer, formatDescription                                                                          func(uintptr) uintptr
	dataLength                                                                                             func(uintptr) uintptr
	copyData                                                                                               func(uintptr, uintptr, uintptr, *byte) int32
	getParam                                                                                               func(uintptr, uintptr, **byte, *uintptr, *uintptr, *int32) int32
	getHEVCParam                                                                                           func(uintptr, uintptr, **byte, *uintptr, *uintptr, *int32) int32
	hevcMain, maxFrameDelay                                                                                uintptr
	falseRef, requireHardware, realTime, noReorder, bitrate, fps, keyInterval, profile, baseline, forceKey uintptr
}

var encNativeLoad struct {
	once sync.Once
	a    vtNativeEncoderAPI
	err  error
}

func loadVTNativeEncoder() (*vtNativeEncoderAPI, error) {
	encNativeLoad.once.Do(func() { encNativeLoad.err = loadVTNativeEncoderFunctions(&encNativeLoad.a) })
	return &encNativeLoad.a, encNativeLoad.err
}
func loadVTNativeEncoderFunctions(a *vtNativeEncoderAPI) (err error) {
	defer func() {
		if e := recover(); e != nil {
			err = fmt.Errorf("hwcodec: native encoder loader: %v", e)
		}
	}()
	var handles []uintptr
	defer func() {
		if err != nil {
			for _, h := range handles {
				_ = purego.Dlclose(h)
			}
		}
	}()
	open := func(name string) (uintptr, error) {
		h, e := purego.Dlopen("/System/Library/Frameworks/"+name+".framework/"+name, purego.RTLD_LAZY|purego.RTLD_LOCAL)
		if e == nil {
			handles = append(handles, h)
		}
		return h, e
	}
	cf, e := open("CoreFoundation")
	if e != nil {
		return e
	}
	cm, e := open("CoreMedia")
	if e != nil {
		return e
	}
	vt, e := open("VideoToolbox")
	if e != nil {
		return e
	}
	for _, b := range []struct {
		h    uintptr
		name string
		dest any
	}{
		{vt, "VTCompressionSessionCreate", &a.create}, {vt, "VTCompressionSessionPrepareToEncodeFrames", &a.prepare},
		{vt, "VTCompressionSessionEncodeFrame", &a.encode}, {vt, "VTCompressionSessionCompleteFrames", &a.complete},
		{vt, "VTCompressionSessionInvalidate", &a.invalidate}, {vt, "VTSessionSetProperty", &a.property},
		{cm, "CMSampleBufferGetDataBuffer", &a.dataBuffer}, {cm, "CMSampleBufferGetFormatDescription", &a.formatDescription},
		{cm, "CMBlockBufferGetDataLength", &a.dataLength}, {cm, "CMBlockBufferCopyDataBytes", &a.copyData},
		{cm, "CMVideoFormatDescriptionGetH264ParameterSetAtIndex", &a.getParam},
	} {
		p, e := purego.Dlsym(b.h, b.name)
		if e != nil {
			return e
		}
		purego.RegisterFunc(b.dest, p)
	}
	for _, b := range []struct {
		h    uintptr
		name string
		dest *uintptr
	}{
		{cf, "kCFBooleanFalse", &a.falseRef}, {vt, "kVTVideoEncoderSpecification_RequireHardwareAcceleratedVideoEncoder", &a.requireHardware},
		{vt, "kVTCompressionPropertyKey_RealTime", &a.realTime}, {vt, "kVTCompressionPropertyKey_AllowFrameReordering", &a.noReorder},
		{vt, "kVTCompressionPropertyKey_AverageBitRate", &a.bitrate}, {vt, "kVTCompressionPropertyKey_ExpectedFrameRate", &a.fps},
		{vt, "kVTCompressionPropertyKey_MaxKeyFrameInterval", &a.keyInterval}, {vt, "kVTCompressionPropertyKey_ProfileLevel", &a.profile},
		{vt, "kVTProfileLevel_H264_Baseline_AutoLevel", &a.baseline}, {vt, "kVTEncodeFrameOptionKey_ForceKeyFrame", &a.forceKey},
	} {
		p, e := purego.Dlsym(b.h, b.name)
		if e != nil {
			return e
		}
		*b.dest = *(*uintptr)(unsafe.Pointer(p))
		if *b.dest == 0 {
			return fmt.Errorf("hwcodec: missing native encoder constant %s", b.name)
		}
	}
	// Older macOS can still use legacy H264 if the HEVC symbols are absent.
	if p, err := purego.Dlsym(cm, "CMVideoFormatDescriptionGetHEVCParameterSetAtIndex"); err == nil {
		purego.RegisterFunc(&a.getHEVCParam, p)
	}
	if p, err := purego.Dlsym(vt, "kVTProfileLevel_HEVC_Main_AutoLevel"); err == nil {
		a.hevcMain = *(*uintptr)(unsafe.Pointer(p))
	}
	// Optional, not required to load older macOS/codec implementations.
	if p, err := purego.Dlsym(vt, "kVTCompressionPropertyKey_MaxFrameDelayCount"); err == nil {
		a.maxFrameDelay = *(*uintptr)(unsafe.Pointer(p))
	}
	return nil
}

// SurfaceEncoderFactory creates a hardware-only VideoToolbox encoder that
// accepts imported IOSurface-backed CVPixelBuffers directly. It performs
// no CPU image allocation, readback, or pixel copy. VideoToolbox may
// internally convert/transfer formats on the device.
func SurfaceEncoderFactory(o Options) h264.SurfaceEncoderFactory {
	return macNativeEncoderFactory(o, media.H264)
}

func macNativeEncoderFactory(o Options, codec media.Codec) h264.SurfaceEncoderFactory {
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
		if e := ctx.Err(); e != nil {
			return nil, e
		}
		if o.FPS < 1 || o.FPS > 120 || math.IsNaN(o.FPS) || o.Bitrate < 1 || o.Bitrate > math.MaxInt32 || o.KeyframeInterval < 1 || o.KeyframeInterval > math.MaxInt32 || size.X%2 != 0 || size.Y%2 != 0 {
			return nil, errors.New("hwcodec: invalid native encoder settings")
		}
		if e := (frame.SurfaceDesc{Kind: frame.SurfaceCVPixelBuffer, Format: frame.SurfaceNV12, Size: size}).Validate(); e != nil {
			return nil, e
		}
		c, e := loadVTNative()
		if e != nil {
			return nil, e
		}
		a, e := loadVTNativeEncoder()
		if e != nil {
			return nil, e
		}
		if codec != media.H264 && (codec != media.H265 || a.getHEVCParam == nil || a.hevcMain == 0) {
			return nil, frame.ErrSurfaceUnavailable
		}
		enc := &macSurfaceEncoder{a: a, c: c, size: size, codec: codec, step: max(1, int64(math.Round(90000/o.FPS)))}
		if e = enc.open(o); e != nil {
			enc.Close()
			return nil, e
		}
		return enc, nil
	}
}

type macSurfaceEncoder struct {
	mu                      sync.Mutex
	a                       *vtNativeEncoderAPI
	c                       *vtNativeAPI
	size                    image.Point
	codec                   media.Codec
	session, keyframe       uintptr
	step, pts               int64
	bitrate                 int
	zeroDelay               bool
	closed, failed, started bool
}

func (e *macSurfaceEncoder) open(o Options) error {
	a, c := e.a, e.c
	spec := c.newDict()
	if spec == 0 {
		return errors.New("hwcodec: native encoder spec allocation")
	}
	defer c.release(spec)
	c.set(spec, a.requireHardware, c.trueRef)
	id, cb := registerVTCallback(&callbackResult{api: c})
	unregisterVTCallback(id)
	fourcc, profile := uint32(0x61766331), a.baseline
	if e.codec == media.H265 {
		fourcc, profile = 0x68766331, a.hevcMain
	}
	if st := a.create(0, int32(e.size.X), int32(e.size.Y), fourcc, spec, 0, 0, cb, 0, &e.session); st != 0 || e.session == 0 {
		return vtError("VTCompressionSessionCreate native hardware", st)
	}
	for _, p := range []struct{ k, v uintptr }{{a.realTime, c.trueRef}, {a.noReorder, a.falseRef}, {a.profile, profile}} {
		if st := a.property(e.session, p.k, p.v); st != 0 {
			return vtError("VTSessionSetProperty native hardware", st)
		}
	}
	for _, p := range []struct {
		k uintptr
		v int32
	}{{a.bitrate, int32(o.Bitrate)}, {a.fps, int32(math.Round(o.FPS))}, {a.keyInterval, int32(o.KeyframeInterval)}} {
		num := c.number(0, 3, &p.v)
		if num == 0 {
			return errors.New("hwcodec: native encoder property allocation")
		}
		st := a.property(e.session, p.k, num)
		c.release(num)
		if st != 0 {
			return vtError("VTSessionSetProperty native hardware", st)
		}
	}
	// We require a single completed output per submit. Ask a supporting
	// VideoToolbox encoder not to buffer additional frames; unlike Apple's
	// specialised low latency rate-control mode, this keeps Baseline
	// profile and the configured keyframe interval unchanged.
	e.zeroDelay = e.requestZeroFrameDelay()
	e.keyframe = c.newDict()
	if e.keyframe == 0 {
		return errors.New("hwcodec: native encoder keyframe property allocation")
	}
	c.set(e.keyframe, a.forceKey, c.trueRef)
	if st := a.prepare(e.session); st != 0 {
		return vtError("VTCompressionSessionPrepareToEncodeFrames", st)
	}
	e.bitrate = o.Bitrate
	return nil
}

func (e *macSurfaceEncoder) requestZeroFrameDelay() bool {
	if e.a.maxFrameDelay == 0 {
		return false
	}
	var zero int32
	num := e.c.number(0, 3, &zero)
	if num == 0 {
		return false
	}
	defer e.c.release(num)
	return e.a.property(e.session, e.a.maxFrameDelay, num) == 0
}

// A zero frame-delay property means frame N is emitted before the submit
// call for N returns. If the driver actually fulfilled that contract,
// CompleteFrames is redundant. Check the callback rather than trusting the
// requested property alone. The old completion fence remains necessary for
// unsupported drivers, dropped/failed output, and any asynchronous callback.
func (e *macSurfaceEncoder) finishSubmittedFrame(status int32, pts cmTime, r *callbackResult) int32 {
	if status == 0 && e.zeroDelay {
		r.mu.Lock()
		emitted := r.calls == 1 && r.status == 0 && r.buffer != 0
		r.mu.Unlock()
		if emitted {
			return 0
		}
	}
	return e.a.complete(e.session, pts)
}

type nativeVTClock struct {
	pts, duration int64
	scale         int32
}

func (e *macSurfaceEncoder) EncodeSurface(ctx context.Context, f frame.SurfaceFrame, reset bool) ([]byte, error) {
	return e.encodeSurfaceAt(ctx, f, reset, nil)
}
func (e *macSurfaceEncoder) encodeSurfaceAt(ctx context.Context, f frame.SurfaceFrame, reset bool, clock *nativeVTClock) (out []byte, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed || e.failed {
		return nil, frame.ErrSurfaceUnavailable
	}
	first := !e.started
	reset = reset || first
	var submitted bool
	err = f.Surface.Use(ctx, func(desc frame.SurfaceDesc, h any) error {
		if desc.Kind != frame.SurfaceCVPixelBuffer || desc.Size != e.size {
			return fmt.Errorf("%w: incompatible native input", frame.ErrSurfaceUnavailable)
		}
		pb, ok := h.(CVPixelBuffer)
		if !ok || pb.PixelBuffer == 0 || pb.IOSurface == 0 {
			return frame.ErrSurfaceUnavailable
		}
		a, c := e.a, e.c
		// Confirm the borrowed native resource matches the trusted descriptor.
		if c.iosurface(pb.PixelBuffer) != pb.IOSurface || image.Pt(int(c.width(pb.PixelBuffer)), int(c.height(pb.PixelBuffer))) != e.size {
			return frame.ErrSurfaceUnavailable
		}
		switch c.format(pb.PixelBuffer) {
		case cvBGRA:
			if desc.Format != frame.SurfaceBGRA {
				return frame.ErrSurfaceUnavailable
			}
		case nv12VideoRange, cvNV12Full:
			if desc.Format != frame.SurfaceNV12 {
				return frame.ErrSurfaceUnavailable
			}
		default:
			return frame.ErrSurfaceUnavailable
		}
		var props uintptr
		if reset {
			props = e.keyframe
		}
		r := &callbackResult{api: c}
		id, _ := registerVTCallback(r)
		defer unregisterVTCallback(id)
		var flags uint32
		stamp := nativeVTClock{pts: e.pts, duration: e.step, scale: 90000}
		if clock != nil {
			stamp = *clock
		}
		pts := cmTime{Value: stamp.pts, Timescale: stamp.scale, Flags: 1}
		e.pts += e.step
		submitted = true
		st := a.encode(e.session, pb.PixelBuffer, pts, cmTime{Value: stamp.duration, Timescale: stamp.scale, Flags: 1}, props, id, &flags)
		// CompleteFrames waits for the current picture; the lease remains
		// alive until hardware is done even if ctx expires meanwhile.
		wst := e.finishSubmittedFrame(st, pts, r)
		if wst != 0 {
			a.invalidate(e.session)
		}
		r.mu.Lock()
		sample, status, calls := r.buffer, r.status, r.calls
		r.buffer = 0
		r.sealed = true
		r.mu.Unlock()
		if sample != 0 {
			defer c.release(sample)
		}
		if st != 0 {
			return vtError("VTCompressionSessionEncodeFrame", st)
		}
		if wst != 0 {
			return vtError("VTCompressionSessionCompleteFrames", wst)
		}
		if status != 0 {
			return vtError("native encoder callback", status)
		}
		if calls != 1 || sample == 0 {
			return errors.New("hwcodec: native encoder did not emit exactly one packet")
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		var err error
		out, err = e.annexB(sample)
		if err != nil {
			return err
		}
		if reset {
			if e.codec == media.H264 {
				return h264.ValidateStart(out)
			}
			return validateVTStart(e.codec, out)
		}
		return nil
	})
	if err != nil && submitted {
		e.failed = true
		return nil, err
	}
	if err == nil {
		e.started = true
	}
	return out, err
}
func (e *macSurfaceEncoder) annexB(sample uintptr) ([]byte, error) {
	a := e.a
	block, fd := a.dataBuffer(sample), a.formatDescription(sample)
	if block == 0 || fd == 0 {
		return nil, errors.New("hwcodec: native encoder incomplete sample")
	}
	n := a.dataLength(block)
	if n == 0 || n > maxCompressedAU {
		return nil, errors.New("hwcodec: native encoder invalid packet size")
	}
	raw := make([]byte, int(n))
	if st := a.copyData(block, 0, n, &raw[0]); st != 0 {
		return nil, vtError("CMBlockBufferCopyDataBytes", st)
	}
	var ptr *byte
	var size, count uintptr
	var prefix int32
	get := a.getParam
	if e.codec == media.H265 {
		get = a.getHEVCParam
	}
	if get == nil {
		return nil, frame.ErrSurfaceUnavailable
	}
	if st := get(fd, 0, &ptr, &size, &count, &prefix); st != 0 {
		return nil, vtError("CMVideoFormatDescriptionGetParameterSetAtIndex", st)
	}
	if count == 0 || count > 32 || prefix != 4 {
		return nil, errors.New("hwcodec: unsupported native encoder AVCC format")
	}
	var idr bool
	for off := 0; off < len(raw); {
		if len(raw)-off < 4 {
			return nil, errors.New("hwcodec: native encoder truncated length")
		}
		l := int(binary.BigEndian.Uint32(raw[off:]))
		if l <= 0 || l > len(raw)-off-4 {
			return nil, errors.New("hwcodec: native encoder invalid length")
		}
		nal := raw[off+4 : off+4+l]
		format := vtAnnexCodec(e.codec)
		t := annexb.NALUnitType(format, nal)
		if t < 0 {
			return nil, errors.New("hwcodec: invalid native encoded NAL")
		}
		idr = idr || annexb.IsKeyframe(format, t)
		copy(raw[off:], []byte{0, 0, 0, 1})
		off += 4 + l
	}
	if !idr {
		return raw, nil
	}
	out := make([]byte, 0, len(raw)+256)
	for i := uintptr(0); i < count; i++ {
		if st := get(fd, i, &ptr, &size, &count, &prefix); st != 0 {
			return nil, vtError("native encoder parameter set", st)
		}
		if ptr == nil || size == 0 || size > 64<<10 || count > 32 || prefix != 4 || len(out)+int(size)+4 > maxCompressedAU-len(raw) {
			return nil, errors.New("hwcodec: invalid native encoder parameter set")
		}
		out = append(out, 0, 0, 0, 1)
		out = append(out, unsafe.Slice(ptr, int(size))...)
	}
	return append(out, raw...), nil
}
func (e *macSurfaceEncoder) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil
	}
	e.closed = true
	if e.session != 0 {
		e.a.invalidate(e.session)
		e.c.release(e.session)
		e.session = 0
	}
	if e.keyframe != 0 {
		e.c.release(e.keyframe)
		e.keyframe = 0
	}
	return nil
}
