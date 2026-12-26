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
	"sync/atomic"
	"time"

	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

// EncoderOptions configures a low-delay H264 encoder using native DMA-BUF
// memory, hardware VA video processing and the VA encoder. It never maps an
// image in Go. Driver/plugin-internal transfers are implementation-dependent.
type EncoderOptions struct {
	FPS                       float64
	Bitrate, KeyframeInterval int
	RenderNode                string // optional explicit device when source has no device identity
}

type gstEncoderAPI struct {
	newBuffer    func() uintptr
	allocator    func() uintptr
	dmaAlloc     func(uintptr, int32, uintptr) uintptr
	appendMemory func(uintptr, uintptr)
	weakRef      func(uintptr, uintptr, uintptr)
	videoFormat  func(string) int32
	addMeta      func(uintptr, uint32, int32, uint32, uint32, uint32, *uintptr, *int32) uintptr
	size         func(uintptr) uintptr
	extract      func(uintptr, uintptr, *byte, uintptr) uintptr
}

var encLib struct {
	once sync.Once
	api  gstEncoderAPI
	err  error
}

func loadGstEncoder() (*gstEncoderAPI, error) {
	encLib.once.Do(func() {
		a := &encLib.api
		encLib.err = bindGstEncoder(a)
	})
	return &encLib.api, encLib.err
}
func bindGstEncoder(a *gstEncoderAPI) (err error) {
	var libs []uintptr
	defer func() {
		if err != nil {
			for _, p := range libs {
				_ = purego.Dlclose(p)
			}
		}
	}()
	bind := func(name string, symbols map[string]any) error {
		p, e := purego.Dlopen(name, purego.RTLD_NOW|purego.RTLD_LOCAL)
		if e != nil {
			return e
		}
		libs = append(libs, p)
		for name, target := range symbols {
			fn, e := purego.Dlsym(p, name)
			if e != nil {
				return e
			}
			purego.RegisterFunc(target, fn)
		}
		return nil
	}
	if err = bind("libgstreamer-1.0.so.0", map[string]any{
		"gst_buffer_new": &a.newBuffer, "gst_buffer_append_memory": &a.appendMemory,
		"gst_mini_object_weak_ref": &a.weakRef, "gst_buffer_get_size": &a.size, "gst_buffer_extract": &a.extract,
	}); err != nil {
		return err
	}
	if err = bind("libgstallocators-1.0.so.0", map[string]any{
		"gst_dmabuf_allocator_new": &a.allocator, "gst_dmabuf_allocator_alloc": &a.dmaAlloc,
	}); err != nil {
		return err
	}
	return bind("libgstvideo-1.0.so.0", map[string]any{
		"gst_video_format_from_string": &a.videoFormat, "gst_buffer_add_video_meta_full": &a.addMeta,
	})
}

type dmaObject struct {
	fd   int
	size uintptr
}
type dmaLayout struct {
	drm, format string
	modifier    uint64
	objects     []dmaObject
	offsets     [4]uintptr
	strides     [4]int32
	planes      uint32
	objectIndex [4]int
	planeOffset [4]uintptr
}

