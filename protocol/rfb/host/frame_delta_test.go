package host

import (
	"bytes"
	"errors"
	"io"
	"runtime"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/frame"
)

func TestRFBHostDeltaSkippedFramesAndResize(t *testing.T) {
	a, e := NewServerWithOptions(1024, 100000, 160, 120, true, MetadataOptions{})
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	b, e := NewClientWithOptions(1024, 100000, true, MetadataOptions{ContinuousUpdates: true})
	if e != nil {
		t.Fatal(e)
	}
	defer b.Close()
	var ab, ba []byte
	pump := func(a, b *Session, p *[]byte) {
		if len(*p) == 0 {
			var buf [1024]byte
			*p = append((*p)[:0], buf[:a.Drain(buf[:])]...)
		}
		if len(*p) > 0 {
			n, e := b.Feed(*p)
			if n < 0 {
				t.Fatal(e)
			}
			*p = (*p)[n:]
		}
	}
	until := func(fn func() bool) {
		deadline := time.Now().Add(5 * time.Second)
		for !fn() {
			pump(a, b, &ab)
			pump(b, a, &ba)
			runtime.Gosched()
			if time.Now().After(deadline) {
				t.Fatal("pump timeout")
			}
		}
	}
	p := bytes.Repeat([]byte{11, 22, 33, 255}, 160*120)
	if e = a.PublishFrame(p, 160, 120); e != nil {
		t.Fatal(e)
	}
	until(func() bool { return b.FrameInfo().Sequence != 0 })
	packed := make([]byte, len(p))
	var rendered []byte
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
	if d, err := b.CopyFrameDelta(0, packed[:1]); !errors.Is(err, io.ErrShortBuffer) || d.Bytes != len(p) {
		t.Fatalf("short initial: %+v %v", d, err)
	}
	d, e := b.CopyFrameDelta(0, packed)
	if e != nil || !d.Full {
		t.Fatalf("initial: %+v %v", d, e)
	}
	apply(d)
	base := d.Sequence
	// Publish two separate patches without reading the first. The bounded
	// damage trail must cover both on the next atomic snapshot.
	for _, index := range []int{(5*160 + 5) * 4, (90*160 + 130) * 4} {
		p[index] ^= 255
		seq := b.FrameInfo().Sequence
		if e = a.PublishFrame(p, 160, 120); e != nil {
			t.Fatal(e)
		}
		until(func() bool { return b.FrameInfo().Sequence > seq })
	}
	d, e = b.CopyFrameDelta(base, packed)
	if e != nil || d.Full || d.Base != base || d.Bytes >= len(p) {
		t.Fatalf("skipped: %+v %v", d, e)
	}
	apply(d)
	legacy := make([]byte, len(p))
	if _, e = b.CopyFrame(legacy); e != nil || !bytes.Equal(legacy, p) {
		t.Fatal("legacy full API regressed", e)
	}
	p = bytes.Repeat([]byte{87, 65, 43, 255}, 96*72)
	seq := d.Sequence
	if e = a.PublishFrame(p, 96, 72); e != nil {
		t.Fatal(e)
	}
	until(func() bool { return b.FrameInfo().Sequence > seq })
	d, e = b.CopyFrameDelta(seq, packed)
	if e != nil || !d.Full || d.Width != 96 || d.Height != 72 {
		t.Fatalf("resize: %+v %v", d, e)
	}
	apply(d)
}
