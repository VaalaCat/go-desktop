package rfb

import (
	"bytes"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/frame"
)

func TestTightJPEGOptInAndExactIdleRepair(t *testing.T) {
	f, e := os.Open(filepath.Join(runtime.GOROOT(), "src", "image", "testdata", "video-001.jpeg"))
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	photo, e := jpeg.Decode(f)
	if e != nil {
		t.Fatal(e)
	}
	base, _ := frame.New(640, 360, 0)
	for i := 0; i < len(base.Pix); i += 4 {
		base.Pix[i], base.Pix[i+1], base.Pix[i+2], base.Pix[i+3] = 25, 30, 35, 255
	}
	next := base.Clone()
	r := image.Rect(160, 48, 640, 360)
	pb := photo.Bounds()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		row := next.Row(y, r.Min.X, r.Dx())
		for x := 0; x < r.Dx(); x++ {
			rr, gg, bb, _ := photo.At(pb.Min.X+x*pb.Dx()/r.Dx(), pb.Min.Y+(y-r.Min.Y)*pb.Dy()/r.Dy()).RGBA()
			row[x*4], row[x*4+1], row[x*4+2] = byte(bb>>8), byte(gg>>8), byte(rr>>8)
		}
	}
	for y := 10; y < 24; y++ {
		row := next.Row(y, 10, 16)
		for i := 0; i < len(row); i += 4 {
			row[i+2] = 200
		}
	}
	for _, tc := range []struct {
		name    string
		server  bool
		quality int
		lossy   bool
	}{
		{"no-server-consent", false, 50, false},
		{"no-client-quality", true, 0, false},
		{"negotiated", true, 50, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := connectTest(t, base, ClientConfig{AllowNone: true, PreferTight: true, JPEGQuality: tc.quality}, ServerConfig{AllowNone: true, AllowJPEG: tc.server}, false)
			assertPixels(t, base, request(t, s.c, base.Bounds(), false).Buffer)
			if e := s.d.Publish(next); e != nil {
				t.Fatal(e)
			}
			u := request(t, s.c, next.Bounds(), true)
			if !tc.lossy {
				assertPixels(t, next, u.Buffer)
				return
			}
			if bytes.Equal(next.Pix, u.Buffer.Pix) {
				t.Fatal("expected JPEG candidate on large photographic region")
			}
			// Independently verify the unchanged/changed UI area is exact.
			for y := 0; y < 360; y++ {
				if !bytes.Equal(next.Row(y, 0, 150), u.Buffer.Row(y, 0, 150)) {
					t.Fatal("small UI area blurred at row", y)
				}
			}
			// First repair only the left part of the lossy region. The
			// other side must remain pending for the viewer's next request.
			left := image.Rect(0, 0, 320, 360)
			u = request(t, s.c, left, true)
			for y := 0; y < 360; y++ {
				if !bytes.Equal(next.Row(y, 0, 320), u.Buffer.Row(y, 0, 320)) {
					t.Fatal("partial repair mismatch", y)
				}
			}
			assertPixels(t, next, request(t, s.c, image.Rect(320, 0, 640, 360), true).Buffer)
			// A new JPEG update followed by a stationary full incremental
			// request must automatically refine after the idle deadline.
			next2 := next.Clone()
			for y := r.Min.Y; y < r.Max.Y; y++ {
				row := next2.Row(y, r.Min.X, r.Dx())
				for x := 0; x < len(row); x += 4 {
					row[x+1] ^= 31
				}
			}
			if e := s.d.Publish(next2); e != nil {
				t.Fatal(e)
			}
			u = request(t, s.c, next2.Bounds(), true)
			if bytes.Equal(next2.Pix, u.Buffer.Pix) {
				t.Fatal("expected JPEG for second large change")
			}
			assertPixels(t, next2, request(t, s.c, next2.Bounds(), true).Buffer)
		})
	}
}

func TestTightJPEGPartialExactRepairRetiresOnlyCoveredArea(t *testing.T) {
	var s tightJPEGRepair
	r := image.Rect(0, 0, 100, 100)
	half := image.Rect(0, 0, 50, 100)
	s.commit([]image.Rectangle{r}, []image.Rectangle{r}, time.Now())
	s.commit([]image.Rectangle{half}, nil, time.Now())
	if s.intersects(half) || !s.intersects(image.Rect(50, 0, 100, 100)) {
		t.Fatal(s.pending)
	}
	s.commit([]image.Rectangle{r}, nil, time.Now())
	if len(s.pending) != 0 {
		t.Fatal("repair not retired", s.pending)
	}
}
