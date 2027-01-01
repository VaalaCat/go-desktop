package session

import (
	"context"
	"sync"
)

// visualPause cancels only visual work. Reliable messages already being
// written must complete; Control, cursor and clipboard keep using the session.
type visualPause struct {
	mu      sync.Mutex
	parent  context.Context
	active  context.Context
	cancel  context.CancelFunc
	changed chan struct{}
	epoch   uint32
}

func newVisualPause(ctx context.Context) *visualPause {
	active, cancel := context.WithCancel(ctx)
	return &visualPause{parent: ctx, active: active, cancel: cancel, changed: make(chan struct{})}
}

func (p *visualPause) setPaused(paused bool) uint32 {
	p.mu.Lock()
	defer p.mu.Unlock()
	if paused == (p.active == nil) {
		return p.epoch
	}
	if paused {
		p.cancel()
		p.active = nil
	} else {
		p.active, p.cancel = context.WithCancel(p.parent)
		p.epoch++
	}
	close(p.changed)
	p.changed = make(chan struct{})
	return p.epoch
}

func (p *visualPause) wait() (context.Context, uint32, error) {
	for {
		p.mu.Lock()
		active, epoch, changed := p.active, p.epoch, p.changed
		p.mu.Unlock()
		if active != nil {
			return active, epoch, p.parent.Err()
		}
		select {
		case <-changed:
		case <-p.parent.Done():
			return nil, 0, p.parent.Err()
		}
	}
}
