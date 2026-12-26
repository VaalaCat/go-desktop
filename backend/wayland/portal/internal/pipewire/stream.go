// Copyright (c) Tailscale Inc & contributors
// SPDX-License-Identifier: BSD-3-Clause

//go:build linux

package pipewire

import (
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"strconv"
	"sync"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/unix"
)

// This file implements a video consumer: a "client-node" with one
// input port, linked to a producer node, that receives frames in shared
// memory buffers. See NOTES.md for the protocol details this follows.

// Protocol constants (from the PipeWire 1.0 headers).
const (
	coreID       = 0
	clientID     = 1
	nodeID       = 2 // our client-node proxy
	coreVersion  = 4
	nodeVersion  = 5
	invalidID    = 0xFFFFFFFF
	activationSz = 2312

	// Core methods and events.
	coreHello        = 1
	corePong         = 3
	coreError        = 4
	coreCreateObject = 6
	evCoreError      = 3
	evCorePing       = 2
	evCoreAddMem     = 6
	evCoreRemoveMem  = 7
	evCoreBoundProps = 8
	clientUpdateProp = 2

	// ClientNode methods and events.
	cnUpdate         = 2
	cnPortUpdate     = 3
	cnSetActive      = 4
	evTransport      = 0
	evCommand        = 4
	evPortSetParam   = 7
	evPortUseBuffers = 8
	evPortSetIO      = 9
	evSetActivation  = 10

	// Param and object IDs.
	paramEnumFormat = 3
	paramFormat     = 4
	paramBuffers    = 5
	paramMeta       = 6
	paramIO         = 7
	objFormat       = 0x40003
	keyMediaType    = 1
	keyMediaSubtype = 2
	keyVideoFormat  = 0x20001
	keyVideoSize    = 0x20003
	keyVideoRate    = 0x20004
	mediaVideo      = 2
	subtypeRaw      = 1

	// Meta types.
	metaHeader      = 1
	metaVideoDamage = 3
	metaCursor      = 5

	ioBuffers       = 1
	statusNeedData  = 1
	statusHaveData  = 2
	chunkCorrupted  = 1
	headerCorrupted = 2 // SPA_META_HEADER_FLAG_CORRUPTED

	dataMemFd = 2
	dataMemID = 4
)

// Video formats (spa_video_format), named by memory byte order.
const (
	FormatRGBx = 7
	FormatBGRx = 8
	FormatRGBA = 11
	FormatBGRA = 12
)

// Frame is a received video frame. Its slices are only valid during the
// Stream's OnFrame callback.
type Frame struct {
	Width, Height int
	Stride        int
	Format        uint32 // FormatBGRx etc.
	Data          []byte // nil if this update carries no pixels (cursor only)

	// Damage lists the regions that changed since the previous frame,
	// or is nil if unknown (treat the whole frame as changed).
	Damage []image.Rectangle

	Cursor *Cursor // nil if the frame has no cursor information
}

// Cursor is cursor metadata.
type Cursor struct {
	Visible    bool
	X, Y       int // hotspot position
	HotX, HotY int

	// Bitmap, if non-nil, is a new cursor image as top-down BGRA with
	// straight alpha, Width*Height*4 bytes.
	Bitmap        []byte
	Width, Height int
}

// Stream is a video stream from another node.
type Stream struct {
	c                      *conn
	target                 uint32
	onFrame                func(*Frame)
	closed, readDone, done chan struct{}
	stopOnce               sync.Once
	mu                     sync.Mutex
	err                    error
	mems                   map[uint32]memBlock
	mappedBytes            uint64
	self                   uint32
	activation             *mapping
	transport              *dataTransport
	targets                map[uint32]activationTarget
	io                     *mapping
	buffers                []buffer
	width, height          int
	format                 uint32
	formatPOD              []byte
	frames                 int
}
type memBlock struct {
	fd  int
	typ uint32
}
type activationTarget struct {
	fd  int
	act *mapping
}
type buffer struct {
	metas          map[uint32][]byte
	chunk, data    []byte
	region, pixels *mapping
}
type mapping struct{ base, data []byte }
type dataTransport struct {
	fd, wake int
	done     chan struct{}
}

