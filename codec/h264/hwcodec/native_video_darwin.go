//go:build darwin

package hwcodec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"math"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/vaengine/av1"
	"github.com/VaalaCat/go-desktop/codec/video"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
	"github.com/ebitengine/purego"
)

const vtAVC = 0x61766331
const vtHEVC = 0x68766331
const vtAV1 = 0x61763031

func vtCodecType(c media.Codec) uint32 {
	switch c {
	case media.H264:
		return vtAVC
	case media.H265:
		return vtHEVC
	case media.AV1:
		return vtAV1
	}
	return 0
}

type vtDimensions struct{ Width, Height int32 }
type vtCodecAPI struct {
	hevc       func(uintptr, uintptr, *uintptr, *uintptr, int32, uintptr, *uintptr) int32
	format     func(uintptr, uint32, int32, int32, uintptr, *uintptr) int32
	dimensions func(uintptr) vtDimensions
	data       func(uintptr, *byte, int) uintptr
	string     func(uintptr, string, uint32) uintptr
	atoms      uintptr
}

var vtCodecLoad struct {
	once sync.Once
	api  vtCodecAPI
	err  error
}

func loadVTCodecAPI() (*vtCodecAPI, error) {
	vtCodecLoad.once.Do(func() { vtCodecLoad.err = bindVTCodecAPI(&vtCodecLoad.api) })
	return &vtCodecLoad.api, vtCodecLoad.err
}
func bindVTCodecAPI(a *vtCodecAPI) (err error) {
	// Retain frameworks on success; optional HEVC and AV1 symbols cannot
	// prevent H264 from loading on older supported Darwin versions.
	var libs []uintptr
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("hwcodec: extended VT ABI: %v", v)
		}
		if err != nil {
			for _, h := range libs {
				_ = purego.Dlclose(h)
			}
		}
	}()
	open := func(name string) (uintptr, error) {
		h, e := purego.Dlopen("/System/Library/Frameworks/"+name+".framework/"+name, purego.RTLD_LAZY|purego.RTLD_LOCAL)
		if e == nil {
			libs = append(libs, h)
		}
		return h, e
	}
	cm, e := open("CoreMedia")
	if e != nil {
		return e
	}
	cf, e := open("CoreFoundation")
	if e != nil {
		return e
	}
	bind := func(lib uintptr, name string, fn any) bool {
		p, e := purego.Dlsym(lib, name)
		if e != nil {
			return false
		}
		purego.RegisterFunc(fn, p)
		return true
	}
	if !bind(cm, "CMVideoFormatDescriptionGetDimensions", &a.dimensions) {
		return video.ErrUnsupported
	}
	bind(cm, "CMVideoFormatDescriptionCreateFromHEVCParameterSets", &a.hevc)
	bind(cm, "CMVideoFormatDescriptionCreate", &a.format)
	bind(cf, "CFDataCreate", &a.data)
	bind(cf, "CFStringCreateWithCString", &a.string)
	if p, e := purego.Dlsym(cm, "kCMFormatDescriptionExtension_SampleDescriptionExtensionAtoms"); e == nil {
		a.atoms = *(*uintptr)(unsafe.Pointer(p))
	}
	return nil
}
func (a *vtCodecAPI) supports(c media.Codec) bool {
	switch c {
	case media.H264:
		return true
	case media.H265:
		return a.hevc != nil
	case media.AV1:
		return a.format != nil && a.data != nil && a.string != nil && a.atoms != 0
	}
	return false
}
func (a *vtCodecAPI) annexDescription(cv *vtNativeAPI, c media.Codec, sets [][]byte) (uintptr, error) {
	if len(sets) == 0 || len(sets) > maxVTParameterSets {
		return 0, video.ErrNeedKeyframe
	}
	ptrs, sizes := make([]uintptr, len(sets)), make([]uintptr, len(sets))
	for i, b := range sets {
		if len(b) == 0 {
			return 0, video.ErrNeedKeyframe
		}
		ptrs[i], sizes[i] = uintptr(unsafe.Pointer(&b[0])), uintptr(len(b))
	}
	var fd uintptr
	var st int32
	if c == media.H264 {
		st = cv.formatDescription(0, uintptr(len(sets)), &ptrs[0], &sizes[0], 4, &fd)
	} else {
		if a.hevc == nil {
			return 0, video.ErrUnsupported
		}
		st = a.hevc(0, uintptr(len(sets)), &ptrs[0], &sizes[0], 4, 0, &fd)
	}
	runtime.KeepAlive(sets)
	if st != 0 || fd == 0 {
		if fd != 0 {
			cv.release(fd)
		}
		return 0, vtError("CMVideoFormatDescriptionCreateFromParameterSets", st)
	}
	return fd, nil
}
func (a *vtCodecAPI) av1Description(cv *vtNativeAPI, sh *av1.SequenceHeader, payload []byte, maxPixels int) (uintptr, error) {
	if !a.supports(media.AV1) {
		return 0, video.ErrUnsupported
	}
	record, e := vtAV1Config(sh, payload, maxPixels)
	if e != nil {
		return 0, e
	}
	data := a.data(0, &record[0], len(record))
	key := a.string(0, "av1C", 0x08000100)
	atoms, ext := cv.newDict(), cv.newDict()
	for _, v := range []uintptr{data, key, atoms, ext} {
		if v != 0 {
			defer cv.release(v)
		}
	}
	if data == 0 || key == 0 || atoms == 0 || ext == 0 {
		return 0, video.ErrUnsupported
	}
	cv.set(atoms, key, data)
	cv.set(ext, a.atoms, atoms)
	var fd uintptr
	st := a.format(0, vtAV1, int32(sh.MaxFrameWidth), int32(sh.MaxFrameHeight), ext, &fd)
	if st != 0 || fd == 0 {
		if fd != 0 {
			cv.release(fd)
		}
		return 0, vtError("CMVideoFormatDescriptionCreate AV1", st)
	}
	return fd, nil
}

