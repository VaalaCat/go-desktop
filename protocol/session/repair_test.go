package session

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"net"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

func TestRepairChunkAssembly(t *testing.T) {
	data := bytes.Repeat([]byte{1, 2, 3, 4}, 100)
	tx := &repairTransfer{packet: data, budget: 64}
	var rx repairReceiver
	first, done := tx.next()
	if done {
		t.Fatal("unexpected complete transfer")
	}
	if _, err := rx.accept(first, 512, false); err == nil {
		t.Fatal("unnegotiated feature accepted")
	}
	if p, err := rx.accept(first, 512, true); p != nil || err != nil {
		t.Fatal(p, err)
	}
	second, _ := tx.next()
	bad := bytes.Clone(second)
	binary.BigEndian.PutUint32(bad[8:], 1)
	if _, err := rx.accept(bad, 512, true); err == nil {
		t.Fatal("misordered chunk accepted")
	}
	if p, err := rx.accept(second, 512, true); p != nil || err != nil {
		t.Fatal(p, err)
	}
	// A normal newer visual or an offset-zero transfer cancels old work.
	normal := []byte{byte(VisualRaster), 0, 0, 0, 1}
	if p, err := rx.accept(normal, 512, true); err != nil || !bytes.Equal(p, normal) || rx.total != 0 {
		t.Fatal(p, err)
	}
	if _, err := rx.accept(second, 512, true); err == nil {
		t.Fatal("orphan chunk accepted")
	}
	tx.offset = 0
	for {
		chunk, complete := tx.next()
		p, err := rx.accept(chunk, 512, true)
		if err != nil || (p != nil) != complete {
			t.Fatal(complete, err)
		}
		if complete {
			if p[0] != byte(VisualLossless) || !bytes.Equal(p[visualHeader:], data) || rx.total != 0 {
				t.Fatal("assembly corrupted")
			}
			break
		}
	}
}

