package engine

import (
	"context"
	"image"
	"sync"

	"github.com/VaalaCat/go-desktop/frame"
)

const viewportCacheBytes = 16 << 20
const viewportCacheEntries = 8

type viewportCacheEntry struct {
	sequence uint64
	bytes    int
	done     chan struct{}
	pixels   frame.PixelReader
	err      error
}

type viewportCacheKey struct {
	output  image.Point
	content image.Rectangle
}

// A concurrent render joins only an identical source sequence and mapping.
// A fitted and a scaled view can have the same size but different padding.
type viewportCache struct {
	mu      sync.Mutex
	entries map[viewportCacheKey]*viewportCacheEntry
	bytes   int
	closed  bool
}

func (c *viewportCache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	c.entries = nil
	c.bytes = 0
}
func (c *viewportCache) render(ctx context.Context, v *frame.Viewport, f frame.PixelFrame) (frame.PixelReader, error) {
	if v.Source == v.Output {
		return f.Buffer, nil
	}
	n := v.Output.X * v.Output.Y * 4
	if n > viewportCacheBytes {
		return v.Render(f.Buffer)
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, ErrClosed
	}
	if c.entries == nil {
		c.entries = make(map[viewportCacheKey]*viewportCacheEntry)
	}
	key := viewportCacheKey{v.Output, v.Content}
	if prior := c.entries[key]; prior != nil {
		if prior.sequence == f.Sequence {
			c.mu.Unlock()
			select {
			case <-prior.done:
				return prior.pixels, prior.err
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if prior.sequence > f.Sequence {
			c.mu.Unlock()
			return v.Render(f.Buffer)
		}
		delete(c.entries, key)
		c.bytes -= prior.bytes
	}
	// Prefer removing the oldest observed source sequence; no output is
	// invalidated because views and in-flight sends own their immutable refs.
	for c.bytes+n > viewportCacheBytes || len(c.entries) >= viewportCacheEntries {
		var oldestKey viewportCacheKey
		var old *viewportCacheEntry
		for k, e := range c.entries {
			if old == nil || e.sequence < old.sequence {
				old, oldestKey = e, k
			}
		}
		delete(c.entries, oldestKey)
		c.bytes -= old.bytes
	}
	e := &viewportCacheEntry{sequence: f.Sequence, bytes: n, done: make(chan struct{})}
	c.entries[key] = e
	c.bytes += n
	c.mu.Unlock()
	e.pixels, e.err = v.Render(f.Buffer)
	close(e.done)
	if e.err != nil {
		c.mu.Lock()
		if c.entries[key] == e {
			delete(c.entries, key)
			c.bytes -= n
		}
		c.mu.Unlock()
	}
	return e.pixels, e.err
}
