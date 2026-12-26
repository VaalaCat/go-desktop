// Package cursor provides optional lazy native-cursor sampling. A platform
// owns shape conversion and cursor-free capture; this package only schedules
// snapshots and shares immutable shape state between consumers.
package cursor

import (
	"context"
	"sync"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
)

type Sampler func() (desktop.Cursor, error)

type Poller struct {
	mu              sync.Mutex
	sample          Sampler
	latest          desktop.Cursor
	ch              chan struct{}
	stop            chan struct{}
	done            chan struct{}
	started, closed bool
}

func New(sample Sampler) *Poller {
	return &Poller{sample: sample, ch: make(chan struct{}), stop: make(chan struct{}), done: make(chan struct{})}
}

// Snapshot starts a single polling loop on first use. It never copies a
// desktop image and does not poll at all if no cursor consumer opens it.
func (p *Poller) Snapshot(ctx context.Context) (desktop.Cursor, <-chan struct{}, error) {
	if e := ctx.Err(); e != nil {
		return desktop.Cursor{}, nil, e
	}
	if p == nil {
		return desktop.Cursor{}, nil, desktop.ErrCursorUnavailable
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return desktop.Cursor{}, nil, desktop.ErrCursorUnavailable
	}
	if !p.started {
		v, e := p.sample()
		if e != nil {
			return desktop.Cursor{}, nil, e
		}
		if e = v.Validate(); e != nil {
			return desktop.Cursor{}, nil, e
		}
		p.latest = v
		p.started = true
		go p.run()
	}
	return p.latest, p.ch, nil
}
func (p *Poller) run() {
	defer close(p.done)
	t := time.NewTicker(time.Second / 30)
	defer t.Stop()
	for {
		select {
		case <-p.stop:
			return
		case <-t.C:
			v, e := p.sample()
			if e != nil || v.Validate() != nil {
				v = desktop.Cursor{}
			}
			p.mu.Lock()
			if !p.closed && v != p.latest {
				p.latest = v
				close(p.ch)
				p.ch = make(chan struct{})
			}
			p.mu.Unlock()
		}
	}
}
func (p *Poller) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	if !p.closed {
		p.closed = true
		close(p.stop)
		close(p.ch)
	}
	started := p.started
	p.mu.Unlock()
	if started {
		<-p.done
	}
}
