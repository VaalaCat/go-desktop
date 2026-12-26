//go:build linux && (amd64 || arm64)

package vaapi

import (
	"errors"
	"fmt"
	"image"
	"path/filepath"
	"strings"
	"sync"
	"unsafe"

	"github.com/VaalaCat/go-desktop/frame"
	"github.com/ebitengine/purego"
)

// Public GStreamer >=1.24 VA DMA-BUF import ABI. Pre-import into the same
// GstVaDisplay which is supplied to the VA postprocessor/encoder. This rejects
// failed native imports before a plugin could try a system-memory upload.
type nativeImportAPI struct {
	factoryMake  func(string, string) uintptr
	display      func(string) uintptr
	initialize   func(uintptr) int32
	newContext   func(string, int32) uintptr
	setDisplay   func(uintptr, uintptr)
	setContext   func(uintptr, uintptr)
	getContext   func(uintptr, string) uintptr
	getDisplay   func(uintptr, string, string, *uintptr) int32
	contextUnref func(uintptr)
	caps         func(string) uintptr
	capsUnref    func(uintptr)
	info         func(uintptr) uintptr
	freeInfo     func(uintptr)
	setup        func(uintptr, uintptr, *uintptr, *uintptr, *uintptr, uint32) int32
	valueInit    func(*gstValue, uintptr) uintptr
	valueUnset   func(*gstValue)
	property     func(uintptr, string, *gstValue)
	valueString  func(*gstValue) string
}

var importLib struct {
	once sync.Once
	api  nativeImportAPI
	err  error
}

func loadNativeImport() (*nativeImportAPI, error) {
	importLib.once.Do(func() { a := &importLib.api; importLib.err = bindNativeImport(a) })
	return &importLib.api, importLib.err
}
func bindNativeImport(a *nativeImportAPI) (err error) {
	var handles []uintptr
	defer func() {
		if err != nil {
			for _, h := range handles {
				_ = purego.Dlclose(h)
			}
		}
	}()
	bind := func(lib string, syms map[string]any) error {
		h, e := purego.Dlopen(lib, purego.RTLD_LOCAL|purego.RTLD_NOW)
		if e != nil {
			return e
		}
		handles = append(handles, h)
		for name, v := range syms {
			p, e := purego.Dlsym(h, name)
			if e != nil {
				return e
			}
			purego.RegisterFunc(v, p)
		}
		return nil
	}
	if err = bind("libgstreamer-1.0.so.0", map[string]any{
		"gst_element_factory_make": &a.factoryMake, "gst_context_new": &a.newContext, "gst_context_unref": &a.contextUnref,
		"gst_element_set_context": &a.setContext, "gst_element_get_context": &a.getContext,
		"gst_caps_from_string": &a.caps, "gst_caps_unref": &a.capsUnref,
	}); err != nil {
		return err
	}
	if err = bind("libgstvideo-1.0.so.0", map[string]any{
		"gst_video_info_dma_drm_new_from_caps": &a.info, "gst_video_info_dma_drm_free": &a.freeInfo,
	}); err != nil {
		return err
	}
	if err = bind("libgobject-2.0.so.0", map[string]any{"g_value_init": &a.valueInit, "g_value_unset": &a.valueUnset, "g_object_get_property": &a.property, "g_value_get_string": &a.valueString}); err != nil {
		return err
	}
	return bind("libgstva-1.0.so.0", map[string]any{
		"gst_va_display_drm_new_from_path": &a.display, "gst_va_display_initialize": &a.initialize,
		"gst_context_set_va_display": &a.setDisplay, "gst_context_get_va_display": &a.getDisplay,
		"gst_va_dmabuf_memories_setup": &a.setup,
	})
}

const vaContextType = "gst.va.display.handle"

// GValue public 64-bit ABI: GType and two GValue data unions.
type gstValue struct {
	typ  uintptr
	data [2]uint64
}

func (a *nativeImportAPI) devicePath(p uintptr) string {
	var v gstValue
	a.valueInit(&v, 64) // G_TYPE_STRING = G_TYPE_MAKE_FUNDAMENTAL(16)
	defer a.valueUnset(&v)
	a.property(p, "device-path", &v)
	return a.valueString(&v)
}

// GstVideoInfo prefix from public video-info.h, embedded as the first field
// in GstVideoInfoDmaDrm. Use the native allocator/parser for all other fields.
// Both supported Linux ABIs are 64-bit; the public struct field ordering is
// stable. Validate width/height from the initialized object before writing.
type gstVideoInfoPrefix struct {
	finfo                           uintptr
	interlace, flags, width, height int32
	size                            uintptr
	views, chromaSite               int32
	colorimetry                     [4]int32
	parN, parD, fpsN, fpsD          int32
	offset                          [4]uintptr
	stride                          [4]int32
}

var (
	_ [72 - unsafe.Offsetof(gstVideoInfoPrefix{}.offset)]byte
	_ [unsafe.Offsetof(gstVideoInfoPrefix{}.offset) - 72]byte
	_ [104 - unsafe.Offsetof(gstVideoInfoPrefix{}.stride)]byte
	_ [unsafe.Offsetof(gstVideoInfoPrefix{}.stride) - 104]byte
)

