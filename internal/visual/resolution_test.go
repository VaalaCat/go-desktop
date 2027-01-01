package visual

import (
	"testing"
	"time"
)

func TestResolutionBudgetHysteresis(t *testing.T) {
	r := NewResolutionBudget(60)
	now := time.Unix(100, 0)
	observe := func(stress, recover bool, dt time.Duration) {
		now = now.Add(dt)
		r.Observe(now, stress, recover)
	}
	observe(true, false, 300*time.Millisecond)
	observe(true, false, 100*time.Millisecond)
	observe(true, false, 100*time.Millisecond)
	if r.Scale() != 100 {
		t.Fatal("short burst reduced resolution")
	}
	observe(true, false, 500*time.Millisecond)
	if r.Scale() != 85 {
		t.Fatal(r.Scale())
	}
	for i := 0; i < 4; i++ {
		observe(true, false, 500*time.Millisecond)
	}
	if r.Scale() != 70 {
		t.Fatal(r.Scale())
	}
	for i := 0; i < 4; i++ {
		observe(true, false, 500*time.Millisecond)
	}
	if r.Scale() != 60 {
		t.Fatal("floor", r.Scale())
	}
	for i := 0; i < 5; i++ {
		observe(false, true, 500*time.Millisecond)
	}
	if r.Scale() != 60 {
		t.Fatal("premature recovery")
	}
	observe(false, true, 500*time.Millisecond)
	if r.Scale() != 75 {
		t.Fatal("slow recovery", r.Scale())
	}
	if yes, delay := r.Idle(now, true); yes || delay != 1500*time.Millisecond {
		t.Fatal(yes, delay)
	}
	if yes, _ := r.Idle(now.Add(time.Second), false); yes {
		t.Fatal("changed source")
	}
	if yes, delay := r.Idle(now.Add(2*time.Second), true); yes || delay != 1500*time.Millisecond {
		t.Fatal(yes, delay)
	}
	if yes, _ := r.Idle(now.Add(4*time.Second), true); !yes || r.Scale() != 100 {
		t.Fatal("stationary restore", yes, r.Scale())
	}
}

func TestResolutionBudgetFixed(t *testing.T) {
	r := NewResolutionBudget(100)
	for i := 0; i < 20; i++ {
		r.Observe(time.Unix(int64(i), 0), true, false)
	}
	if r.Scale() != 100 {
		t.Fatal(r.Scale())
	}
}
