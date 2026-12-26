// Copyright (c) Tailscale Inc & contributors
// SPDX-License-Identifier: BSD-3-Clause

//go:build linux

// Package pipewire is a minimal pure-Go PipeWire client: just enough of
// the native protocol to consume a video stream from another node (such
// as a compositor's screencast) into shared memory, without libpipewire.
package pipewire

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// message is a received protocol message.
type message struct {
	id, op uint32
	seq    uint32
	body   pod // a Struct
	fds    []int
}

// conn is a native protocol connection.
type conn struct {
	uc *net.UnixConn

	wmu sync.Mutex
	seq uint32

	mu     sync.Mutex
	err    error
	closed chan struct{}
}

// dial connects to the PipeWire daemon's socket.
func dial() (*conn, error) {
	name := os.Getenv("PIPEWIRE_REMOTE")
	if name == "" {
		name = "pipewire-0"
	}
	path := name
	if !filepath.IsAbs(path) {
		dir := os.Getenv("PIPEWIRE_RUNTIME_DIR")
		if dir == "" {
			dir = os.Getenv("XDG_RUNTIME_DIR")
		}
		if dir == "" {
			return nil, errors.New("pipewire: XDG_RUNTIME_DIR is not set")
		}
		path = filepath.Join(dir, name)
	}
	uc, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	return &conn{uc: uc, closed: make(chan struct{})}, nil
}

// fromFD wraps an already-connected PipeWire socket, such as one from
// the xdg-desktop-portal's OpenPipeWireRemote.
func fromFD(fd int) (*conn, error) {
	if fd < 0 {
		return nil, fmt.Errorf("pipewire: invalid connection fd")
	}
	f := os.NewFile(uintptr(fd), "pipewire")
	defer f.Close()
	c, err := net.FileConn(f)
	if err != nil {
		return nil, err
	}
	uc, ok := c.(*net.UnixConn)
	if !ok {
		c.Close()
		return nil, errors.New("pipewire: not a unix socket")
	}
	return &conn{uc: uc, closed: make(chan struct{})}, nil
}

func (c *conn) fail(err error) {
	c.mu.Lock()
	if c.err == nil {
		c.err = err
		close(c.closed)
	}
	c.mu.Unlock()
	c.uc.Close()
}

func (c *conn) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// send sends method op on object id with a Struct body built by fill.
// File descriptors referenced by Fd PODs (by index) are passed in fds.
func (c *conn) send(id, op uint32, fds []int, fill func(w *builder)) error {
	var w builder
	w.b = make([]byte, 16, 256)
	w.openStruct()
	if fill != nil {
		fill(&w)
	}
	w.close()
	size := len(w.b) - 16
	c.wmu.Lock()
	defer c.wmu.Unlock()
	binary.LittleEndian.PutUint32(w.b[0:], id)
	binary.LittleEndian.PutUint32(w.b[4:], op<<24|uint32(size)&0xFFFFFF)
	binary.LittleEndian.PutUint32(w.b[8:], c.seq)
	binary.LittleEndian.PutUint32(w.b[12:], uint32(len(fds)))
	c.seq++
	var oob []byte
	if len(fds) > 0 {
		oob = unix.UnixRights(fds...)
	}
	if err := c.uc.SetWriteDeadline(time.Now().Add(3 * time.Second)); err != nil {
		return err
	}
	n, on, err := c.uc.WriteMsgUnix(w.b, oob, nil)
	if err != nil {
		return err
	}
	if on != len(oob) {
		return io.ErrShortWrite
	}
	for n < len(w.b) {
		k, err := c.uc.Write(w.b[n:])
		if err != nil {
			return err
		}
		if k == 0 {
			return io.ErrShortWrite
		}
		n += k
	}
	return nil
}

// readLoop reads messages and passes them to handle until the
// connection fails.
func (c *conn) readLoop(handle func(m *message)) {
	var buf []byte
	var fdq []int
	defer func() {
		for _, fd := range fdq {
			unix.Close(fd)
		}
	}()
	rb := make([]byte, 256<<10)
	oob := make([]byte, unix.CmsgSpace(4*64))
	for {
		n, oobn, flags, _, err := c.uc.ReadMsgUnix(rb, oob)
		if err != nil {
			c.fail(fmt.Errorf("pipewire: read: %w", err))
			return
		}
		if oobn > 0 {
			cms, err := unix.ParseSocketControlMessage(oob[:oobn])
			if err != nil {
				c.fail(err)
				return
			}
			for _, cm := range cms {
				fds, err := unix.ParseUnixRights(&cm)
				if err != nil {
					continue
				}
				for _, fd := range fds {
					unix.CloseOnExec(fd)
				}
				fdq = append(fdq, fds...)
			}
		}
		if flags&unix.MSG_CTRUNC != 0 || len(fdq) > 1024 {
			c.fail(fmt.Errorf("pipewire: ancillary fd overflow"))
			return
		}
		if n == 0 {
			c.fail(io.EOF)
			return
		}
		buf = append(buf, rb[:n]...)
		for len(buf) >= 16 {
			id := binary.LittleEndian.Uint32(buf)
			opSize := binary.LittleEndian.Uint32(buf[4:])
			seq := binary.LittleEndian.Uint32(buf[8:])
			nfds := int(binary.LittleEndian.Uint32(buf[12:]))
			if nfds < 0 || nfds > 64 {
				c.fail(fmt.Errorf("pipewire: excessive message fds"))
				return
			}
			size := int(opSize & 0xFFFFFF)
			if len(buf) < 16+size {
				break
			}
			m := &message{id: id, op: opSize >> 24, seq: seq}
			if nfds > len(fdq) {
				c.fail(fmt.Errorf("pipewire: message wants %d fds, have %d", nfds, len(fdq)))
				return
			}
			m.fds, fdq = fdq[:nfds:nfds], fdq[nfds:]
			p, _, err := parsePOD(buf[16 : 16+size])
			if err == nil {
				m.body = p
				handle(m)
			}
			// Ownership is exclusively conveyed by a handler replacing an entry
			// with -1. All other descriptors are closed on every path.
			for _, fd := range m.fds {
				if fd >= 0 {
					_ = unix.Close(fd)
				}
			}
			if err != nil {
				c.fail(err)
				return
			}
			select {
			case <-c.closed:
				return
			default:
			}
			buf = buf[16+size:]
		}
		buf = append(buf[:0:0], buf...)
	}
}
