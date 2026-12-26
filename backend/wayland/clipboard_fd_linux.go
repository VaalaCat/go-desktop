//go:build linux && !android

package wayland

import (
	"context"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	"golang.org/x/sys/unix"
)

// Wayland ancillary descriptors are associated with the byte stream, not
// individual recvmsg boundaries. This dedicated reader queues them in wire
// order; only a protocol event with an fd argument consumes one.
type clipboardReader struct {
	conn *net.UnixConn
	buf  []byte
	mu   sync.Mutex
	fds  []int
}

func (r *clipboardReader) closeFDs() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, fd := range r.fds {
		_ = unix.Close(fd)
	}
	r.fds = nil
}
func (r *clipboardReader) takeFD() (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.fds) == 0 {
		return -1, fmt.Errorf("wayland clipboard: missing SCM_RIGHTS")
	}
	fd := r.fds[0]
	r.fds = r.fds[1:]
	return fd, nil
}
func (r *clipboardReader) recv() error {
	payload := make([]byte, 65536)
	oob := make([]byte, unix.CmsgSpace(32*4))
	n, oobn, flags, _, e := r.conn.ReadMsgUnix(payload, oob)
	if e != nil {
		return e
	}
	var received []int
	defer func() {
		for _, fd := range received {
			_ = unix.Close(fd)
		}
	}()
	if oobn > 0 {
		cmsgs, e := unix.ParseSocketControlMessage(oob[:oobn])
		if e != nil {
			return e
		}
		for _, cm := range cmsgs {
			fds, e := unix.ParseUnixRights(&cm)
			if e != nil {
				return e
			}
			for _, fd := range fds {
				unix.CloseOnExec(fd)
			}
			received = append(received, fds...)
		}
	}
	if flags&(unix.MSG_TRUNC|unix.MSG_CTRUNC) != 0 {
		return fmt.Errorf("wayland clipboard: truncated ancillary data")
	}
	if n == 0 {
		return io.EOF
	}
	r.mu.Lock()
	if len(r.fds)+len(received) > 32 {
		r.mu.Unlock()
		return fmt.Errorf("wayland clipboard: excess pending descriptors")
	}
	r.fds = append(r.fds, received...)
	received = nil
	r.mu.Unlock()
	r.buf = append(r.buf, payload[:n]...)
	return nil
}
func (r *clipboardReader) read() (event, error) {
	for len(r.buf) < 8 {
		if e := r.recv(); e != nil {
			return event{}, e
		}
	}
	id := order.Uint32(r.buf)
	h := order.Uint32(r.buf[4:])
	size := int(h >> 16)
	if id == 0 || size < 8 || size%4 != 0 {
		return event{}, fmt.Errorf("wayland clipboard: invalid event")
	}
	for len(r.buf) < size {
		if e := r.recv(); e != nil {
			return event{}, e
		}
	}
	body := append(message(nil), r.buf[8:size]...)
	r.buf = r.buf[size:]
	return event{id: id, op: uint16(h), body: body}, nil
}
func clipPoll(ctx context.Context, fd int, events int16) error {
	for {
		if e := ctx.Err(); e != nil {
			return e
		}
		p := []unix.PollFd{{Fd: int32(fd), Events: events}}
		timeout := 100
		if dl, ok := ctx.Deadline(); ok {
			remaining := time.Until(dl)
			if remaining <= 0 {
				return context.DeadlineExceeded
			}
			timeout = min(timeout, max(1, int(remaining/time.Millisecond)))
		}
		n, e := unix.Poll(p, timeout)
		if e == unix.EINTR {
			continue
		}
		if e != nil {
			return e
		}
		if n == 0 {
			continue
		}
		if p[0].Revents&unix.POLLNVAL != 0 {
			return fmt.Errorf("wayland clipboard: invalid descriptor")
		}
		return nil
	}
}
func clipRead(ctx context.Context, fd int, budget *atomic.Int64) ([]byte, error) {
	defer unix.Close(fd)
	var out []byte
	buf := make([]byte, 32<<10)
	for {
		if e := ctx.Err(); e != nil {
			return nil, e
		}
		n, e := unix.Read(fd, buf)
		if n > 0 {
			if budget.Add(-int64(n)) < 0 {
				return nil, desktop.ErrInvalidClipboard
			}
			out = append(out, buf[:n]...)
		}
		if e == unix.EINTR {
			continue
		}
		if e == unix.EAGAIN || e == unix.EWOULDBLOCK {
			if e = clipPoll(ctx, fd, unix.POLLIN); e != nil {
				return nil, e
			}
			continue
		}
		if e != nil {
			return nil, e
		}
		if n == 0 {
			return out, nil
		}
	}
}
func clipWrite(ctx context.Context, fd int, data []byte) error {
	defer unix.Close(fd)
	// A received fd is owned by this transfer. Never block the event loop.
	if e := unix.SetNonblock(fd, true); e != nil {
		return e
	}
	for len(data) > 0 {
		if e := ctx.Err(); e != nil {
			return e
		}
		n, e := unix.Write(fd, data)
		if n > 0 {
			data = data[n:]
		}
		if e == unix.EINTR {
			continue
		}
		if e == unix.EAGAIN || e == unix.EWOULDBLOCK {
			if e = clipPoll(ctx, fd, unix.POLLOUT); e != nil {
				return e
			}
			continue
		}
		if e != nil {
			return e
		}
		if n == 0 {
			return io.ErrShortWrite
		}
	}
	return nil
}
