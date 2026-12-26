package session

import (
	"context"
	"sync"

	"github.com/VaalaCat/go-desktop/frame"
)

const (
	defaultExactCacheBytes = 16 << 20
	maxExactCacheBytes     = 64 << 20
	maxExactCacheEntries   = 8
)

// ExactFrameCache optionally shares independently decodable full exact packets
// between Server instances using the same immutable source. It never shares
// per-connection deltas, acknowledgments, anchors, codec state or a transport.
// The host owns the cache and should scope it to the authorized target. Its
// bounded entries retain compressed bytes only, not source pixel storage.
type ExactFrameCache struct {
	mu                     sync.Mutex
	limit, bytes           int
	entries                map[exactCacheKey]*exactCacheEntry
	clock                  uint64
	hits, misses, bypasses uint64
}
type exactCacheKey struct {
	identity                                      frame.ReaderIdentity
	generation, sequence                          uint64
	width, height, maxPixels, maxPayload, workers int
	flags                                         uint16
}
type exactCacheEntry struct {
	done    chan struct{}
	payload []byte
	err     error
	bytes   int
	used    uint64
	ready   bool
}

// NewExactFrameCache creates a small opt-in cache. Zero chooses 16 MiB, the
// maximum is 64 MiB. Eight entries at most, including in-flight reservations.
// Oversized or unavailable entries use the ordinary independent encoder.
func NewExactFrameCache(maxBytes int) *ExactFrameCache {
	if maxBytes <= 0 {
		maxBytes = defaultExactCacheBytes
	}
	return &ExactFrameCache{limit: min(maxBytes, maxExactCacheBytes), entries: make(map[exactCacheKey]*exactCacheEntry)}
}

// ExactCacheStats reports the shared packet cache, separate from actual
// per-peer encoder instrumentation. Bytes includes in-flight reservations.
type ExactCacheStats struct {
	Hits, Misses, Bypasses uint64
	Entries, Bytes         int
}

func (c *ExactFrameCache) Stats() ExactCacheStats {
	if c == nil {
		return ExactCacheStats{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return ExactCacheStats{c.hits, c.misses, c.bypasses, len(c.entries), c.bytes}
}

// Clear retires retained entries without invalidating replies already in use.
// In-flight encodes may finish for their current waiters but are not readded.
func (c *ExactFrameCache) Clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.entries)
	c.bytes = 0
}

func fullKey(e FrameEncoder, f frame.PixelFrame) (exactCacheKey, bool) {
	if f.Buffer == nil || e.OnStats != nil {
		return exactCacheKey{}, false
	}
	id, ok := frame.Identity(f.Buffer)
	if !ok {
		return exactCacheKey{}, false
	}
	mp, ml := frameLimits(e.MaxPixels, e.MaxPayload)
	b := f.Buffer.Bounds()
	if err := f.Buffer.Validate(mp); err != nil || b.Min.X != 0 || b.Min.Y != 0 || b.Dx() <= 0 || b.Dy() <= 0 {
		return exactCacheKey{}, false
	}
	var flags uint16
	for i, on := range []bool{e.EnableGradient, e.EnableCopy, e.EnableFill, e.EnableSparse, e.EnableSparseRuns, e.EnablePalette, e.EnableRankPalette, e.EnableTextAtlas, e.EnableResidualANS, e.EnableTemporalANS, e.EnableAnchorSpans} {
		if on {
			flags |= 1 << i
		}
	}
	return exactCacheKey{id, f.Generation, f.Sequence, b.Dx(), b.Dy(), mp, ml, e.Workers, flags}, true
}

// Evict only completed entries. In-flight frames never block unrelated
// viewers: if admission is exhausted, the normal per-peer encoder runs.
func (c *ExactFrameCache) room(n, entries int) bool {
	if n > c.limit {
		return false
	}
	for c.bytes+n > c.limit || len(c.entries)+entries > maxExactCacheEntries {
		var key exactCacheKey
		var old *exactCacheEntry
		for k, e := range c.entries {
			if e.ready && (old == nil || e.used < old.used) {
				key, old = k, e
			}
		}
		if old == nil {
			return false
		}
		delete(c.entries, key)
		c.bytes -= old.bytes
	}
	return true
}
func (c *ExactFrameCache) encode(ctx context.Context, dst []byte, e FrameEncoder, f frame.PixelFrame) ([]byte, error) {
	if c == nil {
		return e.EncodeInto(dst, f, 0)
	}
	k, ok := fullKey(e, f)
	c.mu.Lock()
	if !ok || c.limit <= 0 {
		c.bypasses++
		c.mu.Unlock()
		return e.EncodeInto(dst, f, 0)
	}
	c.clock++
	if hit := c.entries[k]; hit != nil {
		hit.used = c.clock
		c.hits++
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-hit.done:
		}
		if hit.err != nil {
			return nil, hit.err
		}
		if hit.payload == nil {
			return e.EncodeInto(dst, f, 0)
		}
		return append(dst[:0], hit.payload...), nil
	}
	// Full exact packet uses raw pixels plus bounded rectangle/envelope
	// overhead. Reserve conservatively; only actual compressed capacity
	// is charged after completion. Payload may exceed this estimate, in
	// which case re-admit or retire. No source reader survives in the key.
	reserve := int(min(int64(k.maxPayload), int64(k.width)*int64(k.height)*4+8192))
	if !c.room(reserve, 1) {
		c.bypasses++
		c.mu.Unlock()
		return e.EncodeInto(dst, f, 0)
	}
	work := &exactCacheEntry{done: make(chan struct{}), bytes: reserve, used: c.clock}
	c.entries[k] = work
	c.bytes += reserve
	c.misses++
	c.mu.Unlock()
	body, err := e.EncodeInto(dst, f, 0)
	// First caller owns its scratch; followers never borrow it directly.
	if err == nil && len(body) <= c.limit {
		work.payload = make([]byte, len(body))
		copy(work.payload, body)
	}
	work.err = err
	c.mu.Lock()
	if c.entries[k] == work {
		delete(c.entries, k)
		c.bytes -= reserve
		if work.payload != nil && c.room(cap(work.payload), 1) {
			work.bytes = cap(work.payload)
			work.ready = true
			c.entries[k] = work
			c.bytes += work.bytes
		}
	}
	close(work.done)
	c.mu.Unlock()
	return body, err
}
