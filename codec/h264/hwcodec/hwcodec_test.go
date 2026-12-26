package hwcodec

import (
	"context"
	hw "github.com/shibukawa/hwmediacodec"
	"image"
	"os"
	"testing"
	"time"
)

func TestHardwareProbe(t *testing.T) {
	if os.Getenv("GO_DESKTOP_GPU_PROBE") != "1" {
		t.Skip("requires explicit local hardware probe")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	caps, e := Probe(ctx)
	t.Logf("local capabilities=%+v err=%v", caps, e)
	if len(caps) == 0 {
		enc, e := EncoderFactory(Options{})(ctx, image.Pt(320, 180))
		if e == nil {
			enc.Close()
			t.Fatal("encoder opened without probed hardware")
		}
		t.Logf("hardware-only encoder correctly unavailable: %v", e)
	}
}
func TestCopyFrame(t *testing.T) {
	f := &hw.Frame{Width: 1, Height: 2, Format: hw.BGRA, Planes: [][]byte{{1, 2, 3, 0, 99, 99, 99, 99, 4, 5, 6, 0, 99, 99, 99, 99}}, Strides: []int{8}}
	b, e := copyFrame(f)
	if e != nil || len(b.Pix) != 8 || b.Pix[0] != 1 || b.Pix[4] != 4 || b.Pix[3] != 255 || b.Pix[7] != 255 {
		t.Fatal(b, e)
	}
}
