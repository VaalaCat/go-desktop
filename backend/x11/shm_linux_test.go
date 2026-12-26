//go:build linux && !android

package x11

import (
	"bytes"
	"image"
	"os"
	"testing"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/shm"
	"github.com/jezek/xgb/xproto"
)

func TestSHMDisplayTrustBoundary(t *testing.T) {
	for _, d := range []string{":0", "unix:0", "unix/:0"} {
		if !localUnixDisplay(d) {
			t.Fatalf("local Unix display not recognized: %s", d)
		}
	}
	for _, d := range []string{"localhost:0", "127.0.0.1:0", "remote.example:0", "tcp/localhost:0"} {
		if localUnixDisplay(d) {
			t.Fatalf("SHM may disclose id to remote display: %s", d)
		}
	}
}

// Dedicated X fixture only. Probe MIT-SHM directly even if the fixture uses
// TCP because the sandbox cannot bind Unix sockets. Never do this against a
// caller's forwarded or arbitrary X server. Actual provider restricts to Unix.
func TestOwnedX11MITSHMReadback(t *testing.T) {
	display := os.Getenv("GO_DESKTOP_TEST_X11_DISPLAY")
	if display == "" || os.Getenv("GO_DESKTOP_TEST_X11_OWNED") != "1" {
		t.Skip("requires an explicitly test-owned X fixture")
	}
	c, e := xgb.NewConnDisplay(display)
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	root := xproto.Setup(c).DefaultScreen(c)
	if root.WidthInPixels != 800 || root.HeightInPixels != 600 {
		t.Fatal("wrong fixture dimensions")
	}
	if e = shm.Init(c); e != nil {
		t.Skipf("MIT-SHM not advertised: %v", e)
	}
	if _, e = shm.QueryVersion(c).Reply(); e != nil {
		t.Skipf("MIT-SHM query unavailable: %v", e)
	}
	r := &shmReadback{c: c, available: true}
	defer r.release(true)
	box := image.Rect(0, 0, 128, 64)
	if e := r.ensure(box.Dx() * box.Dy() * 4); e != nil {
		t.Skipf("MIT-SHM attachment unavailable: %v", e)
	}
	pix, ok := r.read(root.Root, box)
	if !ok {
		t.Fatal("MIT-SHM image after successful attach unavailable")
	}
	normal, e := xproto.GetImage(c, xproto.ImageFormatZPixmap, xproto.Drawable(root.Root), 0, 0, 128, 64, ^uint32(0)).Reply()
	if e != nil || normal == nil {
		t.Fatal("GetImage comparison failed", e)
	}
	for i := 0; i < len(pix); i += 4 {
		if !bytes.Equal(pix[i:i+3], normal.Data[i:i+3]) {
			t.Fatalf("shared memory pixels mismatch at %d", i/4)
		}
	}
	t.Log("actual MIT-SHM shared bytes RGB-match normal GetImage")
}