// GStreamer video-meta offsets are in the logical concatenation of all
// GstMemory objects, not relative to an individual DMA-BUF.
func layout(d frame.SurfaceDesc, h frame.DMABufHandle) (dmaLayout, error) {
	var out dmaLayout
	if err := d.Validate(); err != nil {
		return out, err
	}
	if d.Kind != frame.SurfaceDMABuf || h.YInverted || h.Modifier == 0x00ffffffffffffff || h.Modifier == math.MaxUint64 {
		return out, fmt.Errorf("%w: unsupported DMA-BUF orientation/modifier", frame.ErrSurfaceUnavailable)
	}
	switch {
	case d.Format == frame.SurfaceBGRA && h.FourCC == drmARGB8888:
		out.drm, out.format, out.planes = "AR24", "BGRA", 1
	case d.Format == frame.SurfaceBGRA && h.FourCC == drmXRGB8888:
		out.drm, out.format, out.planes = "XR24", "BGRx", 1
	case d.Format == frame.SurfaceNV12 && h.FourCC == drmNV12:
		out.drm, out.format, out.planes = "NV12", "NV12", 2
	default:
		return out, fmt.Errorf("%w: unsupported DMA-BUF format", frame.ErrSurfaceUnavailable)
	}
	if len(h.Planes) != int(out.planes) {
		return out, errors.New("vaapi: incompatible plane count")
	}
	out.modifier = h.Modifier
	for i, p := range h.Planes {
		if p.FD < 0 || p.Stride == 0 || p.Stride > math.MaxInt32 {
			return out, errors.New("vaapi: invalid DMA-BUF plane")
		}
		base := uintptr(0)
		var obj dmaObject
		for j, o := range out.objects {
			if o.fd == p.FD {
				out.objectIndex[i] = j
				obj = o
				break
			}
			base += o.size
		}
		if obj.size == 0 {
			var st unix.Stat_t
			if err := unix.Fstat(p.FD, &st); err != nil {
				return out, err
			}
			if st.Size <= 0 || st.Size > math.MaxUint32 {
				return out, errors.New("vaapi: missing or excessive DMA-BUF size")
			}
			obj = dmaObject{p.FD, uintptr(st.Size)}
			out.objectIndex[i] = len(out.objects)
			out.objects = append(out.objects, obj)
		}
		if uintptr(p.Offset) >= obj.size {
			return out, errors.New("vaapi: DMA-BUF offset outside object")
		}
		if h.Modifier == 0 {
			rows, rowBytes := uint64(d.Size.Y), uint64(d.Size.X)
			if out.planes == 1 {
				rowBytes *= 4
			} else if i == 1 {
				rows = (rows + 1) / 2
				rowBytes = (rowBytes + 1) / 2 * 2
			}
			if uint64(p.Stride) < rowBytes || uint64(p.Offset)+uint64(p.Stride)*(rows-1)+rowBytes > uint64(obj.size) {
				return out, errors.New("vaapi: DMA-BUF plane outside object")
			}
		}
		out.offsets[i] = base + uintptr(p.Offset)
		out.planeOffset[i] = uintptr(p.Offset)
		out.strides[i] = int32(p.Stride)
	}
	return out, nil
}
func (l dmaLayout) caps(size image.Point, fps int) string {
	drm := l.drm
	if l.modifier != 0 {
		drm += fmt.Sprintf(":0x%016x", l.modifier)
	}
	return fmt.Sprintf("video/x-raw(memory:DMABuf),format=DMA_DRM,drm-format=(string)%s,width=%d,height=%d,framerate=%d/1000", drm, size.X, size.Y, fps)
}
func (l dmaLayout) signature() string { return fmt.Sprintf("%s:%x", l.drm, l.modifier) }

// Each GstMemory owns a duplicated descriptor and retains the producer's
// original lease until the last native reference to that memory dies.
// Weak-notify can happen on an arbitrary GStreamer thread; release the
// producer on a Go goroutine to avoid reentrant native pipeline teardown.
var nativeLease struct {
	next     atomic.Uint64
	once     sync.Once
	callback uintptr
	items    sync.Map
}

