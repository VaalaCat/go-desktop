// Package memory supplies a deterministic in-memory desktop for tests/demos.
// It does not create an OS display or inject input into the physical desktop.
package memory

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

type Desktop struct {
	mu      sync.Mutex
	current frame.Frame
	changed chan struct{}
	closed  bool
	events  chan desktop.Event
	done    chan struct{}
}

// New copies caller pixels; NewOwned instead takes ownership of an already
// allocated, immutable buffer on success. Never mutate it after transfer.
func New(b *frame.Buffer) (*Desktop, error) {
	if e := b.Validate(frame.DefaultMaxPixels); e != nil {
		return nil, e
	}
	return NewOwned(b.Clone())
}
func NewOwned(b *frame.Buffer) (*Desktop, error) {
	if e := b.Validate(frame.DefaultMaxPixels); e != nil {
		return nil, e
	}
	return &Desktop{current: frame.Frame{Buffer: b, Sequence: 1, Time: time.Now()}, changed: make(chan struct{}), events: make(chan desktop.Event, 128), done: make(chan struct{})}, nil
}

// Publish copies a borrowed buffer for backwards compatibility.
func (d *Desktop) Publish(b *frame.Buffer) error {
	if e := b.Validate(frame.DefaultMaxPixels); e != nil {
		return e
	}
	return d.PublishOwned(b.Clone())
}

// PublishOwned transfers an immutable buffer to the source on success. Old
// snapshots remain valid; unlike Publish, this does not copy pixels again.
func (d *Desktop) PublishOwned(b *frame.Buffer) error {
	if e := b.Validate(frame.DefaultMaxPixels); e != nil {
		return e
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return errors.New("memory: closed")
	}
	d.current = frame.Frame{Buffer: b, Sequence: d.current.Sequence + 1, Time: time.Now()}
	close(d.changed)
	d.changed = make(chan struct{})
	return nil
}
func (d *Desktop) Snapshot(ctx context.Context) (frame.Frame, <-chan struct{}, error) {
	if err := ctx.Err(); err != nil {
		return frame.Frame{}, nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return frame.Frame{}, nil, errors.New("memory: closed")
	}
	return d.current, d.changed, nil
}
func (d *Desktop) Input(ctx context.Context, e desktop.Event) error {
	select {
	case <-d.done:
		return errors.New("memory: closed")
	default:
	}
	select {
	case <-d.done:
		return errors.New("memory: closed")
	case d.events <- e:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (d *Desktop) Events() <-chan desktop.Event { return d.events }
func (d *Desktop) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.closed {
		d.closed = true
		close(d.done)
		close(d.changed)
	}
	return nil
}

var _ desktop.Desktop = (*Desktop)(nil)
var _ desktop.InputSink = (*Desktop)(nil)
