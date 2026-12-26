//go:build darwin

package hwcodec

// Unlike the CPU adapter, this narrow VideoToolbox path never locks a pixel
// buffer base address. CoreVideo returns the IOSurface-backed NV12 buffer
// that the hardware decoder produced; clients import it into Metal via
// CVMetalTextureCacheCreateTextureFromImage or IOSurface APIs.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/ebitengine/purego"
	"github.com/shibukawa/hwmediacodec/mediaformat/annexb"
)

// CVPixelBuffer is borrowed for the duration of Surface.Use. A consumer
// submitting Metal work must retain the Surface through command completion.
type CVPixelBuffer = frame.CVPixelBufferHandle

type cmTime struct {
	Value     int64
	Timescale int32
	Flags     uint32
	Epoch     int64
}
type cmTiming struct{ Duration, Presentation, Decode cmTime }
type vtCallbackRecord struct{ Callback, Refcon uintptr }

const nv12VideoRange uint32 = 0x34323076 // '420v'

type vtNativeAPI struct {
	retain                                                  func(uintptr) uintptr
	release                                                 func(uintptr)
	dict                                                    func(uintptr, int, uintptr, uintptr) uintptr
	set                                                     func(uintptr, uintptr, uintptr)
	number                                                  func(uintptr, int, *int32) uintptr
	trueRef, keyCallbacks, valueCallbacks                   uintptr
	pixelFormatKey, iosurfaceKey, metalKey, requireHardware uintptr
	formatDescription                                       func(uintptr, uintptr, *uintptr, *uintptr, int32, *uintptr) int32
	block                                                   func(uintptr, uintptr, uintptr, uintptr, uintptr, uintptr, uintptr, uint32, *uintptr) int32
	replace                                                 func(*byte, uintptr, uintptr, uintptr) int32
	sample                                                  func(uintptr, uintptr, uintptr, int, int, *cmTiming, int, *uintptr, *uintptr) int32
	width, height, iosurface                                func(uintptr) uintptr
	format                                                  func(uintptr) uint32
	create                                                  func(uintptr, uintptr, uintptr, uintptr, *vtCallbackRecord, *uintptr) int32
	decode                                                  func(uintptr, uintptr, uint32, uintptr, *uint32) int32
	wait                                                    func(uintptr) int32
	invalidate                                              func(uintptr)
	supported                                               func(uint32) uint8
}

var vtLoad struct {
	once sync.Once
	a    vtNativeAPI
	err  error
}

