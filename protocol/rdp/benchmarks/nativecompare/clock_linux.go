//go:build linux

package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"net"
	"os"
	"sync"
	"time"

	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/rdp/client"
)

// Clock comparison is distinct from exact replay: source slots advance according
// to a wall clock, independently of transport ACKs. A decoder may skip slots,
// but receives credit only for a unique, exact whole-frame digest.
type clockResult struct {
	Name, Scenario, Encoding                                                            string
	Width, Height, PlannedSlots, ProducedSlots, MissedSourceSlots                       int
	ExactUnique, OnTimeUnique, LateUnique, IntermediateUpdates, DuplicateUpdates        int
	AgeBudgetMS, FPS, BytesPerSecond, BytesPerExact, CPUmsPerExact, ClientCPUmsPerExact float64
	AgeMeanMS, AgeP95MS, AgeP99MS                                                       float64
	ServerCPUms, SourceXCPUms, CombinedHostCPUms, CombinedHostCPUmsPerExact             float64
	ServerIncludesX                                                                     bool
	ProducedIDs, ExactIDs, OnTimeIDs                                                    []int
	Bytes                                                                               int64
	ObservationSeconds                                                                  float64
	RFBProfile                                                                          string `json:",omitempty"`
	RFBLastRect                                                                         bool
	InitialEncodings, UpdateEncodings                                                   map[int32]int64 `json:",omitempty"`
}

type expectedClockFrame struct {
	id     int
	due    time.Time
	digest [32]byte
}
type clockVerifier struct {
	mu                       sync.Mutex
	expected                 map[uint32]expectedClockFrame
	seen                     map[int]bool
	exact, ontime            []int
	ages                     []time.Duration
	intermediate, duplicates int
	budget                   time.Duration
}

