//go:build linux && (amd64 || arm64)

package vaapi

import (
	"fmt"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/ebitengine/purego"
	"image"
	"sync"
	"unsafe"
)

// GstVideoCropMeta embeds GstMeta (flags + aligned info pointer).
// GStreamer 64-bit public struct, width/height/x/y are guint32.
type gstVideoCropMeta struct {
	Flags               uint32
	_                   uint32
	Info                uintptr
	X, Y, Width, Height uint32
}

var _ [32 - unsafe.Sizeof(gstVideoCropMeta{})]byte
var _ [unsafe.Sizeof(gstVideoCropMeta{}) - 32]byte

type gstCropAPI struct {
	info func() uintptr
	add  func(uintptr, uintptr, uintptr) uintptr
}

var cropLib struct {
	once sync.Once
	api  gstCropAPI
	err  error
}

func loadGstCrop() (*gstCropAPI, error) {
	cropLib.once.Do(func() {
		var lib []uintptr
		cropLib.err = func() error {
			for _, v := range []struct {
				lib, name string
				dst       any
			}{
				{"libgstreamer-1.0.so.0", "gst_buffer_add_meta", &cropLib.api.add},
				{"libgstvideo-1.0.so.0", "gst_video_crop_meta_get_info", &cropLib.api.info},
			} {
				h, e := purego.Dlopen(v.lib, purego.RTLD_NOW|purego.RTLD_LOCAL)
				if e != nil {
					return e
				}
				lib = append(lib, h)
				addr, e := purego.Dlsym(h, v.name)
				if e != nil {
					return e
				}
				purego.RegisterFunc(v.dst, addr)
			}
			return nil
		}()
		if cropLib.err != nil {
			for _, h := range lib {
				_ = purego.Dlclose(h)
			}
		}
	})
	return &cropLib.api, cropLib.err
}
func (c *gstCropAPI) addRegion(buffer uintptr, roi image.Rectangle) error {
	info := c.info()
	if info == 0 || buffer == 0 || roi.Empty() {
		return frame.ErrSurfaceUnavailable
	}
	meta := c.add(buffer, info, 0)
	if meta == 0 {
		return fmt.Errorf("%w: attach GstVideoCropMeta", frame.ErrSurfaceUnavailable)
	}
	m := (*gstVideoCropMeta)(unsafe.Pointer(meta))
	if m.Info != info {
		return fmt.Errorf("%w: unexpected crop meta identity", frame.ErrSurfaceUnavailable)
	}
	m.X, m.Y, m.Width, m.Height = uint32(roi.Min.X), uint32(roi.Min.Y), uint32(roi.Dx()), uint32(roi.Dy())
	return nil
}