func loadVTNative() (*vtNativeAPI, error) {
	vtLoad.once.Do(func() { vtLoad.err = loadVTNativeFunctions(&vtLoad.a) })
	return &vtLoad.a, vtLoad.err
}
func loadVTNativeFunctions(a *vtNativeAPI) (retErr error) {
	// A missing symbol returns a capability error, not a process panic.
	defer func() {
		if e := recover(); e != nil {
			retErr = fmt.Errorf("hwcodec: VideoToolbox loader: %v", e)
		}
	}()
	var handles []uintptr
	defer func() {
		if retErr != nil {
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
	cv, e := open("CoreVideo")
	if e != nil {
		return e
	}
	vt, e := open("VideoToolbox")
	if e != nil {
		return e
	}
	type binding struct {
		h    uintptr
		name string
		dest any
	}
	for _, b := range []binding{
		{cf, "CFRetain", &a.retain}, {cf, "CFRelease", &a.release}, {cf, "CFDictionaryCreateMutable", &a.dict},
		{cf, "CFDictionarySetValue", &a.set}, {cf, "CFNumberCreate", &a.number},
		{cm, "CMVideoFormatDescriptionCreateFromH264ParameterSets", &a.formatDescription},
		{cm, "CMBlockBufferCreateWithMemoryBlock", &a.block}, {cm, "CMBlockBufferReplaceDataBytes", &a.replace},
		{cm, "CMSampleBufferCreateReady", &a.sample},
		{cv, "CVPixelBufferGetWidth", &a.width}, {cv, "CVPixelBufferGetHeight", &a.height},
		{cv, "CVPixelBufferGetPixelFormatType", &a.format}, {cv, "CVPixelBufferGetIOSurface", &a.iosurface},
		{vt, "VTDecompressionSessionCreate", &a.create}, {vt, "VTDecompressionSessionDecodeFrame", &a.decode},
		{vt, "VTDecompressionSessionWaitForAsynchronousFrames", &a.wait}, {vt, "VTDecompressionSessionInvalidate", &a.invalidate},
		{vt, "VTIsHardwareDecodeSupported", &a.supported},
	} {
		p, e := purego.Dlsym(b.h, b.name)
		if e != nil {
			return e
		}
		purego.RegisterFunc(b.dest, p)
	}
	for _, b := range []struct {
		h      uintptr
		name   string
		dest   *uintptr
		direct bool
	}{
		{cf, "kCFBooleanTrue", &a.trueRef, false},
		{cf, "kCFTypeDictionaryKeyCallBacks", &a.keyCallbacks, true}, {cf, "kCFTypeDictionaryValueCallBacks", &a.valueCallbacks, true},
		{cv, "kCVPixelBufferPixelFormatTypeKey", &a.pixelFormatKey, false},
		{cv, "kCVPixelBufferIOSurfacePropertiesKey", &a.iosurfaceKey, false},
		{cv, "kCVPixelBufferMetalCompatibilityKey", &a.metalKey, false},
		{vt, "kVTVideoDecoderSpecification_RequireHardwareAcceleratedVideoDecoder", &a.requireHardware, false},
	} {
		p, e := purego.Dlsym(b.h, b.name)
		if e != nil {
			return e
		}
		if !b.direct {
			p = *(*uintptr)(unsafe.Pointer(p))
		}
		if p == 0 {
			return fmt.Errorf("hwcodec: missing VideoToolbox constant %s", b.name)
		}
		*b.dest = p
	}
	return nil // successful framework handles intentionally remain loaded
}

type callbackResult struct {
	mu     sync.Mutex
	api    *vtNativeAPI
	buffer uintptr
	status int32
	calls  uint32
	sealed bool
}

var vtCallbacks struct {
	mu       sync.Mutex
	once     sync.Once
	callback uintptr
	next     uintptr
	requests map[uintptr]*callbackResult
}

func registerVTCallback(r *callbackResult) (uintptr, uintptr) {
	vtCallbacks.once.Do(func() {
		vtCallbacks.requests = make(map[uintptr]*callbackResult)
		// The two trailing CMTime structs are deliberately ignored.
		vtCallbacks.callback = purego.NewCallback(func(_ uintptr, ref uintptr, status int32, _ uint32, pb uintptr) uintptr {
			vtCallbacks.mu.Lock()
			r := vtCallbacks.requests[ref]
			vtCallbacks.mu.Unlock()
			if r == nil {
				return 0
			}
			r.mu.Lock()
			defer r.mu.Unlock()
			if r.sealed {
				return 0
			}
			r.calls++
			r.status = status
			if r.buffer != 0 {
				r.api.release(r.buffer)
				r.buffer = 0
			}
			if status == 0 && pb != 0 {
				r.buffer = r.api.retain(pb)
			}
			return 0
		})
	})
	vtCallbacks.mu.Lock()
	defer vtCallbacks.mu.Unlock()
	vtCallbacks.next++
	id := vtCallbacks.next
	vtCallbacks.requests[id] = r
	return id, vtCallbacks.callback
}
func unregisterVTCallback(id uintptr) {
	vtCallbacks.mu.Lock()
	delete(vtCallbacks.requests, id)
	vtCallbacks.mu.Unlock()
}

func vtError(op string, status int32) error { return fmt.Errorf("hwcodec: %s OSStatus=%d", op, status) }

// SurfaceDecoderFactory opens a hardware-only decoder. The session is created
// lazily upon receiving a complete SPS/PPS+IDR. No software/readback fallback
// occurs here: callers may choose the independent CPU decoder explicitly.
func SurfaceDecoderFactory(ctx context.Context, size image.Point) (h264.SurfaceDecoder, error) {
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	a, e := loadVTNative()
	if e != nil {
		return nil, fmt.Errorf("%w: %v", frame.ErrSurfaceUnavailable, e)
	}
	if a.supported(0x61766331) == 0 {
		return nil, fmt.Errorf("%w: VideoToolbox hardware H264 unavailable", frame.ErrSurfaceUnavailable)
	}
	return &macSurfaceDecoder{a: a, size: size}, nil
}

type macSurfaceDecoder struct {
	mu                     sync.Mutex
	a                      *vtNativeAPI
	size                   image.Point
	session, description   uintptr
	sps, pps               []byte
	pendingSPS, pendingPPS []byte
	sequence               uint64
	closed, failed         bool
}

func (a *vtNativeAPI) newDict() uintptr { return a.dict(0, 0, a.keyCallbacks, a.valueCallbacks) }
func (d *macSurfaceDecoder) openSession(sps, pps []byte) error {
	a := d.a
	nals := [2]uintptr{uintptr(unsafe.Pointer(&sps[0])), uintptr(unsafe.Pointer(&pps[0]))}
	sizes := [2]uintptr{uintptr(len(sps)), uintptr(len(pps))}
	var fd uintptr
	st := a.formatDescription(0, 2, &nals[0], &sizes[0], 4, &fd)
	runtime.KeepAlive(sps)
	runtime.KeepAlive(pps)
	if st != 0 || fd == 0 {
		if fd != 0 {
			a.release(fd)
		}
		return vtError("format description", st)
	}
	if err := d.adoptDescription(fd); err != nil {
		return err
	}
	d.sps, d.pps = bytes.Clone(sps), bytes.Clone(pps)
	return nil
}

// adoptDescription consumes fd, even when session creation fails.
func (d *macSurfaceDecoder) adoptDescription(fd uintptr) error {
	a := d.a
	var st int32
	kept := false
	defer func() {
		if !kept {
			a.release(fd)
		}
	}()
	spec, attrs, ios := a.newDict(), a.newDict(), a.newDict()
	for _, v := range []uintptr{spec, attrs, ios} {
		if v != 0 {
			defer a.release(v)
		}
	}
	if spec == 0 || attrs == 0 || ios == 0 {
		return errors.New("hwcodec: failed to allocate VideoToolbox dictionaries")
	}
	pix := int32(nv12VideoRange)
	num := a.number(0, 3, &pix) // kCFNumberSInt32Type
	if num == 0 {
		return errors.New("hwcodec: failed to allocate pixel format")
	}
	defer a.release(num)
	a.set(spec, a.requireHardware, a.trueRef)
	a.set(attrs, a.pixelFormatKey, num)
	a.set(attrs, a.iosurfaceKey, ios)
	a.set(attrs, a.metalKey, a.trueRef)
	// Callback uses only sourceFrameRefCon, scoped to each submitted picture.
	id, cb := registerVTCallback(&callbackResult{api: a})
	unregisterVTCallback(id)
	record := vtCallbackRecord{Callback: cb}
	var session uintptr
	if st = a.create(0, fd, spec, attrs, &record, &session); st != 0 || session == 0 {
		if session != 0 {
			a.invalidate(session)
			a.release(session)
		}
		return vtError("VTDecompressionSessionCreate (hardware native NV12)", st)
	}
	d.destroy()
	d.session, d.description = session, fd
	kept = true
	return nil
}
func (d *macSurfaceDecoder) destroy() {
	a := d.a
	if d.session != 0 {
		a.invalidate(d.session)
		a.release(d.session)
		d.session = 0
	}
	if d.description != 0 {
		a.release(d.description)
		d.description = 0
	}
}
func (d *macSurfaceDecoder) picture(ctx context.Context, payload []byte) (frame.SurfaceFrame, error) {
	return d.pictureAt(ctx, payload, int64(d.sequence+1), 30)
}
func (d *macSurfaceDecoder) pictureAt(ctx context.Context, payload []byte, pts int64, timescale int32) (frame.SurfaceFrame, error) {
	var out frame.SurfaceFrame
	if err := ctx.Err(); err != nil {
		return out, err
	}
	if len(payload) == 0 || len(payload) > maxCompressedAU || timescale <= 0 {
		return out, frame.ErrSurfaceUnavailable
	}
	a := d.a
	var block uintptr
	if st := a.block(0, 0, uintptr(len(payload)), 0, 0, 0, uintptr(len(payload)), 1, &block); st != 0 || block == 0 {
		return out, vtError("CMBlockBufferCreateWithMemoryBlock", st)
	}
	defer a.release(block)
	if st := a.replace(&payload[0], block, 0, uintptr(len(payload))); st != 0 {
		return out, vtError("CMBlockBufferReplaceDataBytes", st)
	}
	var sample uintptr
	size := uintptr(len(payload))
	d.sequence++
	timing := cmTiming{Presentation: cmTime{Value: pts, Timescale: timescale, Flags: 1}}
	if st := a.sample(0, block, d.description, 1, 1, &timing, 1, &size, &sample); st != 0 || sample == 0 {
		return out, vtError("CMSampleBufferCreateReady", st)
	}
	defer a.release(sample)
	r := &callbackResult{api: a}
	id, _ := registerVTCallback(r)
	defer unregisterVTCallback(id)
	var flags uint32
	st := a.decode(d.session, sample, 0, id, &flags)
	// No B pictures or temporal processing: require exactly one completed
	// callback for the complete access unit, never return a stale picture.
	wst := a.wait(d.session)
	if wst != 0 {
		a.invalidate(d.session)
	}
	r.mu.Lock()
	pb, status, calls := r.buffer, r.status, r.calls
	r.buffer = 0
	r.sealed = true
	r.mu.Unlock()
	owned := false
	defer func() {
		if pb != 0 && !owned {
			a.release(pb)
		}
	}()
	if st != 0 {
		return out, vtError("VTDecompressionSessionDecodeFrame", st)
	}
	if wst != 0 {
		return out, vtError("VTDecompressionSessionWaitForAsynchronousFrames", wst)
	}
	if status != 0 {
		return out, vtError("decode callback", status)
	}
	if calls != 1 || pb == 0 {
		return out, errors.New("hwcodec: native decoder did not produce one picture")
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	s := a.iosurface(pb)
	dim := image.Pt(int(a.width(pb)), int(a.height(pb)))
	if s == 0 || a.format(pb) != nv12VideoRange || d.size != (image.Point{}) && d.size != dim {
		return out, fmt.Errorf("%w: decoder produced incompatible native pixel buffer", frame.ErrSurfaceUnavailable)
	}
	lease, e := frame.NewSurface(frame.SurfaceDesc{Kind: frame.SurfaceCVPixelBuffer, Format: frame.SurfaceNV12, Size: dim}, CVPixelBuffer{PixelBuffer: pb, IOSurface: s}, nil, func() { a.release(pb) })
	if e != nil {
		return out, e
	}
	owned = true
	return frame.SurfaceFrame{Surface: lease, Sequence: d.sequence, Time: time.Now()}, nil
}
func (d *macSurfaceDecoder) DecodeSurface(ctx context.Context, data []byte) (out frame.SurfaceFrame, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.failed {
		return out, frame.ErrSurfaceUnavailable
	}
	if len(data) == 0 || len(data) > maxCompressedAU {
		return out, errors.New("hwcodec: invalid native stream payload size")
	}
	defer func() {
		if err != nil {
			d.failed = true
			out.Close()
			out = frame.SurfaceFrame{}
		}
	}()
	r := annexb.NewReader(bytes.NewReader(data), "h264")
	for {
		au, e := r.Next()
		if errors.Is(e, io.EOF) {
			break
		}
		if e != nil {
			return out, e
		}
		sps, pps, payload, idr, e := surfaceAU(au)
		if e != nil {
			return out, e
		}
		if sps == nil {
			sps = d.pendingSPS
		}
		if pps == nil {
			pps = d.pendingPPS
		}
		d.pendingSPS, d.pendingPPS = sps, pps
		if len(payload) == 0 {
			continue
		}
		if d.session == 0 || !bytes.Equal(sps, d.sps) || !bytes.Equal(pps, d.pps) {
			if !idr || len(sps) == 0 || len(pps) == 0 {
				return out, errors.New("hwcodec: native decode requires SPS/PPS and IDR")
			}
			if e = d.openSession(sps, pps); e != nil {
				return out, e
			}
		}
		next, e := d.picture(ctx, payload)
		if e != nil {
			return out, e
		}
		out.Close()
		out = next
	}
	if out.Surface == nil {
		return out, errors.New("hwcodec: no native picture")
	}
	return out, nil
}

func (d *macSurfaceDecoder) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.closed {
		d.closed = true
		d.destroy()
	}
	return nil
}
