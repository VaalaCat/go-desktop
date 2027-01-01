package session

import (
	"encoding/binary"
	"sync"
	"time"
)

// VisualStage distinguishes a visual update being consumed by the SDK from
// the host submitting it to a renderer or observing actual presentation.
// A consumed video packet need not have been decoded yet.
type VisualStage uint8

const (
	VisualConsumed VisualStage = iota + 1
	VisualSubmitted
	VisualPresented
)

// VisualFeedback contains only durations measured on the same local clock.
// DeliveryTime measures server send-start to receipt of feedback, including
// transport and receiver processing; it is NOT network RTT or scanout latency.
// ConsumerTime measures client complete receipt to the reported stage.
// QueueTime is the time before the SDK dequeued the update; unlike ConsumerTime it excludes decoding and renderer work.
type VisualFeedback struct {
	DeliveryID                            uint32
	Stage                                 VisualStage
	DeliveryTime, ConsumerTime, QueueTime time.Duration
	Bytes                                 int
}

const feedbackHistorySize = 32
const feedbackMaxDelay = time.Minute

type feedbackReport struct {
	id           uint32
	stage        VisualStage
	delay, queue time.Duration
}

func (r feedbackReport) encode() []byte {
	b := make([]byte, 24)
	binary.BigEndian.PutUint32(b, r.id)
	b[4] = byte(r.stage)
	binary.BigEndian.PutUint64(b[8:], uint64(r.delay))
	binary.BigEndian.PutUint64(b[16:], uint64(r.queue))
	return b
}

func parseFeedback(b []byte) (feedbackReport, bool) {
	if len(b) != 24 || b[5]|b[6]|b[7] != 0 {
		return feedbackReport{}, false
	}
	r := feedbackReport{id: binary.BigEndian.Uint32(b), stage: VisualStage(b[4]), delay: time.Duration(binary.BigEndian.Uint64(b[8:])), queue: time.Duration(binary.BigEndian.Uint64(b[16:]))}
	return r, r.id != 0 && r.stage >= VisualConsumed && r.stage <= VisualPresented && r.delay >= 0 && r.delay <= feedbackMaxDelay && r.queue >= 0 && r.queue <= r.delay
}

type feedbackRecord struct {
	id    uint32
	at    time.Time
	bytes int
	queue time.Duration
}

type clientFeedback struct {
	mu                      sync.Mutex
	history                 [feedbackHistorySize]feedbackRecord
	next                    int
	slow, fast, creditLimit int
	latest                  [3]feedbackReport
	wake                    chan struct{}
}

func newClientFeedback() *clientFeedback { return &clientFeedback{wake: make(chan struct{}, 1)} }

func (f *clientFeedback) consumed(id uint32, at, dequeued, now time.Time) {
	if id == 0 || at.IsZero() {
		return
	}
	f.mu.Lock()
	queue := min(feedbackMaxDelay, max(0, dequeued.Sub(at)))
	f.history[f.next] = feedbackRecord{id: id, at: at, queue: queue}
	f.next = (f.next + 1) % feedbackHistorySize
	// Only waiting in the receive queue is evidence of a stale visual
	// backlog. A high RTT or slow decoding of a nonqueued picture alone
	// must not reduce the pipeline to one outstanding request.
	switch {
	case queue >= 100*time.Millisecond:
		f.slow = min(2, f.slow+1)
		f.fast = 0
		if f.slow == 2 {
			f.creditLimit = 1
		}
	case queue <= 16*time.Millisecond:
		f.slow = 0
		f.fast = min(8, f.fast+1)
		if f.fast == 8 {
			f.creditLimit = 0
		}
	default:
		f.slow, f.fast = 0, 0
	}
	f.queueLocked(id, VisualConsumed, at, now, queue)
	f.mu.Unlock()
}
func (f *clientFeedback) mark(id uint32, stage VisualStage, now time.Time) error {
	if id == 0 || stage < VisualSubmitted || stage > VisualPresented {
		return ErrProtocol
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	r := findFeedbackRecord(&f.history, id)
	if r.id != id || r.at.IsZero() {
		return ErrFrameStale
	}
	f.queueLocked(id, stage, r.at, now, r.queue)
	return nil
}
func (f *clientFeedback) queueLocked(id uint32, stage VisualStage, at, now time.Time, queue time.Duration) {
	i := int(stage) - 1
	if f.latest[i].id >= id {
		return
	}
	f.latest[i] = feedbackReport{id: id, stage: stage, delay: min(feedbackMaxDelay, max(0, now.Sub(at))), queue: queue}
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

// Feedback is cumulative within each stage. Coalescing does not discard
// visual deltas or input and never blocks the client on a congested write.
func (c *Client) flushFeedback(sent *[3]uint32) error {
	c.feedback.mu.Lock()
	reports := c.feedback.latest
	c.feedback.mu.Unlock()
	for i, r := range reports {
		if r.id <= sent[i] {
			continue
		}
		if err := c.sw.send(visualFeedback, 0, r.encode()); err != nil {
			return err
		}
		sent[i] = r.id
	}
	return nil
}

// ReportPresentation reports a renderer's progress without blocking on the
// network. Use the DeliveryID from NextVisual (zero for disposable previews).
// Report VisualSubmitted for draw submission; use VisualPresented only when
// the host actually observes presentation. A late expired report is rejected.
func (c *Client) ReportPresentation(deliveryID uint32, stage VisualStage) error {
	if c.feedback == nil {
		return ErrUnsupported
	}
	select {
	case <-c.done:
		return c.Err()
	default:
	}
	return c.feedback.mark(deliveryID, stage, time.Now())
}

type feedbackTracker struct {
	mu      sync.Mutex
	history [feedbackHistorySize]feedbackRecord
	highest uint32
	next    int
	latest  [3]VisualFeedback
}

func (f *feedbackTracker) sent(id uint32, bytes int, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.history[f.next] = feedbackRecord{id: id, bytes: bytes, at: at}
	f.next = (f.next + 1) % feedbackHistorySize
	f.highest = max(f.highest, id)
}

func (f *feedbackTracker) accept(r feedbackReport, now time.Time) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.id > f.highest {
		return false
	}
	p := findFeedbackRecord(&f.history, r.id)
	i := int(r.stage) - 1
	if p.id != r.id || f.latest[i].DeliveryID >= r.id {
		return true
	} // late/stale; no effect
	f.latest[i] = VisualFeedback{DeliveryID: r.id, Stage: r.stage, Bytes: p.bytes, DeliveryTime: max(0, now.Sub(p.at)), ConsumerTime: r.delay, QueueTime: r.queue}
	return true
}
func (f *feedbackTracker) snapshot() [3]VisualFeedback {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.latest
}

func findFeedbackRecord(history *[feedbackHistorySize]feedbackRecord, id uint32) feedbackRecord {
	for _, p := range history {
		if p.id == id {
			return p
		}
	}
	return feedbackRecord{}
}

func (f *clientFeedback) limit(credit int) int {
	if f == nil {
		return credit
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.creditLimit > 0 {
		return min(credit, f.creditLimit)
	}
	return credit
}
