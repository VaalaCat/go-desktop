// Copyright (c) Tailscale Inc & contributors
// SPDX-License-Identifier: BSD-3-Clause
// go-desktop modifications: deterministic native resource lifecycle.

//go:build linux

package pipewire

import (
	"encoding/binary"
	"errors"
	"fmt"
	"golang.org/x/sys/unix"
)

const (
	maxMappings  uint64 = 1 << 30 // session mapping budget, cumulative live mappings
	maxMemBlocks        = 512
	maxBuffers          = 32
	maxTargets          = 128
)

func (s *Stream) stop(err error) {
	if err == nil {
		err = errors.New("pipewire: closed")
	}
	s.stopOnce.Do(func() { close(s.closed); s.c.fail(err) })
}
func (s *Stream) Close() error {
	// Close may be called by the session owner from any goroutine except the
	// synchronous borrowed-frame callback. That callback must return before
	// mappings are released; callbacks must never block waiting on Close.
	s.stop(nil)
	<-s.done
	return nil
}
func (s *Stream) Done() <-chan struct{} { return s.done }
func (s *Stream) Err() error {
	if e := s.c.Err(); e != nil {
		return e
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}
func (s *Stream) cleanup() {
	defer close(s.done)
	<-s.readDone // no more transport installs or received memory/FDs
	s.stopTransport()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.releaseBuffers(s.buffers)
	s.buffers = nil
	s.unmap(s.io)
	s.io = nil
	for id, t := range s.targets {
		s.releaseTarget(t)
		delete(s.targets, id)
	}
	for id, m := range s.mems {
		_ = unix.Close(m.fd)
		delete(s.mems, id)
	}
}
func (s *Stream) stopTransport() {
	s.mu.Lock()
	t := s.transport
	s.transport = nil
	s.mu.Unlock()
	if t != nil {
		var one [8]byte
		binary.LittleEndian.PutUint64(one[:], 1)
		_, _ = unix.Write(t.wake, one[:])
		<-t.done
		_ = unix.Close(t.wake)
	}
	s.mu.Lock()
	s.unmap(s.activation)
	s.activation = nil
	s.mu.Unlock()
}
func (s *Stream) mapRegion(id, offset, size uint32, prot int) (*mapping, error) {
	m, ok := s.mems[id]
	if !ok || m.typ != dataMemFd {
		return nil, fmt.Errorf("pipewire: unknown/unsupported memfd %d", id)
	}
	if size == 0 || uint64(size) > maxMappings {
		return nil, fmt.Errorf("pipewire: invalid mapping size %d", size)
	}
	// Actual page size varies on arm64. Bound file extents before mapping,
	// and track complete base slices for subsequent Munmap.
	page := uint64(unix.Getpagesize())
	start := uint64(offset) % page
	base := uint64(offset) - start
	extent := start + uint64(size)
	if extent+s.mappedBytes > maxMappings {
		return nil, fmt.Errorf("pipewire: mapping budget exceeded")
	}
	var st unix.Stat_t
	if e := unix.Fstat(m.fd, &st); e != nil {
		return nil, e
	}
	if st.Size < 0 || uint64(offset)+uint64(size) > uint64(st.Size) {
		return nil, fmt.Errorf("pipewire: mapping exceeds memfd")
	}
	b, e := unix.Mmap(m.fd, int64(base), int(extent), prot, unix.MAP_SHARED)
	if e != nil {
		return nil, e
	}
	s.mappedBytes += uint64(len(b))
	return &mapping{base: b, data: b[start:extent]}, nil
}
func (s *Stream) unmap(m *mapping) {
	if m == nil || m.base == nil {
		return
	}
	_ = unix.Munmap(m.base)
	s.mappedBytes -= uint64(len(m.base))
	m.base, m.data = nil, nil
}
func (s *Stream) releaseBuffers(bs []buffer) {
	for i := range bs {
		s.unmap(bs[i].pixels)
		s.unmap(bs[i].region)
	}
}
func (s *Stream) releaseTarget(t activationTarget) { _ = unix.Close(t.fd); s.unmap(t.act) }

func (s *Stream) handle(m *message) {
	f, e := m.body.fields()
	if e != nil {
		s.stop(e)
		return
	}
	arg := func(i int) uint32 {
		if i >= len(f) {
			return invalidID
		}
		v, e := f[i].asInt()
		if e != nil {
			return invalidID
		}
		return uint32(v)
	}
	fdAt := func(i int) int {
		if i >= len(f) {
			return -1
		}
		v, e := f[i].asLong()
		if e != nil || v < 0 || uint64(v) >= uint64(len(m.fds)) {
			return -1
		}
		fd := m.fds[v]
		m.fds[v] = -1
		return fd
	}
	switch m.id {
	case coreID:
		switch m.op {
		case evCorePing:
			e = s.c.send(coreID, corePong, nil, func(w *builder) { w.int(int32(arg(0))); w.int(int32(arg(1))) })
		case evCoreError:
			id, res := arg(0), int32(arg(2))
			msg := ""
			if len(f) > 3 {
				msg, _ = f[3].asString()
			}
			if id == nodeID || id == coreID {
				e = fmt.Errorf("pipewire server error %d: %d: %s", id, res, msg)
			}
		case evCoreAddMem:
			id, typ, fd := arg(0), arg(1), fdAt(2)
			if fd < 0 || id == invalidID {
				if fd >= 0 {
					_ = unix.Close(fd)
				}
				e = fmt.Errorf("pipewire: invalid memory advertisement")
				break
			}
			s.mu.Lock()
			if old, ok := s.mems[id]; ok {
				_ = unix.Close(old.fd)
			} else if len(s.mems) >= maxMemBlocks {
				_ = unix.Close(fd)
				e = fmt.Errorf("pipewire: too many memory blocks")
				s.mu.Unlock()
				break
			}
			s.mems[id] = memBlock{fd, typ}
			s.mu.Unlock()
		case evCoreRemoveMem:
			s.mu.Lock()
			id := arg(0)
			if m, ok := s.mems[id]; ok {
				_ = unix.Close(m.fd)
				delete(s.mems, id)
			}
			s.mu.Unlock()
		case evCoreBoundProps:
			if arg(0) == nodeID {
				s.mu.Lock()
				s.self = arg(1)
				s.mu.Unlock()
			}
		}
	case nodeID:
		e = s.handleNode(m.op, f, arg, fdAt)
	}
	if e != nil {
		s.stop(e)
	}
}
func (s *Stream) handleNode(op uint32, f []pod, arg func(int) uint32, fdAt func(int) int) error {
	switch op {
	case evTransport:
		r, w := fdAt(0), fdAt(1)
		if w >= 0 {
			_ = unix.Close(w)
		}
		if r < 0 {
			return fmt.Errorf("pipewire: missing graph read fd")
		}
		if e := unix.SetNonblock(r, true); e != nil {
			_ = unix.Close(r)
			return e
		}
		wake, e := unix.Eventfd(0, unix.EFD_CLOEXEC|unix.EFD_NONBLOCK)
		if e != nil {
			_ = unix.Close(r)
			return e
		}
		s.stopTransport()
		s.mu.Lock()
		act, e := s.mapRegion(arg(2), arg(3), arg(4), unix.PROT_READ|unix.PROT_WRITE)
		if e == nil && (len(act.data) < activationSz || arg(3)%8 != 0) {
			s.unmap(act)
			e = fmt.Errorf("pipewire: invalid activation layout")
		}
		if e != nil {
			s.mu.Unlock()
			_ = unix.Close(r)
			_ = unix.Close(wake)
			return e
		}
		t := &dataTransport{fd: r, wake: wake, done: make(chan struct{})}
		s.activation = act
		s.transport = t
		s.mu.Unlock()
		go s.dataLoop(t)
		return s.c.send(nodeID, cnSetActive, nil, func(w *builder) { w.boolean(true) })
	case evCommand:
		return nil
	case evPortSetParam:
		if arg(2) != paramFormat || len(f) < 5 {
			return nil
		}
		if e := s.setFormat(f[4]); e != nil {
			return e
		}
		return s.portUpdate()
	case evPortUseBuffers:
		return s.useBuffers(f)
	case evPortSetIO:
		if arg(3) != ioBuffers {
			return nil
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		id := arg(4)
		if id == invalidID {
			s.unmap(s.io)
			s.io = nil
			return nil
		}
		m, e := s.mapRegion(id, arg(5), arg(6), unix.PROT_READ|unix.PROT_WRITE)
		if e != nil {
			return e
		}
		if len(m.data) < 8 || arg(5)%4 != 0 {
			s.unmap(m)
			return fmt.Errorf("pipewire: invalid IO area")
		}
		s.unmap(s.io)
		s.io = m
	case evSetActivation:
		node, fd, id := arg(0), fdAt(1), arg(2)
		s.mu.Lock()
		defer s.mu.Unlock()
		if id == invalidID || node == s.self {
			if old, ok := s.targets[node]; ok {
				s.releaseTarget(old)
				delete(s.targets, node)
			}
			if fd >= 0 {
				_ = unix.Close(fd)
			}
			return nil
		}
		if fd < 0 || node == invalidID {
			if fd >= 0 {
				_ = unix.Close(fd)
			}
			return fmt.Errorf("pipewire: invalid activation target")
		}
		if e := unix.SetNonblock(fd, true); e != nil {
			_ = unix.Close(fd)
			return e
		}
		if _, ok := s.targets[node]; !ok && len(s.targets) >= maxTargets {
			_ = unix.Close(fd)
			return fmt.Errorf("pipewire: too many activation targets")
		}
		m, e := s.mapRegion(id, arg(3), arg(4), unix.PROT_READ|unix.PROT_WRITE)
		if e != nil {
			_ = unix.Close(fd)
			return e
		}
		if len(m.data) < activationSz || arg(3)%8 != 0 {
			s.unmap(m)
			_ = unix.Close(fd)
			return fmt.Errorf("pipewire: invalid target activation layout")
		}
		if old, ok := s.targets[node]; ok {
			s.releaseTarget(old)
		}
		s.targets[node] = activationTarget{fd: fd, act: m}
	}
	return nil
}
func (s *Stream) setFormat(p pod) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	oldW, oldH, oldF := s.width, s.height, s.format
	if p.typ != podObject {
		s.formatPOD = nil
		s.width, s.height, s.format = 0, 0, 0
		s.releaseBuffers(s.buffers)
		s.buffers = nil
		return nil
	}
	_, _, props, e := p.object()
	if e != nil {
		return e
	}
	var width, height int
	var format uint32
	for _, pr := range props {
		_, vals := pr.value.choiceValues()
		if len(vals) == 0 {
			continue
		}
		v := vals[0]
		switch pr.key {
		case keyVideoFormat:
			format = v.u32At(0)
		case keyVideoSize:
			width, height = int(v.u32At(0)), int(v.u32At(4))
		}
	}
	if width < 1 || height < 1 || width > 16384 || height > 16384 || uint64(width)*uint64(height) > 16*1024*1024 {
		return fmt.Errorf("pipewire: invalid negotiated dimensions")
	}
	switch format {
	case FormatRGBx, FormatBGRx, FormatRGBA, FormatBGRA:
	default:
		return fmt.Errorf("pipewire: unsupported negotiated format %d", format)
	}
	if oldW != width || oldH != height || oldF != format {
		s.releaseBuffers(s.buffers)
		s.buffers = nil
	}
	s.width, s.height, s.format = width, height, format
	var w builder
	w.header(uint32(len(p.body)), p.typ)
	w.b = append(w.b, p.body...)
	w.pad()
	s.formatPOD = w.b
	return nil
}
func (s *Stream) useBuffers(f []pod) error {
	i := 4
	next := func() (uint32, error) {
		if i >= len(f) {
			return 0, fmt.Errorf("pipewire: short buffer declaration")
		}
		v, e := f[i].asInt()
		i++
		return uint32(v), e
	}
	count, e := next()
	if e != nil {
		return e
	}
	if count > maxBuffers {
		return fmt.Errorf("pipewire: too many buffers")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Replace independently held mapping leases only after old callbacks have returned.
	s.releaseBuffers(s.buffers)
	s.buffers = nil
	pending := make([]buffer, 0, count)
	success := false
	defer func() {
		if !success {
			s.releaseBuffers(pending)
		}
	}()
	for j := uint32(0); j < count; j++ {
		id, e := next()
		if e != nil {
			return e
		}
		off, e := next()
		if e != nil {
			return e
		}
		size, e := next()
		if e != nil {
			return e
		}
		region, e := s.mapRegion(id, off, size, unix.PROT_READ|unix.PROT_WRITE)
		if e != nil {
			return e
		}
		pending = append(pending, buffer{metas: map[uint32][]byte{}, region: region})
		b := &pending[len(pending)-1]
		data := region.data
		nMetas, e := next()
		if e != nil {
			return e
		}
		if nMetas > 64 {
			return fmt.Errorf("pipewire: excessive buffer metadata")
		}
		pos := uint64(0)
		for k := uint32(0); k < nMetas; k++ {
			typ, e := next()
			if e != nil {
				return e
			}
			msize, e := next()
			if e != nil {
				return e
			}
			if pos+uint64(msize) > uint64(len(data)) {
				return fmt.Errorf("pipewire: short buffer metadata")
			}
			b.metas[typ] = data[pos : pos+uint64(msize)]
			pos += (uint64(msize) + 7) &^ 7
		}
		nDatas, e := next()
		if e != nil {
			return e
		}
		if nDatas != 1 {
			return fmt.Errorf("pipewire: expected packed single-plane RGB buffer")
		}
		dtype, e := next()
		if e != nil {
			return e
		}
		datum, e := next()
		if e != nil {
			return e
		}
		_, e = next()
		if e != nil {
			return e
		}
		mapoff, e := next()
		if e != nil {
			return e
		}
		maxsize, e := next()
		if e != nil {
			return e
		}
		if pos+16 > uint64(len(data)) {
			return fmt.Errorf("pipewire: short buffer chunk")
		}
		b.chunk = data[pos : pos+16]
		switch dtype {
		case dataMemID:
			m, e := s.mapRegion(datum, mapoff, maxsize, unix.PROT_READ)
			if e != nil {
				return e
			}
			b.pixels = m
			b.data = m.data
		case 1:
			if uint64(datum)+uint64(maxsize) > uint64(len(data)) {
				return fmt.Errorf("pipewire: invalid inline pixels")
			}
			b.data = data[datum : datum+maxsize]
		default:
			return fmt.Errorf("pipewire: unsupported buffer data type %d", dtype)
		}
	}
	s.buffers = pending
	success = true
	return nil
}
