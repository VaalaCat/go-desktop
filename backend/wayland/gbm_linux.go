//go:build linux && !android

package wayland

import (
	"context"
	"fmt"
	"image"
	"path/filepath"
	"runtime"
	"sync"
	"unsafe"

	"github.com/VaalaCat/go-desktop/frame"
	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

const (
	drmXRGB8888        uint32 = 0x34325258
	drmARGB8888        uint32 = 0x34325241
	drmModifierLinear  uint64 = 0
	drmModifierInvalid uint64 = 0x00ffffffffffffff
	gbmUseRendering    uint32 = 1 << 2
	gbmUseLinear       uint32 = 1 << 4
	gbmTransferRead    uint32 = 1
)

type gbmDevice struct {
	mu             sync.Mutex
	refs           int // one owner plus each allocated BO
	lib, dev       uintptr
	fd             int
	path           string
	createDevice   func(int32) uintptr
	destroyDevice  func(uintptr)
	create         func(uintptr, uint32, uint32, uint32, uint32) uintptr
	createMods     func(uintptr, uint32, uint32, uint32, *uint64, uint32, uint32) uintptr
	destroy        func(uintptr)
	modifier       func(uintptr) uint64
	planeCount     func(uintptr) int32
	planeFD        func(uintptr, int32) int32
	stride, offset func(uintptr, int32) uint32
	mapBO          func(uintptr, uint32, uint32, uint32, uint32, uint32, *uint32, *uintptr) *byte
	unmapBO        func(uintptr, uintptr)
}

func openGBM(path string) (g *gbmDevice, err error) {
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("wayland: DRM render-node path must be absolute")
	}
	canonical, e := filepath.EvalSymlinks(path)
	if e != nil {
		return nil, e
	}
	fd, e := unix.Open(canonical, unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if e != nil {
		return nil, e
	}
	g = &gbmDevice{refs: 1, fd: fd, path: canonical}
	target := g
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("wayland: GBM binding: %v", p)
		}
		if err != nil {
			target.release()
			g = nil
		}
	}()
	var st unix.Stat_t
	if err = unix.Fstat(fd, &st); err != nil {
		return g, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFCHR || unix.Major(uint64(st.Rdev)) != 226 || unix.Minor(uint64(st.Rdev)) < 128 {
		return g, fmt.Errorf("wayland: selected path is not a DRM render node")
	}
	g.lib, err = purego.Dlopen("libgbm.so.1", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return g, err
	}
	for _, f := range []struct {
		ptr  any
		name string
	}{
		{&g.createDevice, "gbm_create_device"}, {&g.destroyDevice, "gbm_device_destroy"}, {&g.create, "gbm_bo_create"},
		{&g.destroy, "gbm_bo_destroy"}, {&g.modifier, "gbm_bo_get_modifier"}, {&g.planeCount, "gbm_bo_get_plane_count"},
		{&g.planeFD, "gbm_bo_get_fd_for_plane"}, {&g.stride, "gbm_bo_get_stride_for_plane"}, {&g.offset, "gbm_bo_get_offset"},
		{&g.mapBO, "gbm_bo_map"}, {&g.unmapBO, "gbm_bo_unmap"},
	} {
		symbol, e := purego.Dlsym(g.lib, f.name)
		if e != nil {
			return g, e
		}
		purego.RegisterFunc(f.ptr, symbol)
	}
	if sym, e := purego.Dlsym(g.lib, "gbm_bo_create_with_modifiers2"); e == nil {
		purego.RegisterFunc(&g.createMods, sym)
	}
	g.dev = g.createDevice(int32(fd))
	if g.dev == 0 {
		return g, fmt.Errorf("wayland: gbm_create_device failed for %s", canonical)
	}
	return g, nil
}
func (g *gbmDevice) release() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refs--
	if g.refs != 0 {
		return
	}
	if g.dev != 0 && g.destroyDevice != nil {
		g.destroyDevice(g.dev)
		g.dev = 0
	}
	if g.fd >= 0 {
		_ = unix.Close(g.fd)
		g.fd = -1
	}
	if g.lib != 0 {
		_ = purego.Dlclose(g.lib)
		g.lib = 0
	}
}
func supportsModifier(mods []uint64, v uint64) bool {
	for _, m := range mods {
		if m == v {
			return true
		}
	}
	return false
}

type gbmBuffer struct {
	dev    *gbmDevice
	bo     uintptr
	handle frame.DMABufHandle
	size   image.Point
	once   sync.Once
	slots  chan struct{}
}

