package session

import (
	"testing"
	"time"
)

func TestInteractiveDefaultsAndExactOptOut(t *testing.T) {
	adaptive := interactiveServerConfig(ServerConfig{AllowJPEG: true})
	if adaptive.Hybrid == nil || adaptive.Pacing == nil {
		t.Fatal("adaptive defaults missing")
	}
	r := newRateController(adaptive)
	if r.targetPictureLatency != 120*time.Millisecond || r.proactiveLatency {
		t.Fatal("default path blindly probes lossy")
	}
	if newRateController(interactiveServerConfig(ServerConfig{})) != nil {
		t.Fatal("exact path changed")
	}
	r = newRateController(ServerConfig{AllowJPEG: true, Pacing: &PacingPolicy{DisablePictureLatency: true}})
	if r.targetPictureLatency != 0 {
		t.Fatal("opt-out ignored")
	}
	r = newRateController(ServerConfig{AllowJPEG: true, Pacing: &PacingPolicy{TargetPictureLatency: 120 * time.Millisecond}})
	if !r.proactiveLatency {
		t.Fatal("explicit latency preference lost")
	}
}

func TestDeliveryBudgetDisambiguatesRTTAndSerialization(t *testing.T) {
	target := 120 * time.Millisecond
	now := time.Unix(1000, 0)
	var d deliveryBudget
	id := uint32(1)
	feed := func(n int, delay, consumer time.Duration) {
		d.observe(VisualFeedback{DeliveryID: id, Stage: VisualConsumed, Bytes: n, DeliveryTime: delay + consumer, ConsumerTime: consumer}, now, target)
		id++
		now = now.Add(20 * time.Millisecond)
	}
	// Fast but distant link: 300 ms delivery on tiny and substantial frames.
	feed(4000, 300*time.Millisecond, 0)
	for range 3 {
		feed(200<<10, 310*time.Millisecond, 50*time.Millisecond)
	}
	if got := d.budget(now, target); got != normalJPEGEntryBytes {
		t.Fatal("pure propagation or renderer delay reduced quality", got)
	}
	if !d.canSustain(300<<10, now, target) {
		t.Fatal("fast path not recognized")
	}
	// Slow buffered transport with the same propagation reference.
	feed(4000, 300*time.Millisecond, 0)
	feed(64<<10, 800*time.Millisecond, 10*time.Millisecond)
	if got := d.budget(now, target); got != normalJPEGEntryBytes {
		t.Fatal("one large delayed frame was mistaken for sustained pressure", got)
	}
	feed(64<<10, 790*time.Millisecond, 10*time.Millisecond)
	if got := d.budget(now, target); got < 8<<10 || got > 16<<10 {
		t.Fatal("size-dependent pressure missed", got)
	}
	feed(64<<10, 310*time.Millisecond, 0)
	if got := d.budget(now, target); got == normalJPEGEntryBytes {
		t.Fatal("one fast sample erased weak-link pressure")
	}
	for range 2 {
		feed(64<<10, 310*time.Millisecond, 0)
	}
	if got := d.budget(now, target); got != normalJPEGEntryBytes {
		t.Fatal("healthy recovery did not restore budget")
	}
}