// ConnectVideo connects to the PipeWire daemon and starts consuming
// video from node target. onFrame is called (from an internal
// goroutine) for each frame.
func ConnectVideo(target uint32, onFrame func(*Frame)) (*Stream, error) {
	c, err := dial()
	if err != nil {
		return nil, err
	}
	return start(c, target, onFrame)
}

// ConnectVideoFD is like ConnectVideo but uses an existing PipeWire
// connection, such as the one returned by the xdg-desktop-portal's
// OpenPipeWireRemote. It takes ownership of fd.
func ConnectVideoFD(fd int, target uint32, onFrame func(*Frame)) (*Stream, error) {
	c, err := fromFD(fd)
	if err != nil {
		return nil, err
	}
	return start(c, target, onFrame)
}

func start(c *conn, target uint32, onFrame func(*Frame)) (*Stream, error) {
	s := &Stream{c: c, target: target, onFrame: onFrame, closed: make(chan struct{}), readDone: make(chan struct{}), done: make(chan struct{}), mems: make(map[uint32]memBlock), targets: make(map[uint32]activationTarget), self: invalidID}
	go func() { defer close(s.readDone); c.readLoop(s.handle); s.stop(c.Err()) }()
	go s.cleanup()
	if err := s.setup(); err != nil {
		s.stop(err)
		<-s.done
		return nil, err
	}
	return s, nil
}
func dict(w *builder, kv ...string) {
	w.openStruct()
	w.int(int32(len(kv) / 2))
	for _, s := range kv {
		w.str(s)
	}
	w.close()
}

func (s *Stream) setup() error {
	c := s.c
	if err := c.send(coreID, coreHello, nil, func(w *builder) { w.int(coreVersion) }); err != nil {
		return err
	}
	if err := c.send(clientID, clientUpdateProp, nil, func(w *builder) {
		dict(w, "application.name", "go-desktop")
	}); err != nil {
		return err
	}
	if err := c.send(coreID, coreCreateObject, nil, func(w *builder) {
		w.str("client-node")
		w.str("PipeWire:Interface:ClientNode")
		w.int(nodeVersion)
		dict(w,
			"node.name", "go-desktop",
			"media.name", "go-desktop",
			"media.type", "Video",
			"media.category", "Capture",
			"media.role", "Screen",
			"media.class", "Stream/Input/Video",
			"stream.is-live", "true",
			"node.want-driver", "true",
			"node.target", strconv.FormatUint(uint64(s.target), 10),
			"node.autoconnect", "true",
			"node.dont-reconnect", "true",
		)
		w.int(nodeID)
	}); err != nil {
		return err
	}
	// Node info: one input port, RT|ASYNC flags as pw_stream uses.
	if err := c.send(nodeID, cnUpdate, nil, func(w *builder) {
		w.int(2) // change_mask: INFO
		w.int(0) // n_params
		w.openStruct()
		w.int(1)     // max_input_ports
		w.int(0)     // max_output_ports
		w.long(1)    // change_mask: FLAGS
		w.long(0x41) // flags: RT | ASYNC
		w.int(0)     // n_items
		w.int(0)     // n_info_params
		w.close()
	}); err != nil {
		return err
	}
	return s.portUpdate()
}

// enumFormat appends our EnumFormat: raw video in the 32-bit RGB
// formats, any size and frame rate, with no modifier so the producer
// picks shared memory rather than DMA-BUF.
func enumFormat(w *builder) {
	w.openObject(objFormat, paramEnumFormat)
	w.prop(keyMediaType, 0)
	w.id(mediaVideo)
	w.prop(keyMediaSubtype, 0)
	w.id(subtypeRaw)
	w.prop(keyVideoFormat, 0)
	w.choice(choiceEnum, podID, u32Body(FormatBGRx), u32Body(FormatBGRx), u32Body(FormatBGRA), u32Body(FormatRGBx), u32Body(FormatRGBA))
	w.prop(keyVideoSize, 0)
	w.choice(choiceRange, podRectangle, rectBody(1920, 1080), rectBody(1, 1), rectBody(16384, 16384))
	w.prop(keyVideoRate, 0)
	w.choice(choiceRange, podFraction, rectBody(0, 1), rectBody(0, 1), rectBody(1000, 1))
	w.close()
}

