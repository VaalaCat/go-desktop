package windows

import (
	"errors"
	"image"
	"testing"

	"github.com/VaalaCat/go-desktop/desktop"
)

func tc(id uint32, ph desktop.ContactPhase, x, y int) desktop.TouchContact {
	return desktop.TouchContact{ID: id, Phase: ph, Position: image.Pt(x, y)}
}
func TestDigitizerTouchFrameModel(t *testing.T) {
	s := make(digitizerTouchState)
	origin := image.Pt(50, 100)
	s, a, e := s.plan([]desktop.TouchContact{tc(123, desktop.ContactDown, 1, 2), tc(7, desktop.ContactDown, 10, 20)}, origin)
	if e != nil || len(a) != 2 || a[0].point != image.Pt(51, 102) || a[1].point != image.Pt(60, 120) || a[0].flags&pointerDown == 0 || a[1].flags&pointerDown == 0 {
		t.Fatal(s, a, e)
	}
	n, m, e := s.plan([]desktop.TouchContact{tc(7, desktop.ContactMove, 12, 25)}, origin)
	if e != nil || len(n) != 2 || len(m) != 2 || m[0].point != a[0].point || m[1].point != image.Pt(62, 125) || m[0].flags&pointerUpdate == 0 {
		t.Fatal(n, m, e)
	}
	s, a, e = n.plan([]desktop.TouchContact{tc(123, desktop.ContactUp, 1, 2)}, origin)
	if e != nil || len(s) != 1 || len(a) != 2 || a[0].flags != pointerUp || a[1].flags&pointerContact == 0 {
		t.Fatal(s, a, e)
	}
	n, a, e = s.plan([]desktop.TouchContact{tc(7, desktop.ContactCancel, 0, 0)}, origin)
	if e != nil || len(n) != 0 || len(a) != 1 || a[0].flags != pointerUp|pointerCanceled || a[0].point != image.Pt(62, 125) {
		t.Fatal(n, a, e)
	}
	if _, _, e = s.plan([]desktop.TouchContact{tc(8, desktop.ContactMove, 1, 2)}, origin); !errors.Is(e, desktop.ErrInvalidContact) {
		t.Fatal(e)
	}
}
func TestDigitizerPenModel(t *testing.T) {
	s := digitizerPenState{}
	p := desktop.PenEvent{ID: 9, Phase: desktop.ContactHover, Position: image.Pt(1, 2)}
	s, flags, _, e := s.plan(p, image.Point{})
	if e != nil || !s.active || s.down || flags != pointerRange|pointerUpdate {
		t.Fatal(s, flags, e)
	}
	p.Phase = desktop.ContactDown
	s, flags, _, e = s.plan(p, image.Point{})
	if e != nil || !s.down || flags&pointerDown == 0 {
		t.Fatal(s, flags, e)
	}
	p.Phase = desktop.ContactMove
	p.Position = image.Pt(4, 5)
	s, flags, _, e = s.plan(p, image.Point{})
	if e != nil || s.point != p.Position || flags&pointerUpdate == 0 {
		t.Fatal(s, flags, e)
	}
	p.Phase = desktop.ContactUp
	s, _, _, e = s.plan(p, image.Point{})
	if e != nil || s.down || !s.active {
		t.Fatal(s, e)
	}
	p.Phase = desktop.ContactLeave
	s, _, _, e = s.plan(p, image.Point{})
	if e != nil || s.active {
		t.Fatal(s, e)
	}
}
