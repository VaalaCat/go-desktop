//go:build linux && (amd64 || arm64)

package vaapi

import (
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"math"
	"sync"
	"time"
	"unsafe"

	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/ebitengine/purego"
)

// This optional decoder uses the GStreamer VA plugin, rather than
// duplicating its H.264 SPS/PPS/DPB and stateless libva picture submission.
const vaPipeline = "appsrc name=source is-live=true do-timestamp=true format=time block=false caps=video/x-h264,stream-format=byte-stream,alignment=au ! h264parse ! vah264dec ! video/x-raw(memory:VAMemory),format=NV12 ! appsink name=output sync=false max-buffers=2 drop=false enable-last-sample=false"
const (
	gstStateNull    = 1
	gstStatePlaying = 4
	gstMessageError = 1 << 1
	gstFlowOK       = 0
	maxDecodePacket = 16 << 20
	maxNativeLeases = 8
)

type gstAPI struct {
	init             func(uintptr, uintptr, *uintptr) int32
	parse            func(string, *uintptr) uintptr
	getElement       func(uintptr, string) uintptr
	state            func(uintptr, int32) int32
	unref            func(uintptr)
	bus              func(uintptr) uintptr
	pop              func(uintptr, uint32) uintptr
	parseError       func(uintptr, *uintptr, *uintptr)
	messageUnref     func(uintptr)
	errorFree        func(uintptr)
	free             func(uintptr)
	alloc            func(uintptr, uintptr, uintptr) uintptr
	fill             func(uintptr, uintptr, *byte, uintptr) uintptr
	bufferUnref      func(uintptr)
	push             func(uintptr, uintptr) int32
	pull             func(uintptr, uint64) uintptr
	eos              func(uintptr) int32
	sampleUnref      func(uintptr)
	sampleBuffer     func(uintptr) uintptr
	sampleCaps       func(uintptr) uintptr
	capsFeatures     func(uintptr, uint32) uintptr
	featuresContains func(uintptr, string) int32
	capsStruct       func(uintptr, uint32) uintptr
	getInt           func(uintptr, string, *int32) int32
	getString        func(uintptr, string) string
	bufferSurface    func(uintptr) uint32
	bufferDisplay    func(uintptr) uintptr
	displayNative    func(uintptr) uintptr
	getMeta          func(uintptr, uintptr) uintptr
	cropType         func() uintptr
}

var gstLib struct {
	once sync.Once
	api  gstAPI
	err  error
}

func loadGst() (*gstAPI, error) {
	gstLib.once.Do(func() { gstLib.err = bindGst(&gstLib.api) })
	return &gstLib.api, gstLib.err
}

func bindGst(a *gstAPI) (err error) {
	var libs []uintptr
	defer func() {
		if err != nil {
			for _, h := range libs {
				_ = purego.Dlclose(h)
			}
		}
	}()
	bind := func(name string, bindings map[string]any) error {
		lib, e := purego.Dlopen(name, purego.RTLD_NOW|purego.RTLD_LOCAL)
		if e != nil {
			return e
		}
		libs = append(libs, lib)
		for name, fn := range bindings {
			p, e := purego.Dlsym(lib, name)
			if e != nil {
				return e
			}
			purego.RegisterFunc(fn, p)
		}
		return nil
	}
	if err = bind("libglib-2.0.so.0", map[string]any{"g_error_free": &a.errorFree, "g_free": &a.free}); err != nil {
		return err
	}
	if err = bind("libgstreamer-1.0.so.0", map[string]any{
		"gst_init_check": &a.init, "gst_parse_launch": &a.parse, "gst_bin_get_by_name": &a.getElement, "gst_element_set_state": &a.state, "gst_object_unref": &a.unref,
		"gst_element_get_bus": &a.bus, "gst_bus_pop_filtered": &a.pop, "gst_message_parse_error": &a.parseError, "gst_message_unref": &a.messageUnref,
		"gst_buffer_new_allocate": &a.alloc, "gst_buffer_fill": &a.fill, "gst_buffer_unref": &a.bufferUnref,
		"gst_sample_unref": &a.sampleUnref, "gst_sample_get_buffer": &a.sampleBuffer, "gst_sample_get_caps": &a.sampleCaps,
		"gst_caps_get_features": &a.capsFeatures, "gst_caps_features_contains": &a.featuresContains, "gst_caps_get_structure": &a.capsStruct,
		"gst_structure_get_int": &a.getInt, "gst_structure_get_string": &a.getString, "gst_buffer_get_meta": &a.getMeta,
	}); err != nil {
		return err
	}
	if err = bind("libgstapp-1.0.so.0", map[string]any{"gst_app_src_push_buffer": &a.push, "gst_app_sink_try_pull_sample": &a.pull, "gst_app_sink_is_eos": &a.eos}); err != nil {
		return err
	}
	if err = bind("libgstva-1.0.so.0", map[string]any{"gst_va_buffer_get_surface": &a.bufferSurface, "gst_va_buffer_peek_display": &a.bufferDisplay, "gst_va_display_get_va_dpy": &a.displayNative}); err != nil {
		return err
	}
	if err = bind("libgstvideo-1.0.so.0", map[string]any{"gst_video_crop_meta_api_get_type": &a.cropType}); err != nil {
		return err
	}
	var gerr uintptr
	if a.init(0, 0, &gerr) == 0 {
		return a.gError("gst_init_check", gerr)
	}
	return nil
}

