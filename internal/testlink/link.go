// Package testlink implements a bounded, ordered byte-stream link for local
// integration tests. It is not a TCP congestion-control or packet-loss model.
package testlink

import (
	"context"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

const ChunkBytes = 4096
const QueueChunks = 16

// Profile is a per-direction serialization and propagation model. Delay is
// one-way and Jitter is a deterministic variation bounded by +/- Jitter.
// StallUntil temporarily pauses serialization. Zero rate is unlimited.
type Profile struct {
	BitsPerSecond int64
	Delay, Jitter time.Duration
	StallUntil    time.Time
	// LossPermille models independently lost 4KiB reliable-stream chunks
	// with retransmission delay and ordered delivery, not TCP congestion.
	LossPermille            uint16
	BurstEvery, BurstLength uint32        // first attempt of N consecutive chunks
	RetryDelay              time.Duration // default 2*Delay + 50ms
}

type Link struct {
	a, b, ar, br           net.Conn
	ctx                    context.Context
	cancel                 context.CancelFunc
	closeOnce              sync.Once
	workers                sync.WaitGroup
	down, up               atomic.Pointer[Profile]
	downBytes, upBytes     atomic.Int64
	downPeak, upPeak       atomic.Int64
	downRetries, upRetries atomic.Int64
}

// Pair returns the server and client endpoints. Down is server→client,
// up is client→server. Each direction has at most QueueChunks queued 4KiB
// segments plus one segment serializing and one being delivered.
func Pair(parent context.Context, down, up Profile) (net.Conn, net.Conn, *Link) {
	ctx, cancel := context.WithCancel(parent)
	a, ar := net.Pipe()
	b, br := net.Pipe()
	l := &Link{a: a, b: b, ar: ar, br: br, ctx: ctx, cancel: cancel}
	l.Set(down, up)
	l.workers.Add(5)
	go func() { defer l.workers.Done(); <-ctx.Done(); l.closeTransport() }()
	l.start(ar, br, &l.down, &l.downBytes, &l.downPeak, &l.downRetries)
	l.start(br, ar, &l.up, &l.upBytes, &l.upPeak, &l.upRetries)
	return a, b, l
}
func (l *Link) Set(down, up Profile)        { l.down.Store(&down); l.up.Store(&up) }
func (l *Link) Bytes() (down, up int64)     { return l.downBytes.Load(), l.upBytes.Load() }
func (l *Link) Retries() (down, up int64)   { return l.downRetries.Load(), l.upRetries.Load() }
func (l *Link) QueuePeak() (down, up int64) { return l.downPeak.Load(), l.upPeak.Load() }
func (l *Link) closeTransport() {
	l.closeOnce.Do(func() { l.a.Close(); l.b.Close(); l.ar.Close(); l.br.Close() })
}
func (l *Link) Close() { l.cancel(); l.closeTransport(); l.workers.Wait() }

var buffers = sync.Pool{New: func() any { return new([ChunkBytes]byte) }}

func (l *Link) wait(until time.Time) bool {
	d := time.Until(until)
	if d <= 0 {
		return l.ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-l.ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
func (l *Link) start(in, out net.Conn, profile *atomic.Pointer[Profile], count, peak, retries *atomic.Int64) {
	type chunk struct {
		buf     *[ChunkBytes]byte
		n       int
		deliver time.Time
	}
	q := make(chan chunk, QueueChunks)
	// Serializing and propagating are independent: propagation delay never
	// becomes an extra delay for every subsequent segment's serialization.
	go func() {
		defer l.workers.Done()
		defer close(q)
		defer l.cancel()
		var last time.Time
		var i uint64
		rng := uint64(0x9e3779b97f4a7c15)
		for {
			buf := buffers.Get().(*[ChunkBytes]byte)
			n, err := in.Read(buf[:])
			if n == 0 {
				buffers.Put(buf)
				if err != nil {
					return
				}
				continue
			}
			p := profile.Load()
			if !l.wait(p.StallUntil) {
				buffers.Put(buf)
				return
			}
			// Re-read the profile after a stall, so a restored rate takes effect.
			p = profile.Load()
			if p.BitsPerSecond > 0 {
				serialize := time.Duration(int64(n) * 8 * int64(time.Second) / p.BitsPerSecond)
				if !l.wait(time.Now().Add(serialize)) {
					buffers.Put(buf)
					return
				}
			}
			i++
			// Deterministic jitter without random packet reordering on a byte stream.
			jitter := time.Duration(0)
			if p.Jitter > 0 {
				jitter = time.Duration(int64(p.Jitter) * int64(int(i%7)-3) / 3)
			}
			// Model a lost chunk as a delayed successful retry. Later
			// serialized chunks retain order behind the missing head. There is
			// deliberately no invented TCP congestion window or packet ACK.
			retryDelay := p.RetryDelay
			if retryDelay <= 0 {
				retryDelay = 2*p.Delay + 50*time.Millisecond
			}
			var extra time.Duration
			for attempt := 0; ; attempt++ {
				rng ^= rng << 13
				rng ^= rng >> 7
				rng ^= rng << 17
				burst := attempt == 0 && p.BurstEvery > 0 && uint32(i-1)%p.BurstEvery < min(p.BurstLength, p.BurstEvery)
				lost := burst || p.LossPermille > 0 && rng%1000 < uint64(min(1000, p.LossPermille))
				if !lost {
					break
				}
				retries.Add(1)
				if attempt >= 7 {
					buffers.Put(buf)
					return
				}
				extra += retryDelay
				if p.BitsPerSecond > 0 {
					extra += time.Duration(int64(n) * 8 * int64(time.Second) / p.BitsPerSecond)
				}
			}
			at := time.Now().Add(max(0, p.Delay+jitter) + extra)
			if at.Before(last) {
				at = last
			}
			last = at
			select {
			case q <- chunk{buf, n, at}:
				v := int64(len(q))
				for old := peak.Load(); v > old && !peak.CompareAndSwap(old, v); old = peak.Load() {
				}
			case <-l.ctx.Done():
				buffers.Put(buf)
				return
			}
			if err != nil {
				return
			}
		}
	}()
	go func() {
		defer l.workers.Done()
		// On cancellation the remaining buffers still belong to this queue.
		defer func() {
			l.cancel()
			for c := range q {
				buffers.Put(c.buf)
			}
		}()
		for c := range q {
			if !l.wait(c.deliver) {
				buffers.Put(c.buf)
				return
			}
			n, err := out.Write(c.buf[:c.n])
			count.Add(int64(n))
			buffers.Put(c.buf)
			if err != nil || n != c.n {
				return
			}
		}
	}()
}
