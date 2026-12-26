package session

import (
	"bytes"
	"github.com/VaalaCat/go-desktop/frame"
	"image"
	"testing"
)

func TestSparseFrameFullAreaNegotiated(t *testing.T) {
	a, _ := frame.New(640, 360, 0)
	for y := 0; y < a.Height; y++ {
		for x := 0; x < a.Width; x++ {
			p := a.Row(y, x, 1)
			p[0], p[1], p[2], p[3] = byte(x*y), byte(x), byte(y), 255
		}
	}
	b := a.Clone()
	for i := 0; i < 360; i++ {
		b.Row(i, (i*17)%640, 1)[1] ^= 255
	}
	prev := frame.PixelFrame{Buffer: a, Sequence: 1}
	cur := frame.PixelFrame{Buffer: b, Sequence: 2, DamageBase: 1, Damage: []image.Rectangle{b.Bounds()}}
	enc := FrameEncoder{EnableCopy: true, EnableSparse: true}
	d := FrameDecoder{EnableCopy: true, EnableSparse: true}
	start, err := enc.Encode(prev, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = d.Apply(start); err != nil {
		t.Fatal(err)
	}
	data, err := enc.EncodeAgainst(cur, prev)
	if err != nil {
		t.Fatal(err)
	}
	if testWireMode(data, 0) != frameSparse {
		t.Fatalf("mode %d, bytes %d", testWireMode(data, 0), len(data))
	}
	got, err := d.Apply(data)
	if err != nil || !bytes.Equal(got.Buffer.Pix, b.Pix) {
		t.Fatal(err)
	}
	legacy := FrameDecoder{EnableCopy: true}
	if _, err = legacy.Apply(start); err != nil {
		t.Fatal(err)
	}
	if _, err = legacy.Apply(data); err == nil {
		t.Fatal("legacy accepted unnegotiated codec")
	}
	if legacy.last.Sequence != 1 {
		t.Fatal("failed packet advanced baseline")
	}
}