func configureNativeInfo(a *nativeImportAPI, l dmaLayout, size image.Point, fps int) (uintptr, error) {
	caps := a.caps(l.caps(size, fps))
	if caps == 0 {
		return 0, errors.New("vaapi: invalid DMA_DRM caps")
	}
	defer a.capsUnref(caps)
	info := a.info(caps)
	if info == 0 {
		return 0, errors.New("vaapi: parse DMA_DRM video info")
	}
	v := (*gstVideoInfoPrefix)(unsafe.Pointer(info))
	if v.finfo == 0 || int(v.width) != size.X || int(v.height) != size.Y {
		a.freeInfo(info)
		return 0, errors.New("vaapi: incompatible GstVideoInfo ABI")
	}
	v.offset, v.stride = l.offsets, l.strides
	v.size = 0
	for _, o := range l.objects {
		v.size += o.size
	}
	return info, nil
}
func chooseRenderNode(requested, source string) (string, error) {
	if requested != "" && source != "" && requested != source {
		return "", fmt.Errorf("%w: render node differs from source device", frame.ErrSurfaceUnavailable)
	}
	node := requested
	if node == "" {
		node = source
	}
	if node == "" {
		nodes, _ := filepath.Glob("/dev/dri/renderD*")
		if len(nodes) != 1 {
			return "", fmt.Errorf("%w: choose explicit VA render node", frame.ErrSurfaceUnavailable)
		}
		node = nodes[0]
	}
	if filepath.Dir(node) != "/dev/dri" || !strings.HasPrefix(filepath.Base(node), "renderD") {
		return "", fmt.Errorf("%w: invalid DRM render node", frame.ErrSurfaceUnavailable)
	}
	suffix := strings.TrimPrefix(filepath.Base(node), "renderD")
	if suffix == "" || strings.IndexFunc(suffix, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return "", fmt.Errorf("%w: malformed render node", frame.ErrSurfaceUnavailable)
	}
	return node, nil
}

// GStreamer registers the default VA element and device-qualified variants.
// Inspect each element's actual read-only path before choosing; never send a
// source texture to a different GPU merely because its default plugin exists.
func (e *surfaceEncoder) chooseFactory(node string, suffixes ...string) (string, error) {
	base := filepath.Base(node)
	for _, suffix := range suffixes {
		for _, name := range []string{"va" + suffix, "va" + base + suffix, "va" + strings.ToLower(base) + suffix} {
			p := e.importer.factoryMake(name, "go-desktop-probe")
			if p == 0 {
				continue
			}
			path := e.importer.devicePath(p)
			e.api.unref(p)
			if path == node {
				return name, nil
			}
		}
	}
	return "", fmt.Errorf("%w: no compatible VA element %v for %s", frame.ErrSurfaceUnavailable, suffixes, node)
}
func (e *surfaceEncoder) installNativeDisplay(node string) error {
	a := e.importer
	e.display = a.display(node)
	if e.display == 0 || a.initialize(e.display) == 0 {
		return fmt.Errorf("%w: cannot initialize VA display on %s", frame.ErrSurfaceUnavailable, node)
	}
	context := a.newContext(vaContextType, 1)
	if context == 0 {
		return errors.New("vaapi: allocate display context")
	}
	defer a.contextUnref(context)
	a.setDisplay(context, e.display)
	for _, p := range []uintptr{e.pipeline, e.vpp, e.encoder} {
		a.setContext(p, context)
	}
	for _, p := range []uintptr{e.vpp, e.encoder} {
		if path := a.devicePath(p); path != node {
			return fmt.Errorf("%w: VA element selected %q instead of %q", frame.ErrSurfaceUnavailable, path, node)
		}
		context := a.getContext(p, vaContextType)
		if context == 0 {
			return fmt.Errorf("%w: VA element rejected native context", frame.ErrSurfaceUnavailable)
		}
		var effective uintptr
		ok := a.getDisplay(context, vaContextType, node, &effective)
		a.contextUnref(context)
		if effective != 0 {
			e.api.unref(effective)
		}
		if ok == 0 || effective != e.display {
			return fmt.Errorf("%w: VA elements do not share requested render device", frame.ErrSurfaceUnavailable)
		}
	}
	return nil
}
func (e *surfaceEncoder) preimport(l dmaLayout) (func(uintptr, [4]uintptr, [4]uintptr) error, func(), error) {
	info, err := configureNativeInfo(e.importer, l, e.size, int(e.o.FPS*1000+0.5))
	if err != nil {
		return nil, nil, err
	}
	// The closure is invoked exactly once, before native push. The info
	// remains local to this synchronous import operation.
	done := false
	fn := func(b uintptr, objects [4]uintptr, fdObjects [4]uintptr) error {
		done = true
		defer e.importer.freeInfo(info)
		var memories, fds [4]uintptr
		for i := 0; i < int(l.planes); i++ {
			j := l.objectIndex[i]
			memories[i], fds[i] = objects[j], fdObjects[j]
		}
		// Generic usage hint: actual PRIME2 import and GstMemory qdata
		// store the VA surface on this exact GstVaDisplay.
		if e.importer.setup(e.display, info, &memories[0], &fds[0], &l.planeOffset[0], 0) == 0 {
			return fmt.Errorf("%w: hardware PRIME2 import refused DMA-BUF; no CPU fallback", frame.ErrSurfaceUnavailable)
		}
		if e.api.bufferSurface(b) == ^uint32(0) || e.api.bufferDisplay(b) != e.display {
			return fmt.Errorf("%w: pre-import did not attach required native VA surface", frame.ErrSurfaceUnavailable)
		}
		return nil
	}
	// A failure before the optional import callback must also free info.
	// makeNativeBuffer calls cleanup after all outcomes.
	cleanup := func() {
		if !done {
			e.importer.freeInfo(info)
		}
	}
	return fn, cleanup, nil
}
