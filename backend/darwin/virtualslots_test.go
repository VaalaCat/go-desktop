package darwin

import "testing"

func TestVirtualReplacementReservations(t *testing.T) {
	var s virtualSlots
	if !s.reserve(1, false) || !s.busyOrOwns(99) || s.reserve(2, false) {
		t.Fatal("initial reservation")
	}
	s.created(1, 100)
	if !s.owns(100) || s.busyOrOwns(99) || s.reserve(1, true) {
		t.Fatal("identity isolation")
	}
	if !s.reserve(2, true) || s.reserve(3, true) {
		t.Fatal("bounded replacement")
	}
	s.release(2) // failed new open, old remains
	if !s.owns(100) || !s.reserve(2, true) {
		t.Fatal("old source not retained after failure")
	}
	s.created(2, 200)
	if !s.owns(100) || !s.owns(200) {
		t.Fatal("make-before-break")
	}
	s.release(1)
	if s.owns(100) || !s.owns(200) || !s.reserve(1, true) {
		t.Fatal("successful replacement")
	}
	s.created(1, 101)
	// Failed cleanup intentionally retains the slot.
	if s.reserve(3, true) {
		t.Fatal("failed cleanup cannot admit another display")
	}
	s.release(1)
	s.release(2)
	if !s.reserve(3, false) {
		t.Fatal("closed displays release reservation")
	}
}