func OpenDarwinNativeVideoEncoder(ctx context.Context, c video.EncoderConfig) (video.Encoder, error) {
	c, e := c.Normalize()
	if e != nil {
		return nil, e
	}
	if !c.Native || c.MaxSampleBytes > maxCompressedAU || (c.Codec != media.H264 && c.Codec != media.H265) {
		return nil, video.ErrUnsupported
	}
	o := Options{FPS: c.FPS, Bitrate: c.Bitrate, KeyframeInterval: c.KeyframeInterval}
	var enc h264.SurfaceEncoder
	if c.SourceSize != (image.Point{}) {
		enc, e = macNativeRegionFactory(o, c.Codec)(ctx, c.SourceSize, c.Region)
	} else {
		enc, e = macNativeEncoderFactory(o, c.Codec)(ctx, c.Size)
	}
	if e != nil {
		return nil, errors.Join(video.ErrUnsupported, e)
	}
	if enc == nil {
		return nil, video.ErrUnsupported
	}
	return &darwinNativeVideoEncoder{cfg: c, enc: enc, first: true}, nil
}

type timedSurfaceEncoder interface {
	encodeSurfaceAt(context.Context, frame.SurfaceFrame, bool, *nativeVTClock) ([]byte, error)
}
type darwinNativeVideoEncoder struct {
	cfg                                     video.EncoderConfig
	enc                                     h264.SurfaceEncoder
	pending                                 *media.Sample
	first, flushed, closed, failed, havePTS bool
	lastPTS                                 int64
}

