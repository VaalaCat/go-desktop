//go:build linux && (amd64 || arm64)

package vaapi

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/VaalaCat/go-desktop/frame"
	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

// RenderDevice owns one DRM render-node fd and one initialized VADisplay.
// No GStreamer, compositor, or external process is involved.
type RenderDevice struct {
	processors       int
	mu               sync.Mutex
	node             string
	fd               int
	display, va, drm uintptr
	terminate        func(uintptr) int32
	importer         *Importer
	closed           bool
}

// OpenRenderDevice opens an explicitly selected or uniquely available DRM
// render node. It does not choose across multiple GPUs or change permissions.
func OpenRenderDevice(node string) (d *RenderDevice, retErr error) {
	node, err := chooseRenderNode(node, "")
	if err != nil {
		return nil, err
	}
	fd, err := unix.Open(node, unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: open DRM render node: %v", frame.ErrSurfaceUnavailable, err)
	}
	var st unix.Stat_t
	if err = unix.Fstat(fd, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFCHR {
		unix.Close(fd)
		return nil, fmt.Errorf("%w: invalid render device", frame.ErrSurfaceUnavailable)
	}
	dev := &RenderDevice{node: node, fd: fd}
	cleanup := true
	defer func() {
		if cleanup {
			if dev.display != 0 && dev.terminate != nil {
				dev.terminate(dev.display)
			}
			if dev.drm != 0 {
				purego.Dlclose(dev.drm)
			}
			if dev.va != 0 {
				purego.Dlclose(dev.va)
			}
			unix.Close(fd)
		}
	}()
	dev.va, err = purego.Dlopen("libva.so.2", purego.RTLD_LOCAL|purego.RTLD_NOW)
	if err != nil {
		return nil, err
	}
	dev.drm, err = purego.Dlopen("libva-drm.so.2", purego.RTLD_LOCAL|purego.RTLD_NOW)
	if err != nil {
		return nil, err
	}
	var getDisplay func(int32) uintptr
	var initialize func(uintptr, *int32, *int32) int32
	for _, b := range []struct {
		handle uintptr
		name   string
		fn     any
	}{{dev.drm, "vaGetDisplayDRM", &getDisplay}, {dev.va, "vaInitialize", &initialize}, {dev.va, "vaTerminate", &dev.terminate}} {
		addr, e := purego.Dlsym(b.handle, b.name)
		if e != nil {
			return nil, e
		}
		purego.RegisterFunc(b.fn, addr)
	}
	dev.display = getDisplay(int32(fd))
	if dev.display == 0 {
		return nil, fmt.Errorf("%w: vaGetDisplayDRM", frame.ErrSurfaceUnavailable)
	}
	var major, minor int32
	if status := initialize(dev.display, &major, &minor); status != 0 {
		return nil, fmt.Errorf("%w: vaInitialize status %#x", frame.ErrSurfaceUnavailable, status)
	}
	dev.importer, err = NewImporter(dev.display)
	if err != nil {
		return nil, err
	}
	cleanup = false
	return dev, nil
}
func (d *RenderDevice) Device() string { return d.node }

// Import retains the source through the returned VA surface lease.
// The producer must identify the same render node if it supplies a device ID.
func (d *RenderDevice) Import(ctx context.Context, s *frame.Surface) (*Imported, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil, frame.ErrSurfaceReleased
	}
	desc, err := s.Desc()
	if err != nil {
		return nil, err
	}
	if desc.Device != "" && desc.Device != d.node {
		return nil, fmt.Errorf("%w: mismatched DRM render node", frame.ErrSurfaceUnavailable)
	}
	return d.importer.Import(ctx, s)
}

// Close refuses to terminate the display while imported surfaces remain.
func (d *RenderDevice) Close() error {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil
	}
	if d.processors != 0 {
		return errors.New("vaapi: video processors still active")
	}
	if err := d.importer.Close(); err != nil {
		return err
	}
	if status := d.terminate(d.display); status != 0 {
		return fmt.Errorf("vaapi: vaTerminate status %#x", status)
	}
	d.closed = true
	return errors.Join(purego.Dlclose(d.drm), purego.Dlclose(d.va), unix.Close(d.fd))
}
