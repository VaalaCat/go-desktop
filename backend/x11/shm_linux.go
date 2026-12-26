//go:build linux && !android

package x11

import (
	"fmt"
	"image"
	"strings"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/shm"
	"github.com/jezek/xgb/xproto"
	"golang.org/x/sys/unix"
)

// shmReadback is a synchronous, capture-goroutine-only MIT-SHM buffer.
// It never exports borrowed bytes to a reader; the capture store copies them
// before another X request or detach can overwrite their contents.
type shmReadback struct {
	c         *xgb.Conn
	seg       shm.Seg
	data      []byte
	available bool
}

func localUnixDisplay(display string) bool {
	return strings.HasPrefix(display, ":") || strings.HasPrefix(display, "unix:") || strings.HasPrefix(display, "unix/:")
}

// Probe only local Unix-socket displays. Never send our process' shared-memory
// identifier to a remote or forwarded X server.
func newSHM(c *xgb.Conn, display string) *shmReadback {
	r := &shmReadback{c: c}
	if localUnixDisplay(display) && shm.Init(c) == nil {
		if v, err := shm.QueryVersion(c).Reply(); err == nil && v != nil {
			r.available = true
		}
	}
	return r
}
func (r *shmReadback) release(detachServer bool) {
	if r == nil || r.data == nil {
		return
	}
	if detachServer {
		_ = shm.DetachChecked(r.c, r.seg).Check()
	}
	_ = unix.SysvShmDetach(r.data)
	r.data = nil
}

func (r *shmReadback) ensure(size int) error {
	if len(r.data) >= size {
		return nil
	}
	r.release(true)
	// IPC_PRIVATE is 0; permissions are restricted to this uid. Mark RMID
	// immediately after checked server attach so a crash cannot leak the segment.
	id, err := unix.SysvShmGet(0, size, unix.IPC_CREAT|unix.IPC_EXCL|0600)
	if err != nil {
		return err
	}
	data, err := unix.SysvShmAttach(id, 0, 0)
	if err != nil {
		_, _ = unix.SysvShmCtl(id, unix.IPC_RMID, nil)
		return err
	}
	seg, err := shm.NewSegId(r.c)
	if err == nil {
		err = shm.AttachChecked(r.c, seg, uint32(id), false).Check()
	}
	_, rmErr := unix.SysvShmCtl(id, unix.IPC_RMID, nil)
	if err != nil || rmErr != nil {
		if err == nil {
			_ = shm.DetachChecked(r.c, seg).Check()
			err = rmErr
		}
		_ = unix.SysvShmDetach(data)
		return err
	}
	r.seg, r.data = seg, data
	return nil
}

func (r *shmReadback) read(root xproto.Window, rect image.Rectangle) ([]byte, bool) {
	if r == nil || !r.available {
		return nil, false
	}
	size := rect.Dx() * rect.Dy() * 4
	err := r.ensure(size)
	if err == nil {
		var reply *shm.GetImageReply
		reply, err = shm.GetImage(r.c, xproto.Drawable(root), int16(rect.Min.X), int16(rect.Min.Y), uint16(rect.Dx()), uint16(rect.Dy()), ^uint32(0), xproto.ImageFormatZPixmap, r.seg, 0).Reply()
		if err == nil && (reply == nil || reply.Size != uint32(size)) {
			err = fmt.Errorf("x11: invalid MIT-SHM image layout")
		}
	}
	if err != nil {
		// Common in containers, different IPC namespaces, or restricted X
		// servers. Fall back to ordinary authenticated GetImage for the session.
		r.release(true)
		r.available = false
		return nil, false
	}
	return r.data[:size:size], true
}