func (e *darwinNativeVideoEncoder) Send(ctx context.Context, i video.Input) error {
	if e.closed || e.failed {
		return video.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if e.pending != nil {
		return video.ErrAgain
	}
	if err := i.Validate(e.cfg); err != nil {
		return err
	}
	if i.PTS < 0 || e.havePTS && i.PTS <= e.lastPTS {
		return fmt.Errorf("video: encoder PTS must strictly increase")
	}
	enc, ok := e.enc.(timedSurfaceEncoder)
	if !ok {
		return video.ErrUnsupported
	}
	reset := e.first || e.flushed || i.ForceKeyframe
	clock := nativeVTClock{pts: i.PTS, scale: int32(i.TimeScale), duration: max(1, int64(math.Round(float64(i.TimeScale)/e.cfg.FPS)))}
	data, err := enc.encodeSurfaceAt(ctx, frame.SurfaceFrame{Surface: i.Surface, Time: time.Now()}, reset, &clock)
	if err != nil {
		e.failed = true
		return err
	}
	key := nativeEncodedKey(e.cfg.Codec, data)
	if len(data) == 0 || len(data) > e.cfg.MaxSampleBytes || reset && !key {
		e.failed = true
		return fmt.Errorf("video: invalid native encoded access unit")
	}
	e.pending = &media.Sample{Codec: e.cfg.Codec, Data: data, PTS: i.PTS, DTS: i.PTS, HasDTS: true, TimeScale: i.TimeScale, Keyframe: key, Discontinuity: e.first || e.flushed}
	e.havePTS, e.lastPTS = true, i.PTS
	e.first, e.flushed = false, false
	return nil
}
func (e *darwinNativeVideoEncoder) Receive(ctx context.Context) (media.Sample, error) {
	if e.closed || e.failed {
		return media.Sample{}, video.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return media.Sample{}, err
	}
	if e.pending == nil {
		if e.flushed {
			return media.Sample{}, io.EOF
		}
		return media.Sample{}, video.ErrAgain
	}
	out := *e.pending
	e.pending = nil
	return out, nil
}
func (e *darwinNativeVideoEncoder) Flush(ctx context.Context) error {
	if e.closed || e.failed {
		return video.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	e.flushed = true
	return nil
}
func (e *darwinNativeVideoEncoder) Close() error {
	if e.closed {
		return nil
	}
	e.closed = true
	e.pending = nil
	return e.enc.Close()
}

func OpenDarwinNativeVideoDecoder(ctx context.Context, c video.DecoderConfig) (video.Decoder, error) {
	c, e := c.Normalize()
	if e != nil {
		return nil, e
	}
	if !c.Native || c.MaxSampleBytes > maxCompressedAU || vtCodecType(c.Codec) == 0 {
		return nil, video.ErrUnsupported
	}
	if e = ctx.Err(); e != nil {
		return nil, e
	}
	cv, e := loadVTNative()
	if e != nil {
		return nil, errors.Join(video.ErrUnsupported, e)
	}
	api, e := loadVTCodecAPI()
	if e != nil {
		return nil, errors.Join(video.ErrUnsupported, e)
	}
	if !api.supports(c.Codec) || cv.supported(vtCodecType(c.Codec)) == 0 {
		return nil, video.ErrUnsupported
	}
	return &darwinNativeVideoDecoder{cfg: c, cv: cv, api: api, dec: &macSurfaceDecoder{a: cv, size: c.Size}}, nil
}

type darwinNativeVideoDecoder struct {
	cfg                                       video.DecoderConfig
	cv                                        *vtNativeAPI
	api                                       *vtCodecAPI
	dec                                       *macSurfaceDecoder
	params                                    vtParamStore
	av1Seq                                    *av1.SequenceHeader
	av1Payload                                []byte
	config                                    []byte
	pending                                   *video.Picture
	active                                    atomic.Int32
	track                                     uint32
	started, flushed, drained, failed, closed bool
}

func (d *darwinNativeVideoDecoder) reset() {
	d.dec.destroy()
	d.params = vtParamStore{}
	d.av1Seq, d.av1Payload = nil, nil
	d.config = nil
	d.started, d.flushed, d.drained = false, false, false
}
func (d *darwinNativeVideoDecoder) adopt(fd uintptr) error {
	dim := d.api.dimensions(fd)
	if dim.Width < 1 || dim.Height < 1 || dim.Width > 65535 || dim.Height > 65535 || int64(dim.Width)*int64(dim.Height) > int64(d.cfg.MaxPixels) {
		d.cv.release(fd)
		return video.ErrUnsupported
	}
	return d.dec.adoptDescription(fd)
}
func (d *darwinNativeVideoDecoder) annex(ctx context.Context, data []byte, key bool) ([]byte, error) {
	payload, nalKey, changed, e := parseVTAnnexB(d.cfg.Codec, data, &d.params)
	if e != nil {
		return nil, e
	}
	if len(payload) == 0 || key && !nalKey {
		return nil, video.ErrNeedKeyframe
	}
	if d.dec.session == 0 || changed {
		if !nalKey || !key || !d.params.complete(d.cfg.Codec) {
			return nil, video.ErrNeedKeyframe
		}
		fd, e := d.api.annexDescription(d.cv, d.cfg.Codec, d.params.ordered())
		if e != nil {
			return nil, e
		}
		if e = d.adopt(fd); e != nil {
			return nil, e
		}
	}
	return payload, ctx.Err()
}
func (d *darwinNativeVideoDecoder) av1Packet(ctx context.Context, data []byte, key bool) ([]byte, error) {
	tu, e := av1.ParseTemporalUnit(data, d.av1Seq)
	if e != nil {
		return nil, e
	}
	if !tu.HasFrame || key && !tu.Keyframe {
		return nil, video.ErrNeedKeyframe
	}
	if tu.SequenceHeader != nil && (!bytes.Equal(tu.SequenceHeader.Payload, d.av1Payload) || d.dec.session == 0) {
		if !key || !tu.Keyframe {
			return nil, video.ErrNeedKeyframe
		}
		fd, e := d.api.av1Description(d.cv, tu.Sequence, tu.SequenceHeader.Payload, d.cfg.MaxPixels)
		if e != nil {
			return nil, e
		}
		if e = d.adopt(fd); e != nil {
			return nil, e
		}
		d.av1Seq, d.av1Payload = tu.Sequence, bytes.Clone(tu.SequenceHeader.Payload)
	}
	if d.dec.session == 0 {
		return nil, video.ErrNeedKeyframe
	}
	// VideoToolbox expects the complete low-overhead temporal unit, with
	// OBU size fields intact. Require one completed native callback.
	return data, ctx.Err()
}
func (d *darwinNativeVideoDecoder) Send(ctx context.Context, s media.Sample) error {
	if d.closed || d.failed {
		return video.ErrClosed
	}
	if e := ctx.Err(); e != nil {
		return e
	}
	if s.Codec != d.cfg.Codec || s.TimeScale != d.cfg.TimeScale || d.track != 0 && s.TrackID != 0 && s.TrackID != d.track {
		return fmt.Errorf("video: track or clock changed")
	}
	if e := s.Validate(d.cfg.MaxSampleBytes); e != nil {
		return e
	}
	if d.pending != nil && !s.Discontinuity {
		return video.ErrAgain
	}
	if d.flushed && !d.drained && !s.Discontinuity {
		return video.ErrAgain
	}
	active := d.active.Load()
	if d.pending != nil && s.Discontinuity {
		active--
	}
	if !s.Configuration && active >= int32(d.cfg.MaxPictures) {
		return video.ErrAgain
	}
	if d.pending != nil {
		_ = d.pending.Close()
		d.pending = nil
	}
	if s.Discontinuity && (d.started || d.flushed) || s.Configuration && d.started || d.flushed {
		d.reset()
	}
	if s.Configuration {
		d.config = bytes.Clone(s.Data)
		if s.TrackID != 0 {
			d.track = s.TrackID
		}
		return nil
	}
	if !d.started && !s.Keyframe {
		return video.ErrNeedKeyframe
	}
	data := s.Data
	if !d.started && len(d.config) > 0 && !bytes.HasPrefix(data, d.config) {
		if len(data) > d.cfg.MaxSampleBytes-len(d.config) {
			return fmt.Errorf("video: merged config exceeds byte limit")
		}
		data = append(bytes.Clone(d.config), data...)
	}
	var payload []byte
	var e error
	if d.cfg.Codec == media.AV1 {
		payload, e = d.av1Packet(ctx, data, s.Keyframe)
	} else {
		payload, e = d.annex(ctx, data, s.Keyframe)
	}
	if e != nil {
		d.failed = true
		return e
	}
	result, e := d.dec.pictureAt(ctx, payload, s.PTS, int32(s.TimeScale))
	if e != nil {
		d.failed = true
		return e
	}
	if result.Surface == nil {
		d.failed = true
		return video.ErrUnsupported
	}
	desc, e := result.Surface.Desc()
	if e != nil || int64(desc.Size.X)*int64(desc.Size.Y) > int64(d.cfg.MaxPixels) {
		_ = result.Close()
		d.failed = true
		return video.ErrUnsupported
	}
	d.active.Add(1)
	out, e := video.NewSurface(result.Surface, s.PTS, d.cfg.TimeScale, func() { d.active.Add(-1) })
	if e != nil {
		d.active.Add(-1)
		_ = result.Close()
		d.failed = true
		return e
	}
	d.pending = out
	d.started = true
	d.config = nil
	if s.TrackID != 0 {
		d.track = s.TrackID
	}
	return nil
}
func (d *darwinNativeVideoDecoder) Receive(ctx context.Context) (*video.Picture, error) {
	if d.closed || d.failed {
		return nil, video.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if d.pending == nil {
		if d.flushed {
			d.drained = true
			return nil, io.EOF
		}
		return nil, video.ErrAgain
	}
	out := d.pending
	d.pending = nil
	return out, nil
}
func (d *darwinNativeVideoDecoder) Flush(ctx context.Context) error {
	if d.closed || d.failed {
		return video.ErrClosed
	}
	if e := ctx.Err(); e != nil {
		return e
	}
	d.flushed, d.drained = true, false
	return nil
}
func (d *darwinNativeVideoDecoder) Close() error {
	if d.closed {
		return nil
	}
	d.closed = true
	_ = d.pending.Close()
	d.pending = nil
	// Returned CVPixelBuffers are independently CFRetained, so they remain
	// valid after session invalidation/close, including asynchronous consumers
	// that separately retained a Surface lease.
	d.dec.destroy()
	d.config = nil
	return nil
}

// ProbeDarwinNativeVideo reports only installed hardware codec capability.
// Encoding is checked by opening a small require-hardware session.
// AV1 decode additionally creates a real require-hardware session from a
// representative 8-bit Main sequence header. No AV1 encoder is advertised.
func ProbeDarwinNativeVideo(ctx context.Context) ([]video.Capability, error) {
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	cv, e := loadVTNative()
	if e != nil {
		return nil, nil
	}
	api, e := loadVTCodecAPI()
	if e != nil {
		return nil, nil
	}
	var out []video.Capability
	for _, codec := range []media.Codec{media.H264, media.H265, media.AV1} {
		if e = ctx.Err(); e != nil {
			return nil, e
		}
		if !api.supports(codec) {
			continue
		}
		cap := video.Capability{Codec: codec, Backend: "videotoolbox-native", Hardware: true, NativeOnly: true}
		if cv.supported(vtCodecType(codec)) != 0 {
			cap.Decode, cap.NativeDecode = true, true
			if codec == media.AV1 {
				// Representative probe header from hwmediacodec's Apache-2.0-licensed
				// AV1 hardware session probe (320x240 8-bit Main, SVT-AV1).
				payload := []byte{0x02, 0x00, 0x00, 0x05, 0x21, 0xe7, 0xfd, 0xe2, 0x57, 0xc8, 0x02}
				sh, err := av1.ParseSequenceHeader(payload)
				ok := false
				if err == nil {
					fd, err := api.av1Description(cv, sh, payload, frame.DefaultMaxPixels)
					if err == nil {
						dec := &macSurfaceDecoder{a: cv}
						ok = dec.adoptDescription(fd) == nil
						dec.destroy()
					}
				}
				cap.Decode, cap.NativeDecode = ok, ok
			}
		}
		if codec != media.AV1 {
			o := Options{FPS: 30, Bitrate: 2_000_000, KeyframeInterval: 60}
			enc, err := macNativeEncoderFactory(o, codec)(ctx, image.Pt(320, 192))
			if err == nil && enc != nil {
				cap.Encode, cap.NativeEncode = true, true
				_ = enc.Close()
				roi, err := macNativeRegionFactory(o, codec)(ctx, image.Pt(640, 384), image.Rect(0, 0, 320, 192))
				if err == nil && roi != nil {
					cap.NativeRegionEncode = true
					_ = roi.Close()
				}
			}
		}
		if cap.NativeEncode || cap.NativeDecode {
			out = append(out, cap)
		}
	}
	return out, ctx.Err()
}
