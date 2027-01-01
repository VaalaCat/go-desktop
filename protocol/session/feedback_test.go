package session

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
)

func TestFeedbackBoundedHistoryAndStages(t *testing.T) {
	now := time.Now()
	server := new(feedbackTracker)
	client := newClientFeedback()
	// Request IDs can advance by many control operations between pictures.
	for i := range feedbackHistorySize {
		id := uint32(i*32 + 1)
		server.sent(id, 4096, now)
		client.consumed(id, now, now, now.Add(time.Millisecond))
	}
	for _, stage := range []VisualStage{VisualSubmitted, VisualPresented} {
		if e := client.mark(1, stage, now.Add(20*time.Millisecond)); e != nil {
			t.Fatal(e)
		}
		r, ok := parseFeedback(client.latest[int(stage)-1].encode())
		if !ok || !server.accept(r, now.Add(2*time.Second)) {
			t.Fatal(r)
		}
		s := server.snapshot()[int(stage)-1]
		if s.DeliveryID != 1 || s.ConsumerTime != 20*time.Millisecond || s.DeliveryTime != 2*time.Second || s.Stage != stage {
			t.Fatal(s)
		}
	}
	if server.accept(feedbackReport{id: 2000, stage: VisualSubmitted}, now) {
		t.Fatal("accepted future delivery")
	}
	server.sent(1025, 4096, now)
	client.consumed(1025, now, now, now)
	if !errors.Is(client.mark(1, VisualPresented, now), ErrFrameStale) {
		t.Fatal("expired report not rejected")
	}
	if !server.accept(feedbackReport{id: 1, stage: VisualPresented}, now) {
		t.Fatal("late report must not fail session")
	}
	for _, bad := range []feedbackReport{{id: 0, stage: VisualSubmitted}, {id: 1, stage: 0}, {id: 1, stage: VisualPresented, delay: -1}} {
		if _, ok := parseFeedback(bad.encode()); ok {
			t.Fatal("invalid", bad)
		}
	}
}

func TestFeedbackPacingDoesNotTreatRTTAsConsumerDelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, tc := range []struct {
			stage VisualStage
			delay time.Duration
			slow  bool
		}{{VisualConsumed, time.Millisecond, false}, {VisualSubmitted, 200 * time.Millisecond, true}, {VisualPresented, 200 * time.Millisecond, true}} {
			tracker := new(feedbackTracker)
			r := newRateController(ServerConfig{Pacing: &PacingPolicy{}, VideoFPS: 30})
			r.feedback = tracker
			for i := 1; i <= 3; i++ {
				now := time.Now()
				tracker.sent(uint32(i), 8192, now.Add(-500*time.Millisecond))
				if !tracker.accept(feedbackReport{id: uint32(i), stage: tc.stage, delay: tc.delay}, now) {
					t.Fatal("accept")
				}
				r.observe(now.Add(-time.Millisecond), now.Add(-time.Millisecond), now, 8192, 1, false)
				time.Sleep(40 * time.Millisecond)
			}
			if tc.slow != (r.fps < 30) {
				t.Fatalf("stage %d slow %t fps %v", tc.stage, tc.slow, r.fps)
			}
			if r.quality != 80 || r.bitrate != 4_000_000 {
				t.Fatal("consumer delay must not lower quality")
			}
		}
	})
}

func TestVisualFeedbackOverRealSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var samples []PacingSample
		cfg := ServerConfig{AllowInput: true, AllowJPEG: true, Hybrid: &AdaptiveVideoPolicy{}, Pacing: &PacingPolicy{OnSample: func(p PacingSample) { samples = append(samples, p) }}}
		ctx, d, c, _ := connectJPEGTest(t, solid(t, 128, 96, 1), cfg, FeatureFrames|FeatureHybridVisual|FeatureVisualRaster|FeatureInput, nil)
		if !c.Features().Has(FeatureVisualFeedback) {
			t.Fatal("feedback not enabled by default")
		}
		v := nextJPEGTestVisual(t, ctx, c, VisualLossless)
		if v.DeliveryID == 0 {
			t.Fatal("missing delivery id")
		}
		time.Sleep(200 * time.Millisecond)
		if e := c.ReportPresentation(v.DeliveryID, VisualSubmitted); e != nil {
			t.Fatal(e)
		}
		if e := c.ReportPresentation(v.DeliveryID, VisualPresented); e != nil {
			t.Fatal(e)
		}
		synctest.Wait()
		// Feedback travels independently of input and never changes delta
		// reference semantics. A real key must reach the controlled desktop.
		if e := c.Input(ctx, desktop.Event{Kind: desktop.Key, Keysym: 65, Down: true}); e != nil {
			t.Fatal(e)
		}
		select {
		case e := <-d.Events():
			if e.Keysym != 65 {
				t.Fatal(e)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		v2 := publishJPEGTestVisual(t, ctx, d, c, solid(t, 128, 96, 2), VisualLossless)
		if v2.DeliveryID <= v.DeliveryID {
			t.Fatal("delivery order", v2.DeliveryID)
		}
		synctest.Wait()
		found := false
		for _, p := range samples {
			if p.Feedback[2].DeliveryID == v.DeliveryID && p.Feedback[2].Stage == VisualPresented && p.Feedback[2].ConsumerTime >= 200*time.Millisecond {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing actual host stage: %+v", samples)
		}
	})
}

func TestClientFeedbackTrimsOnlyStaleQueuedPictures(t *testing.T) {
	f := newClientFeedback()
	now := time.Now()
	for i := 1; i <= 4; i++ {
		f.consumed(uint32(i), now, now, now.Add(300*time.Millisecond))
	}
	if x := f.limit(8); x != 8 {
		t.Fatalf("decode time alone trimmed credit: %d", x)
	}
	for i := 5; i <= 6; i++ {
		f.consumed(uint32(i), now, now.Add(150*time.Millisecond), now.Add(350*time.Millisecond))
	}
	if x := f.limit(8); x != 1 {
		t.Fatalf("stale backlog did not trim credit: %d", x)
	}
	for i := 7; i <= 14; i++ {
		f.consumed(uint32(i), now, now.Add(time.Millisecond), now.Add(3*time.Millisecond))
	}
	if x := f.limit(8); x != 8 {
		t.Fatalf("fresh queue did not restore credit: %d", x)
	}
	if x := f.limit(2); x != 2 {
		t.Fatal("raised above host ceiling")
	}
}