func TestExactRepairYieldsToNewInteraction(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	base := solid(t, 512, 320, 4)
	photo := noisyVisual(base, image.Rect(80, 0, 512, 320), 22)
	d, _ := memory.New(base)
	defer d.Close()
	orig, _, err := desktop.ReadPixels(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Publish(photo); err != nil {
		t.Fatal(err)
	}
	current, _, err := desktop.ReadPixels(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	cfg := ServerConfig{Hybrid: &AdaptiveVideoPolicy{}, AllowJPEG: true, Pacing: &PacingPolicy{TargetPictureLatency: 120 * time.Millisecond}}
	s := NewServer(d, cfg)
	n := negotiation{features: FeatureHybridVisual | FeatureVisualRaster | FeatureRetainedExact | FeatureRepairChunks | FeatureFrameGradient | FeatureFrameCopy | FeatureFrameSparse | FeatureFrameFill, pixels: frame.DefaultMaxPixels, limit: MaxPayloadBytes}
	rate := newRateController(cfg)
	rate.budgetBad, rate.writeGoodput = 2, 125000
	h := hybridState{mode: VisualRaster, seq: current.Sequence, previous: current, exactBase: orig, lastVideo: time.Now().Add(-time.Second), generic: genericEncoder{rate: rate}}
	enc := FrameEncoder{EnableGradient: true, EnableCopy: true, EnableSparse: true, EnableFill: true}
	c := Client{n: n, visualMode: VisualRaster, visualSeq: current.Sequence, visualSize: current.Buffer.Bounds().Size(), decoder: FrameDecoder{last: orig.Materialize(), EnableGradient: true, EnableCopy: true, EnableSparse: true, EnableFill: true}}
	first, err := s.nextVisual(ctx, &h, &enc, n)
	if err != nil || first[0] != visualRepairChunk || h.repair == nil {
		t.Fatal("repair didn't become interruptible", err)
	}
	if h.exactBase.Sequence != orig.Sequence || h.seq != current.Sequence {
		t.Fatal("partial repair advanced exact/presentation references")
	}
	if len(first) > rate.repairBudget() {
		t.Fatal("oversized work")
	}
	if p, err := c.repair.accept(first, n.limit, true); p != nil || err != nil {
		t.Fatal(p, err)
	}
	// A new key changes a tiny text-like region while an expensive photo
	// repair is in flight. The old exact transaction must not delay the key.
	typed := photo.Clone()
	for y := 10; y < 30; y++ {
		for x := 10; x < 30; x++ {
			copy(typed.Row(y, x, 1), []byte{5, 180, 255, 255})
		}
	}
	if err := d.Publish(typed); err != nil {
		t.Fatal(err)
	}
	one, err := s.nextVisual(ctx, &h, &enc, n)
	if err != nil || one[0] != byte(VisualRaster) || h.repair != nil {
		t.Fatal("new interaction blocked by repair", err)
	}
	p, err := c.repair.accept(one, n.limit, true)
	if err != nil {
		t.Fatal(err)
	}
	visual, err := c.applyVisual(p)
	if err != nil || visual.Mode != VisualRaster || len(visual.Raster.Rects) == 0 {
		t.Fatal(visual.Mode, err)
	}
	c.visualSeq, c.visualMode = visual.Sequence(), visual.Mode
	if c.decoder.last.Sequence != orig.Sequence {
		t.Fatal("old partial delta changed decoder")
	}
	// Once idle again, the replacement repairs the latest source exactly.
	h.lastVideo = time.Now().Add(-time.Second)
	for i := 0; i < 256; i++ {
		wire, err := s.nextVisual(ctx, &h, &enc, n)
		if err != nil {
			t.Fatal(err)
		}
		if wire[0] != visualRepairChunk || len(wire) > rate.repairBudget() {
			t.Fatal("unbounded repair")
		}
		p, err := c.repair.accept(wire, n.limit, true)
		if err != nil {
			t.Fatal(err)
		}
		if p == nil {
			if h.exactBase.Sequence != orig.Sequence {
				t.Fatal("premature commit")
			}
			continue
		}
		exact, err := c.applyVisual(p)
		if err != nil || exact.Mode != VisualLossless || !bytes.Equal(exact.Frame.Buffer.Pix, typed.Pix) || h.exactBase.Sequence != exact.Sequence() {
			t.Fatal("repair corrupted exact pixels", err)
		}
		t.Logf("interaction bypassed partial repair; latest exact committed in %d bounded replies (%d bytes max)", i+1, rate.repairBudget())
		return
	}
	t.Fatal("repair didn't finish")
}

// Pace complete picture writes without delaying the reverse input path.
// stream.send serializes writes, so tracking its separate header/body is
// safe. The first repair notification fires before the body is delivered.
type repairLink struct {
	net.Conn
	answerBody bool
	onRepair   chan struct{}
}

func (l *repairLink) Write(p []byte) (int, error) {
	if l.answerBody {
		l.answerBody = false
		if len(p) > repairChunkHeader && p[0] == visualRepairChunk && l.onRepair != nil {
			close(l.onRepair)
			l.onRepair = nil
		}
		time.Sleep(time.Duration(len(p)) * time.Second / 65000)
	} else if len(p) == 12 && p[0] == byte(answer) && binary.BigEndian.Uint32(p[8:]) > 4<<10 {
		l.answerBody = true
	}
	return l.Conn.Write(p)
}

func TestRepairWireInterruptsOnInput(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	base := solid(t, 640, 384, 10)
	d, _ := memory.New(base)
	defer d.Close()
	a, b := net.Pipe()
	started := make(chan struct{})
	link := &repairLink{Conn: a, onRepair: started}
	done := make(chan error, 1)
	cfg := ServerConfig{TrustedStream: true, AllowInput: true, AllowJPEG: true, Hybrid: &AdaptiveVideoPolicy{}, Pacing: &PacingPolicy{TargetPictureLatency: 120 * time.Millisecond}}
	go func() { done <- NewServer(d, cfg).ServeConn(ctx, link) }()
	c, err := Connect(ctx, b, ClientConfig{TrustedStream: true, Requested: FeatureHybridVisual | FeatureVisualRaster | FeatureInput})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { c.Close(); cancel(); <-done }()
	if !c.Features().Has(FeatureRepairChunks) {
		t.Fatal("repair chunks not negotiated")
	}
	if first, err := c.NextVisual(ctx); err != nil || first.Mode != VisualLossless {
		t.Fatal(first.Mode, err)
	}
	photo := noisyVisual(base, image.Rect(100, 0, 640, 384), 13)
	d.Publish(photo)
	if v, err := c.NextVisual(ctx); err != nil || v.Mode != VisualRaster {
		t.Fatal("expected mixed desktop", v.Mode, err)
	}
	type result struct {
		v   VisualUpdate
		err error
	}
	reply := make(chan result, 1)
	go func() { v, e := c.NextVisual(ctx); reply <- result{v, e} }()
	select {
	case <-started:
	case v := <-reply:
		t.Fatal("repair didn't split", v.v.Mode, v.err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	begin := time.Now()
	if err := c.Input(ctx, desktop.Event{Kind: desktop.Key, Keysym: 'a', Down: true}); err != nil {
		t.Fatal(err)
	}
	select {
	case event := <-d.Events():
		if event.Keysym != 'a' {
			t.Fatal(event)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	typed := photo.Clone()
	for y := 4; y < 22; y++ {
		for x := 4; x < 22; x++ {
			copy(typed.Row(y, x, 1), []byte{5, 180, 255, 255})
		}
	}
	d.Publish(typed)
	select {
	case v := <-reply:
		if v.err != nil || v.v.Mode != VisualRaster || v.v.Sequence() != 3 {
			t.Fatal("obsolete repair delayed new visual", v.v.Mode, v.v.Sequence(), v.err)
		}
		if elapsed := time.Since(begin); elapsed > time.Second {
			t.Fatal("new input delayed", elapsed)
		} else {
			t.Log("input visible in", elapsed, "during obsolete repair")
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	v, err := c.NextVisual(ctx)
	if err != nil || v.Mode != VisualLossless || v.Sequence() != 3 || !bytes.Equal(v.Frame.Buffer.Pix, typed.Pix) {
		t.Fatal("latest repair did not commit exactly", v.Mode, v.Sequence(), err)
	}
}

func TestRepairFeedbackMeasuresWholeTransaction(t *testing.T) {
	var tracker feedbackTracker
	var pending repairDelivery
	start := time.Unix(1, 0)
	tx := repairTransfer{packet: make([]byte, 80), budget: 64}
	first, done := tx.next()
	if done {
		t.Fatal("bad fixture")
	}
	pending.sent(&tracker, 1, len(first), first, start)
	if tracker.highest != 0 {
		t.Fatal("invisible fragment registered as a picture")
	}
	final, done := tx.next()
	if !done {
		t.Fatal("bad fixture")
	}
	pending.sent(&tracker, 2, len(final), final, start.Add(time.Second))
	if !tracker.accept(feedbackReport{id: 2, stage: VisualConsumed, delay: time.Millisecond}, start.Add(2*time.Second)) {
		t.Fatal("commit feedback refused")
	}
	got := tracker.snapshot()[0]
	if got.Bytes != len(first)+len(final) || got.DeliveryTime != 2*time.Second {
		t.Fatal(got)
	}
}
