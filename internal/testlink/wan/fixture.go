// Package wan is a deterministic visible-feedback fixture that runs actual
// protocol implementations across a bounded reliable-stream WAN model.
// It does not claim to emulate a real TCP congestion controller.
package wan

import (
	"context"
	"fmt"
	"image"
	"net"
	"slices"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/testlink"
)

const Width, Height = 320, 240

type Scenario struct {
	RTT   int
	Loss  uint16
	Burst bool
}

func (s Scenario) Name() string { return fmt.Sprintf("rtt%d-loss%d-burst%t", s.RTT, s.Loss, s.Burst) }
func Matrix() []Scenario {
	return []Scenario{{100, 0, false}, {200, 0, false}, {300, 0, false}, {500, 0, false}, {100, 10, false}, {300, 30, false}, {500, 50, false}, {300, 100, false}, {500, 200, false}, {300, 50, true}}
}

// Loss is permille; rates are 2Mbps picture/256kbps control for WAN.
// Each link is independent; there is no claim of shared bottleneck scheduling.
func (s Scenario) Profiles() (testlink.Profile, testlink.Profile) {
	d := testlink.Profile{BitsPerSecond: 2_000_000, Delay: time.Duration(s.RTT) * time.Millisecond / 2, Jitter: time.Duration(s.RTT) * time.Millisecond / 10, LossPermille: s.Loss}
	u := d
	u.BitsPerSecond = 256_000
	if s.Burst {
		d.BurstEvery, d.BurstLength = 13, 3
		u.BurstEvery, u.BurstLength = 13, 3
	}
	return d, u
}

type Network struct {
	ctx   context.Context
	links []*testlink.Link
}

func (n *Network) Pair() (net.Conn, net.Conn) {
	// Fast handshake deliberately outside the impaired phase.
	p := testlink.Profile{}
	a, b, l := testlink.Pair(n.ctx, p, p)
	n.links = append(n.links, l)
	return a, b
}
func (n *Network) set(s Scenario) {
	d, u := s.Profiles()
	for _, l := range n.links {
		l.Set(d, u)
	}
}
func (n *Network) good() {
	p := testlink.Profile{BitsPerSecond: 20_000_000, Delay: 15 * time.Millisecond}
	for _, l := range n.links {
		l.Set(p, p)
	}
}
func (n *Network) close() {
	for _, l := range n.links {
		l.Close()
	}
}

type Peer struct {
	// Standard RDP may deliver a move at the new coordinates with the prior
	// button state immediately before the actual transition.
	AllowPointerPrelude bool
	Next                func(context.Context) (*frame.Buffer, error)
	Input               func(context.Context, desktop.Event) error
	Close               func()
}
type Open func(context.Context, *memory.Desktop, *Network) (Peer, error)

var NoFrame = fmt.Errorf("wan: no frame")

type Result struct {
	Pictures, DistinctDragStates                                             int
	P50InputMS, P95InputMS, P50VisibleMS, P95VisibleMS, P95AgeMS, FinalAgeMS float64
	Retries, Bytes                                                           int64
}

const count = 12

func event(i int) desktop.Event {
	return desktop.Event{Kind: desktop.Pointer, Position: image.Pt(30+i*17, 70+i*5), Buttons: func() uint8 {
		if i == count-1 {
			return 0
		}
		return 1
	}()}
}

// Exact markers encode frame number and actually applied input count. Marker
// changes occur only after source input; no transport ACK is accepted as render.
func scene(seq, applied, motion int) *frame.Buffer {
	b, _ := frame.New(Width, Height, 0)
	for i := 0; i < len(b.Pix); i += 4 {
		b.Pix[i], b.Pix[i+1], b.Pix[i+2], b.Pix[i+3] = 55, 45, 35, 255
	}
	fill := func(r image.Rectangle, c [4]byte) {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			row := b.Row(y, r.Min.X, r.Dx())
			for x := 0; x < len(row); x += 4 {
				copy(row[x:], c[:])
			}
		}
	}
	fill(image.Rect(4, 4, 20, 20), [4]byte{byte(seq), byte(applied), 171, 255})
	// Moving progress bar and drag target each produce real changed pixels.
	x := 24 + motion*7%130
	fill(image.Rect(x, 200, x+100, 225), [4]byte{160, 144, 40, 255})
	if applied > 0 {
		p := event(applied - 1).Position
		fill(image.Rect(p.X-10, p.Y-10, p.X+10, p.Y+10), [4]byte{20, 200, 240, 255})
	}
	return b
}
func marker(b *frame.Buffer) (int, int, bool) {
	if b == nil || b.Bounds() != image.Rect(0, 0, Width, Height) {
		return 0, 0, false
	}
	p := b.Row(8, 8, 1)
	return int(p[0]), int(p[1]), p[2] == 171 && p[3] == 255
}
func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
func pct(v []float64, p float64) float64 {
	if len(v) == 0 {
		return 0
	}
	slices.Sort(v)
	return v[min(len(v)-1, int(float64(len(v))*p))]
}

