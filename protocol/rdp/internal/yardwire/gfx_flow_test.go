package rdp

import (
	"testing"
	"time"
)

func TestGFXFlowHighRTTSmallUpdatesAndBoundedLargePictures(t *testing.T) {
	now := time.Unix(100, 0)
	var f gfxFlow
	f.record(1, 4096, now)
	age, ok := f.acknowledge(1, 0, now.Add(300*time.Millisecond))
	if !ok || age != 300*time.Millisecond {
		t.Fatal(age, ok)
	}
	now = now.Add(300 * time.Millisecond)
	if got := f.credit(now, 33*time.Millisecond); got != 8 {
		t.Fatal(got)
	}
	for id := uint32(2); id <= 9; id++ {
		if !f.canSend(now, 33*time.Millisecond) {
			t.Fatal("small updates starved", id)
		}
		f.record(id, 4096, now)
	}
	if f.canSend(now, 33*time.Millisecond) {
		t.Fatal("credit exceeded")
	}
	f.acknowledge(9, 0, now.Add(300*time.Millisecond))
	f.record(10, 400<<10, now.Add(300*time.Millisecond))
	if f.canSend(now.Add(400*time.Millisecond), 33*time.Millisecond) {
		t.Fatal("oversized pictures queued")
	}
	f.acknowledge(10, 256<<10, now.Add(time.Second))
	if f.credit(now.Add(time.Second), 33*time.Millisecond) != 1 {
		t.Fatal("ignored decoder queue")
	}
}
func TestGFXFlowNoRunawayWithoutACK(t *testing.T) {
	now := time.Unix(100, 0)
	var f gfxFlow
	f.record(1, 500<<10, now)
	for id := uint32(2); id < 100; id++ {
		now = now.Add(4 * time.Second)
		if !f.canSend(now, 33*time.Millisecond) {
			t.Fatal("sparse compatibility probe absent")
		}
		f.record(id, 500<<10, now)
		if f.canSend(now.Add(100*time.Millisecond), 33*time.Millisecond) {
			t.Fatal("timeout became unlimited send")
		}
	}
	if len(f.sent) > gfxMaxAckSamples {
		t.Fatal("unbounded ACK history")
	}
	f.acknowledge(99, gfxSuspendAck, now)
	if len(f.sent) != 0 || !f.canSend(now, 33*time.Millisecond) {
		t.Fatal("suspend not honored")
	}
	f.record(100, 1, now)
	if len(f.sent) != 0 {
		t.Fatal("suspended ACK history")
	}
	f.acknowledge(100, 0, now)
	if f.suspended || !f.canSend(now, 33*time.Millisecond) {
		t.Fatal("ACK did not resume")
	}
	f.record(101, 4096, now)
	f.acknowledge(10000, 0, now)
	if f.lastAcked != 100 {
		t.Fatal("future ACK accepted")
	}
}