func memoryLease(a *gstEncoderAPI, mem uintptr, release func()) {
	nativeLease.once.Do(func() {
		nativeLease.callback = purego.NewCallback(func(token, _ uintptr) {
			if fn, ok := nativeLease.items.LoadAndDelete(token); ok {
				go fn.(func())()
			}
		})
	})
	token := uintptr(nativeLease.next.Add(1))
	nativeLease.items.Store(token, release)
	a.weakRef(mem, nativeLease.callback, token)
}
func makeNativeBuffer(a *gstAPI, e *gstEncoderAPI, allocator uintptr, l dmaLayout, d frame.SurfaceDesc, source *frame.Surface, done func(), prepare ...func(uintptr, [4]uintptr, [4]uintptr) error) (uintptr, error) {
	b := e.newBuffer()
	if b == 0 {
		done()
		return 0, errors.New("vaapi: allocate native input buffer")
	}
	var refs atomic.Int32
	refs.Store(1)
	release := func() {
		if refs.Add(-1) == 0 {
			done()
		}
	}
	defer release()
	fail := func(err error) (uintptr, error) { a.bufferUnref(b); return 0, err }
	var objects, fdObjects [4]uintptr
	for index, o := range l.objects {
		fd, err := unix.FcntlInt(uintptr(o.fd), unix.F_DUPFD_CLOEXEC, 0)
		if err != nil {
			return fail(err)
		}
		mem := e.dmaAlloc(allocator, int32(fd), o.size)
		if mem == 0 {
			_ = unix.Close(fd)
			return fail(errors.New("vaapi: wrap DMA-BUF FD"))
		}
		lease, err := source.Retain()
		if err != nil {
			// append transfers ownership, buffer cleanup frees the descriptor
			e.appendMemory(b, mem)
			return fail(err)
		}
		refs.Add(1)
		memoryLease(e, mem, func() { _ = lease.Close(); release() })
		e.appendMemory(b, mem)
		objects[index], fdObjects[index] = mem, uintptr(fd)
	}
	format := e.videoFormat(l.format)
	if format == 0 || e.addMeta(b, 0, format, uint32(d.Size.X), uint32(d.Size.Y), l.planes, &l.offsets[0], &l.strides[0]) == 0 {
		return fail(errors.New("vaapi: attach native video layout"))
	}
	if len(prepare) > 0 {
		if err := prepare[0](b, objects, fdObjects); err != nil {
			return fail(err)
		}
	}
	return b, nil
}

type surfaceEncoder struct {
	mu                                     sync.Mutex
	api                                    *gstAPI
	enc                                    *gstEncoderAPI
	importer                               *nativeImportAPI
	display, vpp, encoder                  uintptr
	node                                   string
	o                                      EncoderOptions
	size                                   image.Point
	sourceSize                             image.Point
	region                                 image.Rectangle
	crop                                   *gstCropAPI
	pipeline, source, sink, bus, allocator uintptr
	signature                              string
	active                                 atomic.Int32
	started, closed, failed                bool
}

// GStreamerSurfaceEncoderFactory is the explicitly selected legacy VA plugin path.
// Requires GStreamer >= 1.24 VA plugin, h264parse, and hardware support.
// The first input selects the concrete DRM modifier. Reset discards the
// entire old pipeline so the next output cannot depend on prior pictures.
func GStreamerSurfaceEncoderFactory(o EncoderOptions) h264.SurfaceEncoderFactory {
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
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := (frame.SurfaceDesc{Kind: frame.SurfaceDMABuf, Format: frame.SurfaceNV12, Size: size}).Validate(); err != nil {
			return nil, err
		}
		if size.X%2 != 0 || size.Y%2 != 0 || o.FPS < 1 || o.FPS > 120 || math.IsNaN(o.FPS) || o.Bitrate < 1000 || o.Bitrate > 100_000_000 || o.KeyframeInterval < 1 || o.KeyframeInterval > 10000 {
			return nil, errors.New("vaapi: invalid encoding settings")
		}
		a, err := loadGst()
		if err != nil {
			return nil, fmt.Errorf("%w: %v", frame.ErrSurfaceUnavailable, err)
		}
		e, err := loadGstEncoder()
		if err != nil {
			return nil, fmt.Errorf("%w: %v", frame.ErrSurfaceUnavailable, err)
		}
		importer, err := loadNativeImport()
		if err != nil {
			return nil, fmt.Errorf("%w: VA native import API: %v", frame.ErrSurfaceUnavailable, err)
		}
		// Actual hardware plugin/format verification occurs on first surface.
		return &surfaceEncoder{api: a, enc: e, importer: importer, o: o, size: size}, nil
	}
}