// Run checks all injected drag events in order, exact final visible state,
// monotonic applied markers, visible input latency tail and frame age.
// Simulation may use synctest virtual time for in-memory network endpoints.
func Run(t *testing.T, s Scenario, open Open) Result {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	source, e := memory.NewOwned(scene(1, 0, 0))
	if e != nil {
		t.Fatal(e)
	}
	defer source.Close()
	n := &Network{ctx: ctx}
	defer n.close()
	peer, e := open(ctx, source, n)
	if e != nil {
		t.Fatal(e)
	}
	defer peer.Close()
	for {
		b, e := peer.Next(ctx)
		if e == NoFrame {
			continue
		}
		if e != nil {
			t.Fatal(e)
		}
		if a, k, ok := marker(b); ok && a == 1 && k == 0 {
			break
		}
	}
	n.set(s)
	start := time.Now()
	offered := make([]time.Time, count)
	for i := range offered {
		offered[i] = start.Add(time.Duration(i+1) * 110 * time.Millisecond)
	}
	sent := make(chan error, 1)
	go func() {
		for i := range count {
			timer := time.NewTimer(time.Until(offered[i]))
			select {
			case <-ctx.Done():
				timer.Stop()
				sent <- ctx.Err()
				return
			case <-timer.C:
			}
			if e := peer.Input(ctx, event(i)); e != nil {
				sent <- e
				return
			}
		}
		sent <- nil
	}()
	type observation struct {
		seq, applied int
		at           time.Time
	}
	observed := make(chan observation, 128)
	result := make(chan error, 1)
	go func() {
		seq, applied, motion := 1, 0, 0
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		publish := func() error {
			seq++
			at := time.Now()
			observed <- observation{seq, applied, at}
			return source.PublishOwned(scene(seq, applied, motion))
		}
		for motion < 45 || applied < count {
			select {
			case <-ctx.Done():
				result <- ctx.Err()
				return
			case ev := <-source.Events():
				if peer.AllowPointerPrelude && applied < count && (applied == 0 || applied == count-1) {
					pre := event(applied)
					if applied == 0 {
						pre.Buttons = 0
					} else {
						pre.Buttons = 1
					}
					if ev == pre {
						continue
					}
				}
				if applied >= count || ev != event(applied) {
					result <- fmt.Errorf("wrong drag event %d: %+v", applied, ev)
					return
				}
				applied++
				if e := publish(); e != nil {
					result <- e
					return
				}
			case <-tick.C:
				if motion == 45 {
					continue
				}
				motion++
				if motion == 35 {
					n.good()
				} // loss/jitter removal while motion continues
				if e := publish(); e != nil {
					result <- e
					return
				}
			}
		}
		result <- nil
	}()
	var times [128]time.Time
	times[1] = start
	var inputAt [count]time.Time
	var visibleAt [count]time.Time
	appliedSeen, lastSeq := 0, 1
	var ages []float64
	r := Result{}
	// Last source seq = initial + motion frames + each actual input.
	const finalSeq = 1 + 45 + count
	for {
		b, e := peer.Next(ctx)
		if e == NoFrame {
			continue
		}
		if e != nil {
			t.Fatal("picture", e)
		}
		now := time.Now()
		for {
			select {
			case o := <-observed:
				times[o.seq] = o.at
				if o.applied > 0 && inputAt[o.applied-1].IsZero() {
					inputAt[o.applied-1] = o.at
				}
			default:
				goto drained
			}
		}
	drained:
		seq, k, ok := marker(b)
		if !ok {
			continue
		} // partially rendered protocol startup
		if seq < lastSeq || k < appliedSeen || seq > finalSeq || k > count {
			t.Fatal("regressed or impossible frame", seq, k, lastSeq, appliedSeen)
		}
		if seq == lastSeq {
			continue
		}
		lastSeq = seq
		r.Pictures++
		if !times[seq].IsZero() {
			ages = append(ages, ms(now.Sub(times[seq])))
		}
		if k > appliedSeen {
			r.DistinctDragStates++
			for i := appliedSeen; i < k; i++ {
				visibleAt[i] = now
			}
			appliedSeen = k
		}
		if seq == finalSeq {
			if k != count {
				t.Fatal("final frame missed input", k)
			}
			// Exact fixture, not merely a marker or ACK.
			want := scene(finalSeq, count, 45)
			if !slices.Equal(want.Pix, b.Pix) {
				t.Fatal("final framebuffer not exact")
			}
			r.FinalAgeMS = ms(now.Sub(times[seq]))
			break
		}
	}
	if e := <-sent; e != nil {
		t.Fatal(e)
	}
	if e := <-result; e != nil {
		t.Fatal(e)
	}
	var input, visible []float64
	for i := range count {
		if inputAt[i].IsZero() || visibleAt[i].IsZero() || inputAt[i].Before(offered[i]) || visibleAt[i].Before(inputAt[i]) {
			t.Fatal("missing or unordered visible input", i)
		}
		input = append(input, ms(inputAt[i].Sub(offered[i])))
		visible = append(visible, ms(visibleAt[i].Sub(offered[i])))
	}
	r.P50InputMS, r.P95InputMS = pct(input, .5), pct(input, .95)
	r.P50VisibleMS, r.P95VisibleMS = pct(visible, .5), pct(visible, .95)
	r.P95AgeMS = pct(ages, .95)
	for _, l := range n.links {
		d, u := l.Retries()
		r.Retries += d + u
		db, ub := l.Bytes()
		r.Bytes += db + ub
		if dp, up := l.QueuePeak(); dp > testlink.QueueChunks || up > testlink.QueueChunks {
			t.Fatal("unbounded queue")
		}
	}
	t.Logf("%s %+v", s.Name(), r)
	return r
}
