// Package queue bridges a caller-owned, event-driven transport to Go's
// blocking RFB stream API. Feed and Drain never block and report accepted /
// produced bytes; the host must retain any unaccepted bytes and retry after
// space becomes available. No socket, UI or scheduler is owned by the host ABI.
package queue

import (
	"errors"
	"io"
	"sync"

	"github.com/VaalaCat/go-desktop/internal/hostwake"
)

var ErrFull = errors.New("queue: backpressure, retry unaccepted bytes")

const DefaultCapacity = 256 * 1024
const MaxCapacity = 16 * 1024 * 1024

type ring struct {
	buf     []byte
	head, n int
}

func (r *ring) write(p []byte) int {
	n := min(len(p), len(r.buf)-r.n)
	if n == 0 {
		return 0
	}
	end := (r.head + r.n) % len(r.buf)
	k := copy(r.buf[end:], p[:n])
	copy(r.buf, p[k:n])
	r.n += n
	return n
}
func (r *ring) read(p []byte) int {
	n := min(len(p), r.n)
	if n == 0 {
		return 0
	}
	k := copy(p[:n], r.buf[r.head:])
	copy(p[k:n], r.buf[:n-k])
	r.head = (r.head + n) % len(r.buf)
	r.n -= n
	return n
}

// State and Changed are observed under the same lock; a host can wait for a
// transition without polling on native Go, or poll from a WASM event loop.
type State struct {
	InputFree, OutputReady int
	InputEnded, Closed     bool
}
type Stream struct {
	mu                 sync.Mutex
	in, out            ring
	inputEnded, closed bool
	changed            chan struct{}
	hostWake           chan<- struct{}
}

func New(capacity int) (*Stream, error) {
	if capacity == 0 {
		capacity = DefaultCapacity
	}
	if capacity < 1 || capacity > MaxCapacity {
		return nil, errors.New("queue: invalid capacity")
	}
	return &Stream{in: ring{buf: make([]byte, capacity)}, out: ring{buf: make([]byte, capacity)}}, nil
}

// SetHostWake sets the nonblocking notification for protocol-side reads and writes.
// The receiver must leave the channel open while it is attached.
func (s *Stream) SetHostWake(wake chan<- struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hostWake = wake
}

// Allocate a waiter only for a blocked Go reader/writer or an actual host
// observer. A successful feed/drain after no waiter is allocation-free.
func (s *Stream) notify() {
	if s.changed != nil {
		close(s.changed)
		s.changed = nil
	}
}
func (s *Stream) waitLocked() chan struct{} {
	if s.changed == nil {
		s.changed = make(chan struct{})
	}
	return s.changed
}
func (s *Stream) snapshotLocked() State {
	return State{InputFree: len(s.in.buf) - s.in.n, OutputReady: s.out.n, InputEnded: s.inputEnded, Closed: s.closed}
}

// StateSnapshot is the non-subscribing variant for polling foreign runtimes.
func (s *Stream) StateSnapshot() State { s.mu.Lock(); defer s.mu.Unlock(); return s.snapshotLocked() }
func (s *Stream) State() (State, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshotLocked(), s.waitLocked()
}

// Feed copies at most the available capacity. If n<len(p), return ErrFull;
// the host must retry p[n:]. This method never waits for the Go reader.
func (s *Stream) Feed(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.inputEnded {
		return 0, io.ErrClosedPipe
	}
	n := s.in.write(p)
	if n > 0 {
		s.notify()
	}
	if n < len(p) {
		return n, ErrFull
	}
	return n, nil
}

// Drain copies already-emitted wire bytes, including bytes buffered at Close.
func (s *Stream) Drain(p []byte) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.out.read(p)
	if n > 0 {
		s.notify()
	}
	return n
}
func (s *Stream) EndInput() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.inputEnded {
		s.inputEnded = true
		s.notify()
	}
}
func (s *Stream) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return 0, io.ErrClosedPipe
		}
		if n := s.in.read(p); n > 0 {
			s.notify()
			hostwake.Signal(s.hostWake)
			s.mu.Unlock()
			return n, nil
		}
		if s.inputEnded {
			s.mu.Unlock()
			return 0, io.EOF
		}
		ch := s.waitLocked()
		s.mu.Unlock()
		<-ch
	}
}

// Write follows io.Writer semantics: blocks inside the Go protocol when the
// host has not drained the bounded outbound queue. The host never blocks.
func (s *Stream) Write(p []byte) (int, error) {
	written := 0
	for written < len(p) {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return written, io.ErrClosedPipe
		}
		n := s.out.write(p[written:])
		if n > 0 {
			written += n
			s.notify()
			hostwake.Signal(s.hostWake)
			s.mu.Unlock()
			continue
		}
		ch := s.waitLocked()
		s.mu.Unlock()
		<-ch
	}
	return written, nil
}
func (s *Stream) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.closed = true
		s.notify()
	}
	return nil
}

var _ io.ReadWriteCloser = (*Stream)(nil)
