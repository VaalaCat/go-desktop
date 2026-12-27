// Package hostwake coalesces protocol changes for foreign runtimes.
package hostwake

import "sync"

// Change owns one wake slot and at most one callback loop.
type Change struct {
	wake                      chan struct{}
	mu                        sync.Mutex
	fn                        func()
	running, finished, closed bool
}

func New() *Change                      { return &Change{wake: make(chan struct{}, 1)} }
func (c *Change) Wake() chan<- struct{} { return c.wake }

// Signal is safe with a nil channel and never executes host code.
func Signal(wake chan<- struct{}) {
	select {
	case wake <- struct{}{}:
	default:
	}
}

func (c *Change) OnChange(fn func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.fn = fn
	if fn != nil && !c.running {
		c.running = true
		go c.run()
	}
	Signal(c.wake)
}

// Finish delivers the terminal state before releasing the callback.
func (c *Change) Finish() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.finished && !c.closed {
		c.finished = true
		Signal(c.wake)
	}
}

// Close unregisters without waiting for a callback that may itself call Close.
func (c *Change) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed, c.fn = true, nil
	Signal(c.wake)
}

func (c *Change) run() {
	for range c.wake {
		c.mu.Lock()
		fn := c.fn
		if fn == nil {
			c.running = false
			c.mu.Unlock()
			return
		}
		if c.finished {
			c.fn = nil
		}
		c.mu.Unlock()
		fn()
		c.mu.Lock()
		if c.fn == nil {
			c.running = false
			c.mu.Unlock()
			return
		}
		c.mu.Unlock()
	}
}
