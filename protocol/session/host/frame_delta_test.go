package host

import (
	"bytes"
	"errors"
	"io"
	"testing"

	"github.com/VaalaCat/go-desktop/frame"
)

func TestOrderedExactDeltaAndResize(t *testing.T) {
	a, err := NewServer(1024, 100000, 160, 120, true, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := NewClient(1024, 100000, true, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	p := bytes.Repeat([]byte{10, 20, 30, 255}, 160*120)
	if err = a.PublishFrame(p, 160, 120); err != nil {
		t.Fatal(err)
	}
	pumpHost(t, a, b, func() bool { return b.FrameInfo().Sequence >= 2 })
	packed := make([]byte, len(p))
	rendered := make([]byte, len(p))
	apply := func(d frame.PixelDelta) {
		if d.Full {
			rendered = make([]byte, d.Width*d.Height*4)
		}
		off := 0
		for _, r := range d.Rectangles {
			for y := r.Min.Y; y < r.Max.Y; y++ {
				n := r.Dx() * 4
				i := (y*d.Width + r.Min.X) * 4
				copy(rendered[i:i+n], packed[off:off+n])
				off += n
			}
		}
		if !bytes.Equal(rendered, p) {
			t.Fatal("pixel mismatch after packed update")
		}
	}
	if d, e := b.CopyFrameDelta(0, packed[:1]); !errors.Is(e, io.ErrShortBuffer) || d.Bytes != len(p) {
		t.Fatalf("short initial: %+v %v", d, e)
	}
	d, err := b.CopyFrameDelta(0, packed)
	if err != nil || !d.Full {
		t.Fatalf("initial: %+v %v", d, err)
	}
	apply(d)
	p[(17*160+9)*4] ^= 255
	if err = a.PublishFrame(p, 160, 120); err != nil {
		t.Fatal(err)
	}
	seq := d.Sequence
	pumpHost(t, a, b, func() bool { return b.FrameInfo().Sequence > seq })
	if d, e := b.CopyFrameDelta(seq, nil); !errors.Is(e, io.ErrShortBuffer) || d.Full || d.Bytes >= len(p) {
		t.Fatalf("short incremental: %+v %v", d, e)
	}
	d, err = b.CopyFrameDelta(seq, packed)
	if err != nil || d.Full || d.Base != seq {
		t.Fatalf("incremental: %+v %v", d, err)
	}
	apply(d)
	// Stale base must not silently send an insufficient delta.
	p[(18*160+19)*4] ^= 255
	if err = a.PublishFrame(p, 160, 120); err != nil {
		t.Fatal(err)
	}
	seq = d.Sequence
	pumpHost(t, a, b, func() bool { return b.FrameInfo().Sequence > seq })
	d, err = b.CopyFrameDelta(seq-1, packed)
	if err != nil || !d.Full {
		t.Fatalf("stale base: %+v %v", d, err)
	}
	apply(d)
	// Resize, including pending credit and actual geometry.
	p = bytes.Repeat([]byte{4, 5, 6, 255}, 96*72)
	if err = a.PublishFrame(p, 96, 72); err != nil {
		t.Fatal(err)
	}
	seq = d.Sequence
	pumpHost(t, a, b, func() bool { return b.FrameInfo().Sequence > seq })
	d, err = b.CopyFrameDelta(seq, packed)
	if err != nil || !d.Full || d.Width != 96 || d.Height != 72 {
		t.Fatalf("resize: %+v %v", d, err)
	}
	apply(d)
}