func newClockVerifier(budget time.Duration) *clockVerifier {
	return &clockVerifier{expected: make(map[uint32]expectedClockFrame), seen: make(map[int]bool), budget: budget}
}
func marker(id int) uint32 { return uint32(id+1) * 8191 & 0xffffff }
func pixelMarker(b *frame.Buffer) (uint32, bool) {
	if b == nil || b.Width < 12 || b.Height < 12 {
		return 0, false
	}
	p := b.Row(0, 0, 1)
	return uint32(p[0]) | uint32(p[1])<<8 | uint32(p[2])<<16, true
}
func digestFrame(b *frame.Buffer) [32]byte {
	h := sha256.New()
	for y := 0; y < b.Height; y++ {
		h.Write(b.Row(y, 0, b.Width))
	}
	var d [32]byte
	copy(d[:], h.Sum(nil))
	return d
}
func (c *clockVerifier) register(id int, due time.Time, b *frame.Buffer) {
	d := digestFrame(b)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.expected[marker(id)] = expectedClockFrame{id, due, d}
}
func (c *clockVerifier) observe(b *frame.Buffer, at time.Time) {
	m, ok := pixelMarker(b)
	c.mu.Lock()
	v, exists := c.expected[m]
	c.mu.Unlock()
	if !ok || !exists || digestFrame(b) != v.digest {
		c.mu.Lock()
		c.intermediate++
		c.mu.Unlock()
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen[v.id] {
		c.duplicates++
		return
	}
	c.seen[v.id] = true
	c.exact = append(c.exact, v.id)
	age := at.Sub(v.due)
	if age < 0 {
		age = 0
	}
	c.ages = append(c.ages, age)
	if age <= c.budget {
		c.ontime = append(c.ontime, v.id)
	}
}

// A read deadline precisely at the end of the observation window is normal.
// EOF, malformed packets and timeouts before this deadline remain failures.
func clockDrainTimeout(err error, now, cutoff time.Time) bool {
	var n net.Error
	return !now.Before(cutoff) && errors.As(err, &n) && n.Timeout()
}

func runClock(ctx context.Context, v *viewer, f *fixture, scenario, encoding string, frames int, fps, hz float64, budget time.Duration, startCPU, startBytes, clientStart int64, sourcePID int) error {
	if fps <= 0 || frames < 1 || budget <= 0 {
		return errors.New("invalid clock configuration")
	}
	sourceStart, e := ticks(sourcePID)
	if e != nil {
		return e
	}
	period := time.Duration(float64(time.Second) / fps)
	verifier := newClockVerifier(budget)
	bounds := image.Rect(0, 0, f.w, f.h)
	readDone := make(chan error, 1)
	readStop := make(chan struct{})
	go func() {
		for {
			select {
			case <-readStop:
				readDone <- nil
				return
			default:
			}
			b, e := v.read()
			if errors.Is(e, client.ErrNoUpdate) {
				continue
			}
			if e != nil {
				readDone <- e
				return
			}
			at := time.Now()
			if b != nil && b.Bounds() == bounds {
				verifier.observe(b, at)
			}
			if e = v.request(bounds, true); e != nil {
				readDone <- e
				return
			}
		}
	}()
	stopReader := func() { close(readStop); v.stream.Close() }
	defer stopReader()
	start := time.Now().Add(50 * time.Millisecond)
	end := start.Add(time.Duration(frames) * period)
	// Deadline covers drain; no repeated retry after a partial transport read.
	cutoff := end.Add(budget)
	if e := v.stream.SetReadDeadline(cutoff); e != nil {
		return e
	}
	var readerJoined bool
	produced := make([]int, 0, frames)
	waitUntil := func(t time.Time) error {
		delay := time.Until(t)
		if delay <= 0 {
			return nil
		}
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	}
produce:
	for id := 0; id < frames; id++ {
		due := start.Add(time.Duration(id) * period)
		if e := waitUntil(due); e != nil {
			return e
		}
		// Do not enqueue a catch-up burst: use the newest due slot.
		if now := time.Now(); now.After(due.Add(period)) {
			continue
		}
		if e := f.prepare(scenario, id); e != nil {
			return e
		}
		if !time.Now().Before(cutoff) {
			break
		}
		verifier.register(id, due, f.buf)
		if e := f.commit(); e != nil {
			return e
		}
		produced = append(produced, id)
		select {
		case e := <-readDone:
			readerJoined = true
			if clockDrainTimeout(e, time.Now(), cutoff) {
				break produce
			}
			return fmt.Errorf("clock receiver exited early: %w", e)
		default:
		}
	}
	if e := waitUntil(end.Add(budget)); e != nil {
		return e
	}
	// Closing is the only portable way to unblock a decoder mid-message; the
	// timed-out connection is never reused. Capture results after the join.
	if !readerJoined {
		// First collect an already completed reader without masking its error.
		select {
		case e := <-readDone:
			if !clockDrainTimeout(e, time.Now(), cutoff) {
				return fmt.Errorf("clock receiver failed during drain: %w", e)
			}
		default:
			v.stream.Close()
			select {
			case e := <-readDone:
				if e != nil && !clockDrainTimeout(e, time.Now(), cutoff) && !errors.Is(e, net.ErrClosed) && !errors.Is(e, io.ErrClosedPipe) {
					return fmt.Errorf("clock receiver failed during drain: %w", e)
				}
			case <-time.After(time.Second):
				return errors.New("clock decoder failed to stop")
			}
		}
	}
	elapsed := time.Since(start)
	cpu, e := ticks(v.pid)
	if e != nil {
		return e
	}
	clientEnd, _ := ticks(os.Getpid())
	sourceEnd, e := ticks(sourcePID)
	if e != nil {
		return e
	}
	sent := v.stream.read.Load() - startBytes
	n := len(verifier.exact)
	on := len(verifier.ontime)
	m, p95, p99 := latencyMetrics(verifier.ages)
	r := clockResult{Name: v.name, Scenario: scenario, Encoding: encoding, Width: f.w, Height: f.h, PlannedSlots: frames, ProducedSlots: len(produced), MissedSourceSlots: frames - len(produced), ExactUnique: n, OnTimeUnique: on, LateUnique: n - on, IntermediateUpdates: verifier.intermediate, DuplicateUpdates: verifier.duplicates, AgeBudgetMS: float64(budget) / float64(time.Millisecond), FPS: float64(n) / elapsed.Seconds(), BytesPerSecond: float64(sent) / elapsed.Seconds(), AgeMeanMS: m, AgeP95MS: p95, AgeP99MS: p99, ProducedIDs: produced, ExactIDs: verifier.exact, OnTimeIDs: verifier.ontime, Bytes: sent, ObservationSeconds: elapsed.Seconds()}
	r.ServerIncludesX = v.pid == sourcePID
	r.ServerCPUms = float64(cpu-startCPU) / hz * 1000
	r.SourceXCPUms = float64(sourceEnd-sourceStart) / hz * 1000
	r.CombinedHostCPUms = r.ServerCPUms
	if !r.ServerIncludesX {
		r.CombinedHostCPUms += r.SourceXCPUms
	}
	if n > 0 {
		r.CombinedHostCPUmsPerExact = r.CombinedHostCPUms / float64(n)
		r.BytesPerExact = float64(sent) / float64(n)
		r.CPUmsPerExact = float64(cpu-startCPU) / hz * 1000 / float64(n)
		r.ClientCPUmsPerExact = float64(clientEnd-clientStart) / hz * 1000 / float64(n)
	}
	if v.ses != nil {
		r.Encoding = sessionEncoding(v.ses)
	}
	if v.rdp != nil {
		r.Encoding = "RDP/TLS legacy bitmap"
		if v.rdp.GFXActive() {
			r.Encoding = "RDP/GFX/TLS lossless planar"
		}
	}
	r.RFBProfile, r.RFBLastRect, r.InitialEncodings, r.UpdateEncodings = v.rfbProfile, v.lastRect, v.initialEncodings, v.encodingCounts
	if e := json.NewEncoder(os.Stdout).Encode(r); e != nil {
		return e
	}
	return v.validateEncodingTrace()
}