// portUpdate sends our input port's params and info, including the
// negotiated format if there is one.
func (s *Stream) portUpdate() error {
	s.mu.Lock()
	format := s.formatPOD
	s.mu.Unlock()
	return s.c.send(nodeID, cnPortUpdate, nil, func(w *builder) {
		w.int(0) // direction: input
		w.int(0) // port_id
		w.int(3) // change_mask: PARAMS | INFO
		n := 1
		if format != nil {
			n = 2
		}
		w.int(int32(n))
		enumFormat(w)
		if format != nil {
			w.b = append(w.b, format...)
		}
		w.openStruct()
		w.long(0xF) // change_mask: FLAGS | RATE | PROPS | PARAMS
		w.long(0)   // flags
		w.int(0)    // rate num
		w.int(1)    // rate denom
		w.int(1)    // n_items
		w.str("port.name")
		w.str("input_0")
		formatFlags := int32(4) // WRITE
		if format != nil {
			formatFlags = 6 // READWRITE
		}
		w.int(5)
		w.id(paramEnumFormat)
		w.int(2) // READ
		w.id(paramMeta)
		w.int(0)
		w.id(paramIO)
		w.int(2)
		w.id(paramFormat)
		w.int(formatFlags)
		w.id(paramBuffers)
		w.int(0)
		w.close()
	})
}

func monotonicNS() uint64 {
	var ts unix.Timespec
	unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts)
	return uint64(ts.Nano())
}

func put32(b []byte, off int, v uint32) {
	atomic.StoreUint32((*uint32)(unsafe.Pointer(&b[off])), v)
}

// dataLoop runs graph cycles on the PipeWire eventfd. The separate wake
// eventfd is a cancellation signal; no periodic poll/timer is needed.
func (s *Stream) dataLoop(t *dataTransport) {
	defer close(t.done)
	defer unix.Close(t.fd)
	pfd := []unix.PollFd{{Fd: int32(t.fd), Events: unix.POLLIN}, {Fd: int32(t.wake), Events: unix.POLLIN}}
	var v [8]byte
	for {
		n, e := unix.Poll(pfd, -1)
		if e == unix.EINTR {
			continue
		}
		if e != nil {
			s.stop(fmt.Errorf("pipewire: poll: %w", e))
			return
		}
		if n == 0 {
			continue
		}
		if pfd[1].Revents != 0 {
			return
		}
		if pfd[0].Revents&(unix.POLLERR|unix.POLLHUP|unix.POLLNVAL) != 0 {
			s.stop(fmt.Errorf("pipewire: graph transport closed"))
			return
		}
		if pfd[0].Revents&unix.POLLIN == 0 {
			continue
		}
		if _, e = unix.Read(t.fd, v[:]); e != nil {
			if e == unix.EINTR || e == unix.EAGAIN {
				continue
			}
			s.stop(e)
			return
		}
		s.process(t)
	}
}
func (s *Stream) process(t *dataTransport) {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.closed:
		return
	default:
	}
	if t != s.transport || s.activation == nil {
		return
	}
	a := s.activation.data
	put32(a, 0, 2)
	binary.LittleEndian.PutUint64(a[40:], monotonicNS())
	put32(a, 4, binary.LittleEndian.Uint32(a[4:])&^2)
	var fr *Frame
	if s.io != nil {
		io := s.io.data
		st := int32(atomic.LoadUint32((*uint32)(unsafe.Pointer(&io[0]))))
		id := atomic.LoadUint32((*uint32)(unsafe.Pointer(&io[4])))
		if st == statusHaveData && uint64(id) < uint64(len(s.buffers)) {
			fr = s.frame(&s.buffers[id])
		}
		// The producer is signalled only after borrowed frame callback returns.
		if fr != nil && s.onFrame != nil {
			s.onFrame(fr)
		}
		put32(io, 0, statusNeedData)
	}
	put32(a, 8, 3)
	now := monotonicNS()
	put32(a, 0, 3)
	binary.LittleEndian.PutUint64(a[48:], now)
	for _, t := range s.targets {
		a := t.act.data
		if atomic.AddInt32((*int32)(unsafe.Pointer(&a[16])), -1) == 0 {
			put32(a, 0, 1)
			binary.LittleEndian.PutUint64(a[32:], now)
			var one [8]byte
			binary.LittleEndian.PutUint64(one[:], 1)
			_, _ = unix.Write(t.fd, one[:])
		}
	}
}

