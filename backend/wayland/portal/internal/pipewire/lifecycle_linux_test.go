//go:build linux && !android

package pipewire

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func socketFixture(t *testing.T, cb func(*Frame)) (*Stream, *conn) {
	t.Helper()
	p, e := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if e != nil {
		t.Fatal(e)
	}
	peer, e := fromFD(p[0])
	if e != nil {
		unix.Close(p[1])
		t.Fatal(e)
	}
	// The local fixture drives real native PipeWire wire events over SCM_RIGHTS,
	// and drains the client's setup requests. No real desktop or daemon socket.
	go io.Copy(io.Discard, peer.uc)
	stream, e := ConnectVideoFD(p[1], 77, cb)
	if e != nil {
		peer.uc.Close()
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = stream.Close(); _ = peer.uc.Close() })
	return stream, peer
}
func shm(t *testing.T, size int) (int, []byte) {
	t.Helper()
	fd, e := unix.MemfdCreate("godesktop-pw-lifetime-test", unix.MFD_CLOEXEC)
	if e != nil {
		t.Fatal(e)
	}
	if e = unix.Ftruncate(fd, int64(size)); e != nil {
		unix.Close(fd)
		t.Fatal(e)
	}
	pix, e := unix.Mmap(fd, 0, size, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if e != nil {
		unix.Close(fd)
		t.Fatal(e)
	}
	t.Cleanup(func() { unix.Munmap(pix); unix.Close(fd) })
	return fd, pix
}
func eventfd(t *testing.T) int {
	t.Helper()
	fd, e := unix.Eventfd(0, unix.EFD_CLOEXEC|unix.EFD_NONBLOCK)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { unix.Close(fd) })
	return fd
}
func send(t *testing.T, c *conn, id, op uint32, fds []int, f func(*builder)) {
	t.Helper()
	if e := c.send(id, op, fds, f); e != nil {
		t.Fatal(e)
	}
}
func addMem(t *testing.T, c *conn, id uint32, fd int) {
	send(t, c, coreID, evCoreAddMem, []int{fd}, func(w *builder) { w.int(int32(id)); w.int(dataMemFd); w.fd(0) })
}
func graph(t *testing.T, s *Stream, c *conn) ([]byte, int, []byte, int) {
	t.Helper()
	// Shared transport activation, graph IO, buffer metadata/chunk and pixels.
	fd, m := shm(t, 8192)
	addMem(t, c, 5, fd)
	pf, pix := shm(t, 4096)
	addMem(t, c, 6, pf)
	for i := 0; i < 16; i += 4 {
		copy(pix[i:], []byte{5, 6, 7, 255})
	}
	read, w := eventfd(t), eventfd(t)
	send(t, c, nodeID, evTransport, []int{read, w}, func(w *builder) { w.fd(0); w.fd(1); w.int(5); w.int(0); w.int(activationSz) })
	send(t, c, nodeID, evPortSetParam, nil, func(w *builder) {
		w.int(0)
		w.int(0)
		w.int(paramFormat)
		w.int(0)
		w.openObject(objFormat, paramFormat)
		w.prop(keyVideoFormat, 0)
		w.id(FormatBGRA)
		w.prop(keyVideoSize, 0)
		w.rect(2, 2)
		w.close()
	})
	// buffer chunk: offset, valid size, stride, flags.
	chunk := m[4096:4112]
	binary.LittleEndian.PutUint32(chunk[4:], 16)
	binary.LittleEndian.PutUint32(chunk[8:], 8)
	send(t, c, nodeID, evPortUseBuffers, nil, func(w *builder) {
		for range 4 {
			w.int(0)
		}
		w.int(1)
		w.int(5)
		w.int(4096)
		w.int(128)
		w.int(0)
		w.int(1)
		w.int(dataMemID)
		w.int(6)
		w.int(0)
		w.int(0)
		w.int(4096)
	})
	send(t, c, nodeID, evPortSetIO, nil, func(w *builder) {
		w.int(0)
		w.int(0)
		w.int(0)
		w.int(ioBuffers)
		w.int(5)
		w.int(3072)
		w.int(8)
	})
	targetfd := eventfd(t)
	// Target activation lives in a second mapping. Install twice to exercise
	// duplicate target replacement, then remove/reinstall.
	tf, tm := shm(t, 4096)
	addMem(t, c, 7, tf)
	target := func(memID uint32) {
		send(t, c, nodeID, evSetActivation, []int{targetfd}, func(w *builder) { w.int(99); w.fd(0); w.int(int32(memID)); w.int(0); w.int(activationSz) })
	}
	target(7)
	target(7)
	target(invalidID)
	target(7)
	send(t, c, coreID, evCoreBoundProps, nil, func(w *builder) { w.int(nodeID); w.int(124) })
	await(t, s, func(s *Stream) bool {
		return s.self == 124 && len(s.targets) == 1 && s.io != nil && len(s.buffers) == 1 && s.transport != nil
	})
	return m, read, tm, targetfd
}
func await(t *testing.T, s *Stream, check func(*Stream) bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if e := s.Err(); e != nil {
			t.Fatal(e)
		}
		s.mu.Lock()
		ok := check(s)
		s.mu.Unlock()
		if ok {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("timeout waiting for native graph state")
}
func kick(t *testing.T, m []byte, fd int) {
	t.Helper()
	binary.LittleEndian.PutUint32(m[3072:], statusHaveData)
	binary.LittleEndian.PutUint32(m[3076:], 0)
	var word [8]byte
	binary.LittleEndian.PutUint64(word[:], 1)
	if _, e := unix.Write(fd, word[:]); e != nil {
		t.Fatal(e)
	}
}
func ownedMappings(t *testing.T) (fds, maps int) {
	t.Helper()
	entries, e := os.ReadDir("/proc/self/fd")
	if e != nil {
		t.Fatal(e)
	}
	for _, entry := range entries {
		p, e := os.Readlink("/proc/self/fd/" + entry.Name())
		if e == nil && (strings.Contains(p, "godesktop-pw-lifetime-test") || strings.Contains(p, "anon_inode:[eventfd]")) {
			fds++
		}
	}
	b, e := os.ReadFile("/proc/self/maps")
	if e != nil {
		t.Fatal(e)
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.Contains(line, "godesktop-pw-lifetime-test") {
			maps++
		}
	}
	return
}
func TestRepeatedNativeResourceLifecycle(t *testing.T) {
	initialFD, initialMap := ownedMappings(t)
	for i := 0; i < 12; i++ {
		t.Run(fmt.Sprintf("session_%02d", i), func(t *testing.T) {
			frames := make(chan []byte, 4)
			s, c := socketFixture(t, func(f *Frame) {
				if f != nil && f.Data != nil {
					frames <- append([]byte(nil), f.Data...)
				}
			})
			m, fd, target, targetfd := graph(t, s, c)
			binary.LittleEndian.PutUint32(target[16:], 1)
			kick(t, m, fd)
			select {
			case p := <-frames:
				if !bytes.Equal(p, bytes.Repeat([]byte{5, 6, 7, 255}, 4)) {
					t.Fatal(p)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("no graph callback")
			}
			// A real driver eventfd must be triggered after the borrowed callback.
			p := []unix.PollFd{{Fd: int32(targetfd), Events: unix.POLLIN}}
			if n, e := unix.Poll(p, 1000); e != nil || n != 1 {
				t.Fatal(n, e)
			}
			// Replace IO mapping repeatedly; ensure live accounting does not grow.
			s.mu.Lock()
			baseline := s.mappedBytes
			s.mu.Unlock()
			for range 10 {
				send(t, c, nodeID, evPortSetIO, nil, func(w *builder) {
					w.int(0)
					w.int(0)
					w.int(0)
					w.int(ioBuffers)
					w.int(5)
					w.int(3072)
					w.int(8)
				})
			}
			send(t, c, coreID, evCoreBoundProps, nil, func(w *builder) { w.int(nodeID); w.int(123) })
			await(t, s, func(s *Stream) bool { return s.self == 123 })
			s.mu.Lock()
			if s.mappedBytes != baseline {
				t.Errorf("mapping grew %d→%d", baseline, s.mappedBytes)
			}
			s.mu.Unlock()
			if e := s.Close(); e != nil {
				t.Fatal(e)
			}
			s.mu.Lock()
			if s.mappedBytes != 0 || len(s.mems) != 0 || len(s.targets) != 0 || len(s.buffers) != 0 || s.transport != nil || s.io != nil || s.activation != nil {
				t.Errorf("resources remained mapped after Close")
			}
			s.mu.Unlock()
			_ = s.Close()
		})
	}
	fd, mp := ownedMappings(t)
	if fd != initialFD || mp != initialMap {
		t.Fatalf("session descriptor/mapping leak: fd %d→%d, maps %d→%d", initialFD, fd, initialMap, mp)
	}
	t.Logf("12 actual SCM_RIGHTS+memfd+eventfd sessions: fd %d→%d, map %d→%d", initialFD, fd, initialMap, mp)
}
func TestCloseWaitsForBorrowedFrame(t *testing.T) {
	entered, leave := make(chan struct{}), make(chan struct{})
	s, c := socketFixture(t, func(f *Frame) { close(entered); <-leave })
	m, fd, _, _ := graph(t, s, c)
	kick(t, m, fd)
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("callback missing")
	}
	done := make(chan struct{})
	go func() { s.Close(); close(done) }()
	select {
	case <-done:
		t.Fatal("Close returned before callback lease")
	case <-time.After(40 * time.Millisecond):
	}
	close(leave)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Close did not finish")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.mappedBytes != 0 {
		t.Fatal("mapping not released")
	}
}
func TestMalformedMappingReleasesTransferredFD(t *testing.T) {
	s, c := socketFixture(t, nil)
	fd, _ := shm(t, 4096)
	addMem(t, c, 2, fd)
	read, w := eventfd(t), eventfd(t)
	send(t, c, nodeID, evTransport, []int{read, w}, func(w *builder) { w.fd(0); w.fd(1); w.int(2); w.int(4000); w.int(activationSz) })
	select {
	case <-s.Done():
	case <-time.After(time.Second):
		t.Fatal("malformed graph not stopped")
	}
	if s.Err() == nil {
		t.Fatal("missing failure")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.mappedBytes != 0 || len(s.mems) != 0 {
		t.Fatal("malformed graph resources remained")
	}
}

var _ net.Conn = (*net.UnixConn)(nil)
