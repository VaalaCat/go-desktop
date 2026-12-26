package hwcodec

import (
	"image"
	"testing"
)

func TestMFEncodeQueueDelayedReorderAndRelease(t *testing.T) {
	q := newMFEncodeQueue(image.Pt(640, 360))
	releases := 0
	for i := int64(0); i < 3; i++ {
		if err := q.accept(mfEncodeItem{timestamp: i * 100, pts: 1000 + i, reset: i == 0, release: func() { releases++ }}); err != nil {
			t.Fatal(err)
		}
	}
	if releases != 0 || q.Len() != 3 {
		t.Fatal("premature release")
	}
	// Read output out-of-order; actual PTS not latest input.
	i, err := q.match(100)
	if err != nil || q.items[i].pts != 1001 || q.items[i].reset {
		t.Fatal("bad correlation", i, err)
	}
	q.remove(i)
	if _, err = q.match(100); err == nil {
		t.Fatal("duplicate output accepted")
	}
	if _, err = q.match(999); err == nil {
		t.Fatal("unknown output accepted")
	}
	i, err = q.match(0)
	if err != nil || q.items[i].pts != 1000 || !q.items[i].reset {
		t.Fatal("lost discontinuity")
	}
	q.remove(i)
	if q.Len() != 1 || releases != 2 {
		t.Fatal("unexpected lease accounting")
	}
	q.clear()
	q.clear()
	if releases != 3 || q.Len() != 0 {
		t.Fatal("shutdown leaked/double released")
	}
}

func TestMFEncodeQueueBoundedAdmission(t *testing.T) {
	q := newMFEncodeQueue(image.Pt(7680, 4320))
	if q.limit >= mfMaxQueuedEncodes || q.limit < 1 {
		t.Fatal("texture byte budget not applied", q.limit)
	}
	for i := 0; i < q.limit; i++ {
		if err := q.accept(mfEncodeItem{timestamp: int64(i)}); err != nil {
			t.Fatal(err)
		}
	}
	if !q.Full() || q.accept(mfEncodeItem{timestamp: 100}) == nil {
		t.Fatal("over-admitted")
	}
	q.remove(0)
	if q.Full() {
		t.Fatal("capacity not restored")
	}
	if err := q.accept(mfEncodeItem{timestamp: 100}); err != nil {
		t.Fatal(err)
	}
}

func TestMFEncodeQueueDuplicateAndExactTime(t *testing.T) {
	q := newMFEncodeQueue(image.Pt(640, 360))
	if err := q.accept(mfEncodeItem{timestamp: 1234, pts: 50}); err != nil {
		t.Fatal(err)
	}
	if err := q.accept(mfEncodeItem{timestamp: 1234, pts: 51}); err == nil {
		t.Fatal("duplicate admission")
	}
	if _, err := q.match(1235); err == nil {
		t.Fatal("guessed output timestamp")
	}
	if q.Len() != 1 {
		t.Fatal("failed admission mutated queue")
	}
}
