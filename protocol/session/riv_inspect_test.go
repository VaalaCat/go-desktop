package session

import (
	"github.com/VaalaCat/go-desktop/codec/lossless"
	"github.com/VaalaCat/go-desktop/frame"
	"io"
	"os"
	"testing"
)

func TestInspectDeltaFixture(t *testing.T) {
	path := os.Getenv("GO_DESKTOP_RIV_RGB")
	if path == "" {
		t.Skip()
	}
	f, e := os.Open(path)
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	read := func() *frame.Buffer {
		b, _ := frame.New(1920, 1080, 0)
		rgb := make([]byte, 1920*1080*3)
		if _, e := io.ReadFull(f, rgb); e != nil {
			t.Fatal(e)
		}
		for i, j := 0, 0; i < len(rgb); i, j = i+3, j+4 {
			b.Pix[j], b.Pix[j+1], b.Pix[j+2], b.Pix[j+3] = rgb[i+2], rgb[i+1], rgb[i], 255
		}
		return b
	}
	old := read()
	for i := 0; i < 3; i++ {
		cur := read()
		p := lossless.PlanDelta(old, cur, nil, maxFrameRects, true, true)
		var copied, repair int
		for _, v := range p.Copies {
			copied += v.Destination.Dx() * v.Destination.Dy()
		}
		for _, v := range p.Repairs {
			repair += v.Dx() * v.Dy()
		}
		t.Logf("plan prepared=%t damage=%d copied=%d repair=%d copies=%d repairs=%d", p.Prepared, len(p.Damage), copied, repair, len(p.Copies), len(p.Repairs))
		if len(p.Copies) > 0 {
			t.Log(p.Copies[:min(len(p.Copies), 5)])
		}
		old = cur
	}
}
