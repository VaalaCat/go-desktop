package checkpattern

import (
	"github.com/VaalaCat/go-desktop/frame"
	"testing"
)

func TestTransition(t *testing.T) {
	a, _ := frame.New(32, 32, 0)
	b, _ := frame.New(32, 32, 0)
	for i := 0; i < len(a.Pix); i += 4 {
		copy(a.Pix[i:i+4], []byte{200, 20, 230, 255})
		copy(b.Pix[i:i+4], []byte{65, 220, 15, 255})
	}
	if Count(a, Magenta) != 1024 || Transition(a, b) != 1024 || Transition(a, a) != 0 || Transition(b, a) != 0 {
		t.Fatal("invalid pattern detection")
	}
}

func TestResumeTransition(t *testing.T) {
	a, _ := frame.New(16, 16, 0)
	b, _ := frame.New(16, 16, 0)
	for i := 0; i < len(a.Pix); i += 4 {
		copy(a.Pix[i:i+4], []byte{0, 255, 0, 255})
		copy(b.Pix[i:i+4], []byte{255, 255, 0, 255})
	}
	if Count(b, Cyan) != 256 || Between(a, b, Green, Cyan) != 256 || Between(a, a, Green, Cyan) != 0 {
		t.Fatal("resume color not distinguished")
	}
}

func TestIntroducedRejectsPreexistingColor(t *testing.T) {
	old, _ := frame.New(32, 32, 0)
	for i := 0; i < len(old.Pix)/2; i += 4 {
		copy(old.Pix[i:i+4], []byte{255, 0, 255, 255})
	}
	a := old.Clone()
	b := old.Clone()
	for i := 0; i < len(a.Pix); i += 4 {
		copy(a.Pix[i:i+4], []byte{255, 0, 255, 255})
		copy(b.Pix[i:i+4], []byte{0, 255, 0, 255})
	}
	if Introduced(old, old, Magenta) != 0 {
		t.Fatal("stale baseline matched")
	}
	if n := Introduced(old, a, Magenta); n != 512 {
		t.Fatalf("new A pixels: %d", n)
	}
	if n := IntroducedTransition(old, a, b, Magenta, Green); n != 512 {
		t.Fatalf("new A->B pixels: %d", n)
	}
}