func (g *gbmDevice) allocate(size image.Point, format uint32, mods []uint64, slots chan struct{}) (*gbmBuffer, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.refs <= 0 || g.dev == 0 {
		return nil, fmt.Errorf("wayland: GBM device closed")
	}
	var bo uintptr
	actual := drmModifierInvalid
	// Prefer explicit linear when available; then try negotiated non-linear
	// modifiers, without assuming every advertised format is GBM-allocatable.
	ordered := make([]uint64, 0, len(mods))
	if supportsModifier(mods, drmModifierLinear) {
		ordered = append(ordered, drmModifierLinear)
	}
	for _, m := range mods {
		if m != drmModifierInvalid && m != drmModifierLinear {
			ordered = append(ordered, m)
		}
	}
	if g.createMods != nil {
		for _, m := range ordered {
			modifier := m
			bo = g.createMods(g.dev, uint32(size.X), uint32(size.Y), format, &modifier, 1, gbmUseRendering)
			runtime.KeepAlive(modifier)
			if bo != 0 {
				actual = g.modifier(bo)
				if actual == m {
					break
				}
				g.destroy(bo)
				bo = 0
			}
		}
	}
	if bo == 0 && (supportsModifier(mods, drmModifierLinear) || supportsModifier(mods, drmModifierInvalid)) {
		bo = g.create(g.dev, uint32(size.X), uint32(size.Y), format, gbmUseRendering|gbmUseLinear)
		if bo != 0 {
			actual = g.modifier(bo)
			if !supportsModifier(mods, actual) {
				if supportsModifier(mods, drmModifierInvalid) {
					actual = drmModifierInvalid
				} else {
					g.destroy(bo)
					bo = 0
				}
			}
		}
	}
	if bo == 0 {
		return nil, fmt.Errorf("wayland: no allocatable GBM modifier for screencopy format %#x", format)
	}
	ok := false
	var planes []frame.DMABufPlane
	defer func() {
		if !ok {
			for _, p := range planes {
				_ = unix.Close(p.FD)
			}
			g.destroy(bo)
		}
	}()
	count := g.planeCount(bo)
	if count < 1 || count > 4 {
		return nil, fmt.Errorf("wayland: invalid GBM plane count %d", count)
	}
	for i := int32(0); i < count; i++ {
		fd := int(g.planeFD(bo, i))
		if fd < 0 {
			return nil, fmt.Errorf("wayland: GBM DMA-BUF plane export failed")
		}
		unix.CloseOnExec(fd)
		stride, offset := g.stride(bo, i), g.offset(bo, i)
		planes = append(planes, frame.DMABufPlane{FD: fd, Stride: stride, Offset: offset})
		if stride == 0 {
			return nil, fmt.Errorf("wayland: GBM plane has zero stride")
		}
	}
	g.refs++
	ok = true
	return &gbmBuffer{dev: g, bo: bo, handle: frame.DMABufHandle{FourCC: format, Modifier: actual, Planes: planes}, size: size, slots: slots}, nil
}
func (b *gbmBuffer) release() {
	b.once.Do(func() {
		g := b.dev
		g.mu.Lock()
		for _, p := range b.handle.Planes {
			_ = unix.Close(p.FD)
		}
		g.destroy(b.bo)
		b.bo = 0
		g.mu.Unlock()
		g.release()
		<-b.slots
	})
}
func waitDMABuf(ctx context.Context, planes []frame.DMABufPlane) error {
	// Linux DMA-BUF poll(POLLIN) waits for outstanding exclusive/write fences.
	// Screencopy ready already says the frame is available; polling makes the
	// producer's implicit fence explicit before exposing it to GPU consumers.
	for _, p := range planes {
		fds := []unix.PollFd{{Fd: int32(p.FD), Events: unix.POLLIN}}
		for {
			if e := ctx.Err(); e != nil {
				return e
			}
			n, e := unix.Poll(fds, 50)
			if e == unix.EINTR {
				continue
			}
			if e != nil {
				return e
			}
			if n == 0 {
				continue
			}
			if fds[0].Revents&(unix.POLLERR|unix.POLLHUP|unix.POLLNVAL) != 0 {
				return fmt.Errorf("wayland: DMA-BUF fence/FD error")
			}
			if fds[0].Revents&unix.POLLIN != 0 {
				break
			}
		}
	}
	return nil
}
func (b *gbmBuffer) readback(ctx context.Context, inverted bool) (*frame.Buffer, error) {
	if e := waitDMABuf(ctx, b.handle.Planes); e != nil {
		return nil, e
	}
	g := b.dev
	g.mu.Lock()
	defer g.mu.Unlock()
	if b.bo == 0 {
		return nil, frame.ErrSurfaceReleased
	}
	out, e := frame.New(b.size.X, b.size.Y, frame.DefaultMaxPixels)
	if e != nil {
		return nil, e
	}
	var stride uint32
	var cookie uintptr
	pix := g.mapBO(b.bo, 0, 0, uint32(b.size.X), uint32(b.size.Y), gbmTransferRead, &stride, &cookie)
	if pix == nil || uintptr(unsafe.Pointer(pix)) == ^uintptr(0) {
		return nil, fmt.Errorf("wayland: GBM CPU readback unsupported")
	}
	defer g.unmapBO(b.bo, cookie)
	row := b.size.X * 4
	if uint64(stride) < uint64(row) || uint64(stride) > uint64(row)+(1<<20) {
		return nil, fmt.Errorf("wayland: invalid GBM readback stride")
	}
	size := uint64(stride)*uint64(b.size.Y-1) + uint64(row)
	if size > 1<<30 {
		return nil, fmt.Errorf("wayland: excessive GBM readback")
	}
	pixels := unsafe.Slice(pix, int(size))
	for y := 0; y < b.size.Y; y++ {
		if e := ctx.Err(); e != nil {
			return nil, e
		}
		src := y
		if inverted {
			src = b.size.Y - 1 - y
		}
		rowOut := out.Row(y, 0, b.size.X)
		copy(rowOut, pixels[src*int(stride):src*int(stride)+row])
		for i := 3; i < len(rowOut); i += 4 {
			rowOut[i] = 255
		}
	}
	return out, nil
}
