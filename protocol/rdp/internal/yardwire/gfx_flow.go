package rdp

import "time"

// gfxFlow uses decoded-frame feedback, not the underlying transport. Large
// pictures should not accumulate waiting for presentation; small updates
// can use a larger in-flight window on high propagation-delay paths.
const (
	gfxMinCredit     = 3
	gfxMaxCredit     = 8
	gfxByteCredit    = 256 << 10
	gfxAckTimeout    = 3 * time.Second
	gfxProbeInterval = time.Second
	gfxMaxAckSamples = 16
)

type gfxSentFrame struct {
	at    time.Time
	bytes int
}
type gfxFlow struct {
	sent                          map[uint32]gfxSentFrame
	lastSent, lastAcked           uint32
	bytes                         int
	lastAckAt, lastProbe, smallAt time.Time
	smallRTT                      time.Duration
	depth                         uint32
	suspended                     bool
}

func (f *gfxFlow) record(id uint32, bytes int, now time.Time) {
	if f.lastSent == f.lastAcked {
		f.lastAckAt = now
	}
	f.lastSent = id
	if f.suspended {
		return
	}
	if f.sent == nil {
		f.sent = make(map[uint32]gfxSentFrame)
	}
	// Some clients stop acknowledging without sending the suspend flag.
	// Keep feedback bounded even when the sparse liveness probe is used.
	if len(f.sent) >= gfxMaxAckSamples {
		var oldest uint32
		first := true
		for fid := range f.sent {
			if first || fid < oldest {
				oldest = fid
				first = false
			}
		}
		f.bytes -= f.sent[oldest].bytes
		delete(f.sent, oldest)
	}
	f.sent[id] = gfxSentFrame{now, bytes}
	f.bytes += bytes
}

func (f *gfxFlow) credit(now time.Time, interval time.Duration) int {
	if interval <= 0 {
		interval = 33 * time.Millisecond
	}
	if f.depth >= 128<<10 {
		return 1
	}
	if f.depth > 0 {
		return 2
	}
	if f.smallRTT <= 0 || now.Sub(f.smallAt) > 5*time.Second {
		return gfxMinCredit
	}
	// Only small, decoded updates establish the path latency baseline.
	// A large image's serialization delay never inflates the window.
	return min(gfxMaxCredit, max(gfxMinCredit, int((f.smallRTT+interval-1)/interval)+1))
}

func (f *gfxFlow) canSend(now time.Time, interval time.Duration) bool {
	if f.suspended || f.lastSent == f.lastAcked {
		return true
	}
	inFlight := f.lastSent - f.lastAcked
	if inFlight < uint32(f.credit(now, interval)) && f.bytes < gfxByteCredit {
		return true
	}
	// Never turn an ACK timeout into an unbounded unchecked frame stream.
	// A sparse update preserves compatibility with peers without ACKs.
	if now.Sub(f.lastAckAt) > gfxAckTimeout && (f.lastProbe.IsZero() || now.Sub(f.lastProbe) >= gfxProbeInterval) {
		f.lastProbe = now
		return true
	}
	return false
}

func (f *gfxFlow) acknowledge(id, depth uint32, now time.Time) (time.Duration, bool) {
	if id == 0 || id > f.lastSent || id < f.lastAcked {
		return 0, false
	}
	if depth == gfxSuspendAck {
		f.suspended = true
		f.sent = nil
		f.bytes = 0
		f.lastAcked = id
		f.depth = 0
		f.lastAckAt = now
		return 0, false
	}
	wasSuspended := f.suspended
	f.suspended = false
	if id == f.lastAcked && !wasSuspended {
		return 0, false
	}
	f.lastAcked, f.lastAckAt, f.depth = id, now, depth
	f.lastProbe = time.Time{}
	sample, ok := f.sent[id]
	var age time.Duration
	if ok {
		age = now.Sub(sample.at)
		if sample.bytes <= 32<<10 && age > 0 && depth == 0 {
			if f.smallRTT <= 0 || now.Sub(f.smallAt) > 5*time.Second || age < f.smallRTT {
				f.smallRTT = age
			} else {
				f.smallRTT = (f.smallRTT*7 + age) / 8
			}
			f.smallAt = now
		}
	}
	for fid, p := range f.sent {
		if fid <= id {
			f.bytes -= p.bytes
			delete(f.sent, fid)
		}
	}
	return age, ok
}