// frame describes buffer b as a Frame. s.mu must be held.
func (s *Stream) frame(b *buffer) *Frame {
	fr := &Frame{Width: s.width, Height: s.height, Format: s.format}
	if b.chunk != nil && len(b.data) > 0 && s.width > 0 && s.height > 0 {
		off := binary.LittleEndian.Uint32(b.chunk)
		if uint64(off) >= uint64(len(b.data)) {
			return fr
		}
		size := min(binary.LittleEndian.Uint32(b.chunk[4:]), uint32(len(b.data))-off)
		stride := int(int32(binary.LittleEndian.Uint32(b.chunk[8:])))
		flags := binary.LittleEndian.Uint32(b.chunk[12:])
		if size > 0 && flags&chunkCorrupted == 0 && stride >= s.width*4 && uint64(size) >= uint64(stride)*uint64(s.height-1)+uint64(s.width)*4 {
			fr.Data = b.data[off : off+size]
			fr.Stride = stride
		}
	}
	if h := b.metas[metaHeader]; len(h) >= 4 && binary.LittleEndian.Uint32(h)&headerCorrupted != 0 {
		fr.Data = nil
	}
	if d := b.metas[metaVideoDamage]; d != nil && fr.Data != nil {
		for o := 0; o+16 <= len(d); o += 16 {
			x, y := int(int32(binary.LittleEndian.Uint32(d[o:]))), int(int32(binary.LittleEndian.Uint32(d[o+4:])))
			w, h := int(binary.LittleEndian.Uint32(d[o+8:])), int(binary.LittleEndian.Uint32(d[o+12:]))
			if w == 0 || h == 0 {
				break
			}
			fr.Damage = append(fr.Damage, image.Rect(x, y, x+w, y+h))
		}
	}
	if c := b.metas[metaCursor]; len(c) >= 28 {
		fr.Cursor = parseCursor(c)
	}
	s.frames++
	return fr
}

func parseCursor(c []byte) *Cursor {
	id := binary.LittleEndian.Uint32(c)
	if id == 0 {
		return nil // no cursor information in this frame
	}
	i32 := func(o int) int { return int(int32(binary.LittleEndian.Uint32(c[o:]))) }
	cur := &Cursor{Visible: true, X: i32(8), Y: i32(12), HotX: i32(16), HotY: i32(20)}
	bo := int(binary.LittleEndian.Uint32(c[24:]))
	if bo == 0 || bo+20 > len(c) {
		return cur
	}
	bm := c[bo:]
	format := binary.LittleEndian.Uint32(bm)
	w, h := int(binary.LittleEndian.Uint32(bm[4:])), int(binary.LittleEndian.Uint32(bm[8:]))
	stride, po := int(int32(binary.LittleEndian.Uint32(bm[12:]))), int(binary.LittleEndian.Uint32(bm[16:]))
	if format == 0 {
		return cur // no new bitmap
	}
	if po == 0 || w == 0 || h == 0 {
		cur.Visible = false
		return cur
	}
	if (format != FormatRGBx && format != FormatRGBA && format != FormatBGRx && format != FormatBGRA) || w < 1 || h < 1 || w > 512 || h > 512 || stride < w*4 || po < 20 || uint64(po)+uint64(stride)*uint64(h-1)+uint64(w)*4 > uint64(len(bm)) {
		return cur
	}
	out := make([]byte, w*h*4)
	for y := range h {
		row := bm[po+y*stride : po+y*stride+w*4]
		copy(out[y*w*4:], row)
	}
	if format == FormatRGBA || format == FormatRGBx {
		for i := 0; i < len(out); i += 4 {
			out[i], out[i+2] = out[i+2], out[i]
		}
	}
	if format == FormatRGBx || format == FormatBGRx {
		for i := 3; i < len(out); i += 4 {
			out[i] = 255
		}
	}
	cur.Bitmap, cur.Width, cur.Height = out, w, h
	return cur
}

// WaitDone blocks until all native mappings and owned FDs have been released.
func (s *Stream) WaitDone(ctx context.Context) error {
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
