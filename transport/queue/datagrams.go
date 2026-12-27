package queue

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/VaalaCat/go-desktop/internal/hostwake"
)

const (
	MaxDatagramCapacity = 256 << 10
	MaxDatagramSize     = MaxDatagramCapacity
	MinDatagramCapacity = 256
	// The host still owns actual network congestion and admission. This
	// residence limit prevents draining a backlog of already stale previews.
	datagramMaxAge = 100 * time.Millisecond
)

type datagram struct {
	data []byte
	at   time.Time
}
type packetQueue struct {
	packets []datagram
	bytes   int
}

func (q *packetQueue) pop() datagram {
	p := q.packets[0]
	q.packets[0] = datagram{}
	q.packets = q.packets[1:]
	q.bytes -= len(p.data)
	return p
}
func (q *packetQueue) expire(now time.Time) {
	for len(q.packets) > 0 && now.Sub(q.packets[0].at) >= datagramMaxAge {
		q.pop()
	}
}
func (q *packetQueue) push(p []byte, now time.Time) {
	copyData := append([]byte(nil), p...)
	q.packets = append(q.packets, datagram{copyData, now})
	q.bytes += len(copyData)
}

// Datagrams bridges discrete best-effort messages without ever treating
// them as stream bytes. Feed/TrySend admit whole datagrams only; Drain
// preserves boundaries. The bounded, expiring queues do not implement a
// network congestion controller; the host chooses when to drain.
// Satisfies session.PreviewLane structurally.
type Datagrams struct {
	mu       sync.Mutex
	in, out  packetQueue
	capacity int
	closed   bool
	changed  chan struct{}
	hostWake chan<- struct{}
}

func NewDatagrams(capacity int) (*Datagrams, error) {
	if capacity < MinDatagramCapacity || capacity > MaxDatagramCapacity {
		return nil, errors.New("queue: invalid datagram capacity")
	}
	return &Datagrams{capacity: capacity}, nil
}

// SetHostWake sets the nonblocking notification for protocol-side sends and receives.
// The receiver must leave the channel open while it is attached.
func (d *Datagrams) SetHostWake(wake chan<- struct{}) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.hostWake = wake
}

func (d *Datagrams) MaxDatagramSize() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return 0
	}
	return d.capacity
}
func (d *Datagrams) notifyLocked() {
	if d.changed != nil {
		close(d.changed)
		d.changed = nil
	}
}
func (d *Datagrams) tryPush(q *packetQueue, p []byte) error {
	if d.closed {
		return io.ErrClosedPipe
	}
	if len(p) == 0 || len(p) > MaxDatagramSize {
		return errors.New("queue: invalid datagram size")
	}
	now := time.Now()
	q.expire(now)
	if len(p) > d.capacity-q.bytes || len(q.packets) >= 256 {
		return ErrFull
	}
	q.push(p, now)
	d.notifyLocked()
	return nil
}

// WaitSend waits for capacity for a full outbound message.
func (d *Datagrams) WaitSend(ctx context.Context) error {
	for {
		d.mu.Lock()
		if d.closed {
			d.mu.Unlock()
			return io.ErrClosedPipe
		}
		now := time.Now()
		d.out.expire(now)
		if len(d.out.packets) == 0 {
			d.mu.Unlock()
			return ctx.Err()
		}
		at := d.out.packets[0].at.Add(datagramMaxAge)
		if d.changed == nil {
			d.changed = make(chan struct{})
		}
		changed := d.changed
		d.mu.Unlock()
		timer := time.NewTimer(time.Until(at))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-changed:
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (d *Datagrams) TrySend(p []byte) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.tryPush(&d.out, p) != nil {
		return false
	}
	hostwake.Signal(d.hostWake)
	return true
}
func (d *Datagrams) Feed(p []byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if e := d.tryPush(&d.in, p); e != nil {
		return 0, e
	}
	return len(p), nil
}
func (d *Datagrams) Drain(dst []byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return 0, io.ErrClosedPipe
	}
	d.out.expire(time.Now())
	if len(d.out.packets) == 0 {
		return 0, nil
	}
	if len(dst) < len(d.out.packets[0].data) {
		return 0, io.ErrShortBuffer
	}
	n := copy(dst, d.out.pop().data)
	d.notifyLocked()
	return n, nil
}
func (d *Datagrams) Receive(ctx context.Context) ([]byte, error) {
	for {
		d.mu.Lock()
		if d.closed {
			d.mu.Unlock()
			return nil, io.ErrClosedPipe
		}
		if e := ctx.Err(); e != nil {
			d.mu.Unlock()
			return nil, e
		}
		d.in.expire(time.Now())
		if len(d.in.packets) > 0 {
			p := d.in.pop()
			d.notifyLocked()
			hostwake.Signal(d.hostWake)
			d.mu.Unlock()
			return p.data, nil
		}
		if d.changed == nil {
			d.changed = make(chan struct{})
		}
		ch := d.changed
		d.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// OutputReady is the length of the next datagram (not summed bytes).
// InputFree is the free byte budget, but admission also has a packet cap.
func (d *Datagrams) StateSnapshot() State {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return State{Closed: true, InputEnded: true}
	}
	now := time.Now()
	d.in.expire(now)
	d.out.expire(now)
	s := State{InputFree: d.capacity - d.in.bytes}
	if len(d.out.packets) > 0 {
		s.OutputReady = len(d.out.packets[0].data)
	}
	return s
}
func (d *Datagrams) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.closed {
		d.closed = true
		d.in = packetQueue{}
		d.out = packetQueue{}
		d.notifyLocked()
	}
	return nil
}