// GStreamerSurfaceRegionEncoderFactory imports the full DMA-BUF as before but
// attaches public GstVideoCropMeta and forces the hardware VA postprocessor
// to process the crop into ROI-sized VAMemory. No CPU map in Go.
func GStreamerSurfaceRegionEncoderFactory(o EncoderOptions) h264.SurfaceRegionEncoderFactory {
	return func(ctx context.Context, source image.Point, roi image.Rectangle) (h264.SurfaceEncoder, error) {
		if err := h264.ValidateRegionGeometry(source, roi); err != nil {
			return nil, err
		}
		crop, err := loadGstCrop()
		if err != nil {
			return nil, fmt.Errorf("%w: VA crop meta: %v", frame.ErrSurfaceUnavailable, err)
		}
		enc, err := GStreamerSurfaceEncoderFactory(o)(ctx, roi.Size())
		if err != nil {
			return nil, err
		}
		e := enc.(*surfaceEncoder)
		e.sourceSize, e.region, e.crop = source, roi, crop
		return e, nil
	}
}
func (e *surfaceEncoder) inputSize() image.Point {
	if !e.region.Empty() {
		return e.sourceSize
	}
	return e.size
}
func (e *surfaceEncoder) open(l dmaLayout, node string) error {
	a := e.api
	vpp, err := e.chooseFactory(node, "postproc")
	if err != nil {
		return err
	}
	encoder, err := e.chooseFactory(node, "h264enc", "h264lpenc")
	if err != nil {
		return err
	}
	vppArgs, outputCaps := "", "video/x-raw(memory:VAMemory),format=NV12"
	if !e.region.Empty() {
		vppArgs = " disable-passthrough=true"
		outputCaps += fmt.Sprintf(",width=%d,height=%d", e.size.X, e.size.Y)
	}
	pipeline := fmt.Sprintf("appsrc name=source is-live=true do-timestamp=true format=time block=false caps=%q ! %s name=vpp%s ! %s ! %s name=encoder bitrate=%d key-int-max=%d b-frames=0 ref-frames=1 cabac=false ! h264parse config-interval=-1 ! video/x-h264,stream-format=byte-stream,alignment=au,profile=(string)constrained-baseline ! appsink name=output sync=false max-buffers=1 drop=false enable-last-sample=false",
		l.caps(e.inputSize(), int(math.Round(e.o.FPS*1000))), vpp, vppArgs, outputCaps, encoder, e.o.Bitrate/1000, e.o.KeyframeInterval)
	var ge uintptr
	p := a.parse(pipeline, &ge)
	if p == 0 || ge != 0 {
		if p != 0 {
			a.unref(p)
		}
		return fmt.Errorf("%w: %v", frame.ErrSurfaceUnavailable, a.gError("parse VA encode pipeline", ge))
	}
	e.pipeline = p
	e.source = a.getElement(p, "source")
	e.sink = a.getElement(p, "output")
	e.bus = a.bus(p)
	e.allocator = e.enc.allocator()
	e.vpp = a.getElement(p, "vpp")
	e.encoder = a.getElement(p, "encoder")
	if e.vpp == 0 || e.encoder == 0 {
		e.shutdown()
		return errors.New("vaapi: missing VA elements")
	}
	if err := e.installNativeDisplay(node); err != nil {
		e.shutdown()
		return err
	}
	if e.source == 0 || e.sink == 0 || e.bus == 0 || e.allocator == 0 || a.state(p, gstStatePlaying) == 0 {
		err := e.pipelineError()
		e.shutdown()
		if err == nil {
			err = errors.New("VA encoder pipeline setup failed")
		}
		return fmt.Errorf("%w: %v", frame.ErrSurfaceUnavailable, err)
	}
	e.signature = l.signature()
	e.node = node
	return nil
}
func (e *surfaceEncoder) pipelineError() error {
	d := decoder{api: e.api, bus: e.bus}
	return d.pipelineError()
}
func (e *surfaceEncoder) shutdown() {
	a := e.api
	if e.pipeline != 0 {
		a.state(e.pipeline, gstStateNull)
	}
	for _, p := range []uintptr{e.source, e.sink, e.bus, e.allocator, e.vpp, e.encoder, e.pipeline, e.display} {
		if p != 0 {
			a.unref(p)
		}
	}
	e.pipeline, e.source, e.sink, e.bus, e.allocator, e.vpp, e.encoder, e.display = 0, 0, 0, 0, 0, 0, 0, 0
}
func (e *surfaceEncoder) EncodeSurface(ctx context.Context, f frame.SurfaceFrame, reset bool) (out []byte, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed || e.failed {
		return nil, io.ErrClosedPipe
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	// A fatal post-submission error poisons the encoder. Stop native input
	// and never reuse an output which might correspond to an old access unit.
	lease, err := f.Surface.Retain()
	if err != nil {
		return nil, err
	}
	defer lease.Close()
	submitted := false
	defer func() {
		if err != nil && submitted {
			e.failed = true
			e.shutdown()
		}
	}()
	err = lease.Use(ctx, func(d frame.SurfaceDesc, native any) error {
		h, ok := native.(frame.DMABufHandle)
		if !ok || d.Size != e.inputSize() {
			return fmt.Errorf("%w: unexpected input surface", frame.ErrSurfaceUnavailable)
		}
		l, er := layout(d, h)
		if er != nil {
			return er
		}
		if e.pipeline != 0 && reset {
			e.shutdown()
			e.started = false
		}
		node, er := chooseRenderNode(e.o.RenderNode, d.Device)
		if er != nil {
			return er
		}
		if e.pipeline == 0 {
			if er = e.open(l, node); er != nil {
				return er
			}
		}
		if e.signature != l.signature() || e.node != node {
			return fmt.Errorf("%w: input DRM format changed without reset", frame.ErrSurfaceUnavailable)
		}
		if e.active.Load() >= maxNativeLeases {
			return fmt.Errorf("%w: retained VA input budget exhausted", frame.ErrSurfaceUnavailable)
		}
		prepare, cleanup, er := e.preimport(l)
		if er != nil {
			return er
		}
		defer cleanup()
		e.active.Add(1)
		b, er := makeNativeBuffer(e.api, e.enc, e.allocator, l, d, lease, func() { e.active.Add(-1) }, prepare)
		if er != nil {
			return er
		}
		a := e.api
		if e.crop != nil {
			if er = e.crop.addRegion(b, e.region); er != nil {
				a.bufferUnref(b)
				return er
			}
		}
		submitted = true
		if flow := a.push(e.source, b); flow != gstFlowOK {
			return fmt.Errorf("vaapi: DMA-BUF input flow %d", flow)
		}
		wait, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		var sample uintptr
		for sample == 0 {
			if er = wait.Err(); er != nil {
				return er
			}
			if er = e.pipelineError(); er != nil {
				return er
			}
			sample = a.pull(e.sink, uint64(25*time.Millisecond))
		}
		defer a.sampleUnref(sample)
		buf, caps := a.sampleBuffer(sample), a.sampleCaps(sample)
		if buf == 0 || caps == 0 {
			return errors.New("vaapi: missing encoded sample")
		}
		st := a.capsStruct(caps, 0)
		if st == 0 || a.getString(st, "stream-format") != "byte-stream" || a.getString(st, "alignment") != "au" {
			return errors.New("vaapi: unexpected H264 output caps")
		}
		if !e.region.Empty() {
			var w, h int32
			if a.getInt(st, "width", &w) == 0 || a.getInt(st, "height", &h) == 0 || image.Pt(int(w), int(h)) != e.size {
				return fmt.Errorf("%w: VA crop output caps mismatch", frame.ErrSurfaceUnavailable)
			}
		}
		n := e.enc.size(buf)
		if n == 0 || n > maxDecodePacket {
			return errors.New("vaapi: invalid compressed output size")
		}
		out = make([]byte, int(n))
		if e.enc.extract(buf, 0, &out[0], n) != n {
			return errors.New("vaapi: compressed extraction failed")
		}
		if !e.started || reset {
			if er = h264.ValidateStart(out); er != nil {
				return er
			}
		}
		e.started = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
func (e *surfaceEncoder) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil
	}
	e.closed = true
	e.shutdown()
	return nil
}
