package hwcodec

import (
	"context"
	"fmt"
	"image"
	"io"
	"sync"
	"sync/atomic"
	"unsafe"

	h264hw "github.com/VaalaCat/go-desktop/codec/h264/hwcodec"
	"github.com/VaalaCat/go-desktop/codec/video"
	"github.com/VaalaCat/go-desktop/media"
	"github.com/ebitengine/purego"
)

const (
	androidAVC            = "video/avc"
	androidTryAgain       = -1
	androidFormatChanged  = -2
	androidBuffersChanged = -3
	androidCodecConfig    = 2
	androidEOS            = 4
	androidI420           = 19
	androidNV12           = 21
)

// androidBufferInfo matches AMediaCodecBufferInfo in NdkMediaCodec.h.
type androidBufferInfo struct {
	offset, size int32
	pts          int64
	flags        uint32
}

var androidMedia struct {
	create                     func(string) uintptr
	delete, start, stop, flush func(uintptr) int32
	configure                  func(uintptr, uintptr, uintptr, uintptr, uint32) int32
	input                      func(uintptr, int64) int
	output                     func(uintptr, *androidBufferInfo, int64) int
	inputBuffer, outputBuffer  func(uintptr, uintptr, *uintptr) *byte
	queue                      func(uintptr, uintptr, int, uintptr, uint64, uint32) int32
	release                    func(uintptr, uintptr, bool) int32
	outputFormat               func(uintptr) uintptr
	newFormat                  func() uintptr
	deleteFormat               func(uintptr) int32
	setInt                     func(uintptr, string, int32)
	setString                  func(uintptr, string, string)
	getInt                     func(uintptr, string, *int32) bool
}

var loadAndroidMedia = sync.OnceValue(func() error {
	lib, err := purego.Dlopen("libmediandk.so", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return err
	}
	bindings := []struct {
		name string
		fn   any
	}{
		{"AMediaCodec_createDecoderByType", &androidMedia.create}, {"AMediaCodec_delete", &androidMedia.delete},
		{"AMediaCodec_start", &androidMedia.start}, {"AMediaCodec_stop", &androidMedia.stop}, {"AMediaCodec_flush", &androidMedia.flush},
		{"AMediaCodec_configure", &androidMedia.configure}, {"AMediaCodec_dequeueInputBuffer", &androidMedia.input},
		{"AMediaCodec_dequeueOutputBuffer", &androidMedia.output}, {"AMediaCodec_getInputBuffer", &androidMedia.inputBuffer},
		{"AMediaCodec_getOutputBuffer", &androidMedia.outputBuffer}, {"AMediaCodec_queueInputBuffer", &androidMedia.queue},
		{"AMediaCodec_releaseOutputBuffer", &androidMedia.release}, {"AMediaCodec_getOutputFormat", &androidMedia.outputFormat},
		{"AMediaFormat_new", &androidMedia.newFormat}, {"AMediaFormat_delete", &androidMedia.deleteFormat},
		{"AMediaFormat_setInt32", &androidMedia.setInt}, {"AMediaFormat_setString", &androidMedia.setString}, {"AMediaFormat_getInt32", &androidMedia.getInt},
	}
	for _, b := range bindings {
		addr, err := purego.Dlsym(lib, b.name)
		if err != nil {
			_ = purego.Dlclose(lib)
			return err
		}
		purego.RegisterFunc(b.fn, addr)
	}
	return nil
})

func probePlatformCPUDecoder(ctx context.Context) ([]video.Capability, error) {
	d, _, err := openPlatformCPUDecoder(ctx, video.DecoderConfig{Codec: media.H264, Size: image.Pt(320, 240)})
	if err != nil {
		return nil, err
	}
	if err := d.Close(); err != nil {
		return nil, err
	}
	return []video.Capability{{Codec: media.H264, Backend: "MediaCodec", Decode: true}}, nil
}

func openPlatformCPUDecoder(ctx context.Context, c video.DecoderConfig) (video.Decoder, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, true, err
	}
	if c.Codec != media.H264 || c.Size == (image.Point{}) {
		return nil, true, video.ErrUnsupported
	}
	if err := loadAndroidMedia(); err != nil {
		return nil, true, err
	}
	codec := androidMedia.create(androidAVC)
	if codec == 0 {
		return nil, true, video.ErrUnsupported
	}
	format := androidMedia.newFormat()
	defer androidMedia.deleteFormat(format)
	androidMedia.setString(format, "mime", androidAVC)
	androidMedia.setInt(format, "width", int32(c.Size.X))
	androidMedia.setInt(format, "height", int32(c.Size.Y))
	androidMedia.setInt(format, "color-format", androidNV12)
	androidMedia.setInt(format, "low-latency", 1)
	androidMedia.setInt(format, "priority", 0)
	androidMedia.setInt(format, "vendor.qti-ext-dec-low-latency.enable", 1)
	androidMedia.setInt(format, "vdec-lowlatency", 1)
	if err := androidStatus("configure", androidMedia.configure(codec, format, 0, 0, 0)); err != nil {
		androidMedia.delete(codec)
		return nil, true, err
	}
	if err := androidStatus("start", androidMedia.start(codec)); err != nil {
		androidMedia.delete(codec)
		return nil, true, err
	}
	return &androidDecoder{cfg: c, codec: codec, pts: make(map[int64]int64)}, true, nil
}