type gError struct {
	domain  uint32
	code    int32
	message uintptr
}

func (a *gstAPI) gError(op string, p uintptr) error {
	if p == 0 {
		return fmt.Errorf("vaapi: %s failed", op)
	}
	defer a.errorFree(p)
	g := (*gError)(unsafe.Pointer(p))
	// GError owns a NUL-terminated string until g_error_free.
	b := make([]byte, 0, 128)
	for i := uintptr(0); g.message != 0 && i < 4096; i++ {
		c := *(*byte)(unsafe.Pointer(g.message + i))
		if c == 0 {
			break
		}
		b = append(b, c)
	}
	return fmt.Errorf("vaapi: %s: %s (code %d)", op, string(b), g.code)
}

// GStreamerSurfaceDecoderFactory opens the legacy explicit hardware VA H264 decoder and
// demands NV12 VAMemory; no decodebin/software/raw-video fallback is allowed.
// Requires GStreamer VA plugin >=1.22 and a usable hardware driver. One
// low-delay complete Annex-B access unit per DecodeSurface call is required.
func GStreamerSurfaceDecoderFactory(ctx context.Context, size image.Point) (h264.SurfaceDecoder, error) {
	if err := (frame.SurfaceDesc{Kind: frame.SurfaceDMABuf, Format: frame.SurfaceNV12, Size: size}).Validate(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	a, err := loadGst()
	if err != nil {
		return nil, fmt.Errorf("%w: GStreamer VA runtime: %v", frame.ErrSurfaceUnavailable, err)
	}
	if _, err = loadExporter(); err != nil {
		return nil, fmt.Errorf("%w: %v", frame.ErrSurfaceUnavailable, err)
	}
	var ge uintptr
	p := a.parse(vaPipeline, &ge)
	if ge != 0 || p == 0 {
		if p != 0 {
			a.unref(p)
		}
		return nil, fmt.Errorf("%w: %v", frame.ErrSurfaceUnavailable, a.gError("parse hardware VA pipeline", ge))
	}
	d := &decoder{api: a, pipeline: p, size: size, export: ExportNV12}
	d.source = a.getElement(p, "source")
	d.sink = a.getElement(p, "output")
	d.bus = a.bus(p)
	if d.source == 0 || d.sink == 0 || d.bus == 0 || a.state(p, gstStatePlaying) == 0 {
		err = d.pipelineError()
		_ = d.Close()
		if err == nil {
			err = errors.New("hardware VA pipeline setup failed")
		}
		return nil, fmt.Errorf("%w: %v", frame.ErrSurfaceUnavailable, err)
	}
	return d, nil
}

type decoder struct {
	export                      func(context.Context, Handle, image.Point, string, func()) (*frame.Surface, error)
	mu                          sync.Mutex
	api                         *gstAPI
	pipeline, source, sink, bus uintptr
	size                        image.Point
	sequence                    uint64
	active                      int
	closed, failed              bool
}

// GstVideoCropMeta prefix; reject non-origin crop because DMA-BUF handle
// does not encode a visible subrectangle.
type cropMeta struct {
	flags               uint32
	_pad                uint32
	info                uintptr
	x, y, width, height uint32
}

func (d *decoder) pipelineError() error {
	if d.bus == 0 {
		return nil
	}
	msg := d.api.pop(d.bus, gstMessageError)
	if msg == 0 {
		return nil
	}
	defer d.api.messageUnref(msg)
	var ge, debug uintptr
	d.api.parseError(msg, &ge, &debug)
	if debug != 0 {
		defer d.api.free(debug)
	}
	return d.api.gError("VA pipeline", ge)
}

func (d *decoder) DecodeSurface(ctx context.Context, annexb []byte) (frame.SurfaceFrame, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out frame.SurfaceFrame
	if d.closed || d.failed {
		return out, io.ErrClosedPipe
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	if d.active >= maxNativeLeases {
		return out, fmt.Errorf("%w: VA decoder leases exhausted; release rendered frames", frame.ErrSurfaceUnavailable)
	}
	if len(annexb) == 0 || len(annexb) > maxDecodePacket {
		return out, errors.New("vaapi: invalid H264 access unit size")
	}
	a := d.api
	buf := a.alloc(0, uintptr(len(annexb)), 0)
	if buf == 0 {
		return out, errors.New("vaapi: compressed buffer allocation failed")
	}
	if a.fill(buf, 0, &annexb[0], uintptr(len(annexb))) != uintptr(len(annexb)) {
		a.bufferUnref(buf)
		return out, errors.New("vaapi: compressed buffer write failed")
	}
	// GstAppSrc takes ownership regardless of returned flow status.
	if flow := a.push(d.source, buf); flow != gstFlowOK {
		d.failed = true
		return out, fmt.Errorf("vaapi: compressed input flow %d", flow)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var sample uintptr
	for sample == 0 {
		if err := waitCtx.Err(); err != nil {
			d.failed = true
			return out, fmt.Errorf("vaapi: waiting for low-delay VA frame: %w", err)
		}
		if err := d.pipelineError(); err != nil {
			d.failed = true
			return out, err
		}
		sample = a.pull(d.sink, uint64(25*time.Millisecond))
	}
	s, err := d.exportSample(waitCtx, sample)
	if err != nil {
		a.sampleUnref(sample)
		d.failed = true
		return out, err
	}
	d.active++
	d.sequence++
	return frame.SurfaceFrame{Surface: s, Sequence: d.sequence, Time: time.Now()}, nil
}

func (d *decoder) exportSample(ctx context.Context, sample uintptr) (*frame.Surface, error) {
	a := d.api
	caps := a.sampleCaps(sample)
	buffer := a.sampleBuffer(sample)
	if caps == 0 || buffer == 0 {
		return nil, errors.New("vaapi: missing native output sample")
	}
	features, st := a.capsFeatures(caps, 0), a.capsStruct(caps, 0)
	var w, h int32
	if features == 0 || st == 0 || a.featuresContains(features, "memory:VAMemory") == 0 || a.getString(st, "format") != "NV12" || a.getInt(st, "width", &w) == 0 || a.getInt(st, "height", &h) == 0 || image.Pt(int(w), int(h)) != d.size {
		return nil, fmt.Errorf("%w: incompatible negotiated VA output", frame.ErrSurfaceUnavailable)
	}
	if meta := a.getMeta(buffer, a.cropType()); meta != 0 {
		c := (*cropMeta)(unsafe.Pointer(meta))
		if c.x != 0 || c.y != 0 || c.width != uint32(w) || c.height != uint32(h) {
			return nil, errors.New("vaapi: non-origin or incompatible decoder crop")
		}
	}
	id, display := a.bufferSurface(buffer), a.bufferDisplay(buffer)
	if id == math.MaxUint32 || display == 0 {
		return nil, fmt.Errorf("%w: sample does not own a native VA surface", frame.ErrSurfaceUnavailable)
	}
	native := a.displayNative(display)
	// The sample reference keeps GstMemory/allocator and native VA surface
	// alive until all consumers close their leases.
	return d.export(ctx, Handle{Display: native, ID: id}, d.size, "", func() {
		a.sampleUnref(sample)
		d.mu.Lock()
		defer d.mu.Unlock()
		d.active--
		if d.closed && d.active == 0 {
			d.shutdown()
		}
	})
}

func (d *decoder) shutdown() {
	if d.pipeline != 0 {
		d.api.state(d.pipeline, gstStateNull)
	}
	for _, p := range []uintptr{d.source, d.sink, d.bus, d.pipeline} {
		if p != 0 {
			d.api.unref(p)
		}
	}
	d.source, d.sink, d.bus, d.pipeline = 0, 0, 0, 0
}

func (d *decoder) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil
	}
	d.closed = true
	// Keep decoder pool/context alive until renderer's final DMA-BUF lease.
	if d.active == 0 {
		d.shutdown()
	}
	return nil
}