func androidStatus(op string, status int32) error {
	if status == 0 {
		return nil
	}
	return fmt.Errorf("MediaCodec %s: %d", op, status)
}

type androidDecoder struct {
	cfg                      video.DecoderConfig
	codec                    uintptr
	config                   []byte
	pts                      map[int64]int64
	timestamp                int64
	leases                   atomic.Int32
	queued, flushed, drained bool
	layout                   androidOutputLayout
}

func (d *androidDecoder) Send(ctx context.Context, s media.Sample) error {
	if d.codec == 0 {
		return video.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.Validate(d.cfg.MaxSampleBytes); err != nil {
		return err
	}
	if s.Codec != d.cfg.Codec || s.TimeScale != d.cfg.TimeScale || s.PTS < 0 {
		return fmt.Errorf("MediaCodec: unexpected sample metadata")
	}
	if s.Discontinuity && (d.queued || d.flushed) {
		if err := androidStatus("flush", androidMedia.flush(d.codec)); err != nil {
			return err
		}
		clear(d.pts)
		d.queued, d.flushed, d.drained = false, false, false
		d.config = nil
	}
	if d.flushed {
		return video.ErrClosed
	}
	if s.Configuration {
		var err error
		d.config, err = h264hw.H264DecodeOrderAccessUnit(s.Data)
		return err
	}
	if d.leases.Load() >= int32(d.cfg.MaxPictures) {
		return video.ErrAgain
	}
	if s.Keyframe {
		var err error
		s.Data, err = h264hw.H264DecodeOrderAccessUnit(s.Data)
		if err != nil {
			return err
		}
	}
	index := androidMedia.input(d.codec, 0)
	if index == androidTryAgain {
		return video.ErrAgain
	}
	if index < 0 {
		return androidStatus("dequeue input", int32(index))
	}
	var capacity uintptr
	ptr := androidMedia.inputBuffer(d.codec, uintptr(index), &capacity)
	size := len(d.config) + len(s.Data)
	if ptr == nil || uintptr(size) > capacity || size > d.cfg.MaxSampleBytes {
		return fmt.Errorf("MediaCodec: access unit exceeds input buffer")
	}
	buf := unsafe.Slice(ptr, size)
	copy(buf, d.config)
	copy(buf[len(d.config):], s.Data)
	// MediaCodec reports its exact input timestamp in the output buffer info.
	us := s.PTS/int64(s.TimeScale)*1_000_000 + (s.PTS%int64(s.TimeScale))*1_000_000/int64(s.TimeScale)
	d.timestamp = max(us, d.timestamp+1)
	if err := androidStatus("queue input", androidMedia.queue(d.codec, uintptr(index), 0, uintptr(size), uint64(d.timestamp), 0)); err != nil {
		return err
	}
	d.pts[d.timestamp] = s.PTS
	d.queued = true
	d.config = nil
	return nil
}

type androidOutputLayout struct {
	format, stride, sliceHeight int
	crop                        image.Rectangle
	fullRange, bt601            bool
}

func (d *androidDecoder) outputLayout() error {
	f := androidMedia.outputFormat(d.codec)
	if f == 0 {
		return fmt.Errorf("MediaCodec: missing output format")
	}
	defer androidMedia.deleteFormat(f)
	get := func(key string, fallback int) int {
		var v int32
		if androidMedia.getInt(f, key, &v) {
			return int(v)
		}
		return fallback
	}
	w, h := get("width", d.cfg.Size.X), get("height", d.cfg.Size.Y)
	format := get("color-format", 0)
	if format != androidI420 && format != androidNV12 {
		return fmt.Errorf("%w: MediaCodec color format %#x", video.ErrUnsupported, format)
	}
	standard, rng := get("color-standard", 0), get("color-range", 0)
	bt601 := standard >= 2 && standard <= 5 || standard == 10
	// Extended Android standards encode the matrix and primaries separately.
	if standard >= 64 && standard < 64+7*7 {
		switch (standard - 64) / 7 {
		case 1:
			standard = 1 // BT.709 matrix
		case 3:
			bt601 = true
		}
	}
	crop := image.Rectangle{Min: image.Pt(get("crop-left", 0), get("crop-top", 0)), Max: image.Pt(get("crop-right", w-1)+1, get("crop-bottom", h-1)+1)}
	stride, slice := get("stride", w), get("slice-height", h)
	if crop.Empty() || !crop.In(image.Rect(0, 0, w, h)) || stride < w || slice < h || stride > 65536 || slice > 65536 || int64(crop.Dx())*int64(crop.Dy()) > int64(d.cfg.MaxPixels) {
		return fmt.Errorf("MediaCodec: invalid output layout")
	}
	d.layout = androidOutputLayout{format, stride, slice, crop, rng == 1, bt601 || standard != 1 && crop.Dy() <= 576}
	return nil
}

func (d *androidDecoder) Receive(ctx context.Context) (*video.Picture, error) {
	if d.codec == 0 {
		return nil, video.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if d.drained {
		return nil, io.EOF
	}
	if d.leases.Load() >= int32(d.cfg.MaxPictures) {
		return nil, video.ErrAgain
	}
	for {
		var info androidBufferInfo
		index := androidMedia.output(d.codec, &info, 0)
		switch index {
		case androidTryAgain:
			return nil, video.ErrAgain
		case androidFormatChanged:
			if err := d.outputLayout(); err != nil {
				return nil, err
			}
		case androidBuffersChanged:
		default:
			if index < 0 {
				return nil, androidStatus("dequeue output", int32(index))
			}
			if info.flags&androidEOS != 0 {
				d.drained = true
			}
			if info.size == 0 || info.flags&androidCodecConfig != 0 {
				if err := androidStatus("release output", androidMedia.release(d.codec, uintptr(index), false)); err != nil {
					return nil, err
				}
				if d.drained {
					return nil, io.EOF
				}
				continue
			}
			return d.picture(uintptr(index), info)
		}
	}
}

func (d *androidDecoder) picture(index uintptr, info androidBufferInfo) (*video.Picture, error) {
	defer androidMedia.release(d.codec, index, false)
	var capacity uintptr
	ptr := androidMedia.outputBuffer(d.codec, index, &capacity)
	if ptr == nil || info.offset < 0 || info.size < 0 || uint64(info.offset)+uint64(info.size) > uint64(capacity) {
		return nil, fmt.Errorf("MediaCodec: invalid output buffer")
	}
	l := d.layout
	if l.format == 0 {
		return nil, fmt.Errorf("MediaCodec: missing output layout")
	}
	raw := unsafe.Slice(ptr, int(info.offset)+int(info.size))[int(info.offset):]
	ySize := l.stride * l.sliceHeight
	if ySize >= len(raw) {
		return nil, fmt.Errorf("MediaCodec: short luma plane")
	}
	u, v, pitch := raw[ySize:], []byte(nil), l.stride
	if l.format == androidI420 {
		pitch = (pitch + 1) / 2
		chromaSize := pitch * ((l.sliceHeight + 1) / 2)
		if chromaSize >= len(u) {
			return nil, fmt.Errorf("MediaCodec: short chroma plane")
		}
		u, v = u[:chromaSize], u[chromaSize:]
	}
	pixels, err := h264hw.YUV420BGRA(raw[:ySize], u, v, l.stride, pitch, l.crop, l.fullRange, l.bt601)
	if err != nil {
		return nil, err
	}
	pts, ok := d.pts[info.pts]
	if !ok {
		return nil, fmt.Errorf("MediaCodec: unknown output timestamp %d", info.pts)
	}
	delete(d.pts, info.pts)
	d.leases.Add(1)
	return video.NewPixels(pixels, pts, d.cfg.TimeScale, func() { d.leases.Add(-1) })
}

func (d *androidDecoder) Flush(ctx context.Context) error {
	if d.codec == 0 {
		return video.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if d.flushed {
		return nil
	}
	i := androidMedia.input(d.codec, 0)
	if i == androidTryAgain {
		return video.ErrAgain
	}
	if i < 0 {
		return androidStatus("dequeue input", int32(i))
	}
	if err := androidStatus("queue EOS", androidMedia.queue(d.codec, uintptr(i), 0, 0, 0, androidEOS)); err != nil {
		return err
	}
	d.flushed = true
	return nil
}

func (d *androidDecoder) Close() error {
	if d.codec == 0 {
		return nil
	}
	codec := d.codec
	d.codec = 0
	androidMedia.stop(codec)
	return androidStatus("delete", androidMedia.delete(codec))
}
