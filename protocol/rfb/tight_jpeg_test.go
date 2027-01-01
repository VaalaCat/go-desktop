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
			rightDiff := false
			for y := 0; y < 360; y++ {
				if !bytes.Equal(next.Row(y, 320, 320), u.Buffer.Row(y, 320, 320)) {
					rightDiff = true
					break
				}
			}
			if rightDiff {
				assertPixels(t, next, request(t, s.c, image.Rect(320, 0, 640, 360), true).Buffer)
			} else {
				assertPixels(t, next, u.Buffer)
			}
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

// Two photograph-like regions with a flat UI divider. Update the right
// region alone past the idle interval; the left must be refined in the same
// update, without turning the moving right into an expensive exact repair.
func TestTightJPEGIndependentQuietRepair(t *testing.T) {
	base, _ := frame.New(800, 320, 0)
	for i := 3; i < len(base.Pix); i += 4 {
		base.Pix[i] = 255
	}
	l, r := image.Rect(0, 0, 320, 320), image.Rect(480, 0, 800, 320)
	draw := func(b *frame.Buffer, area image.Rectangle, phase int) {
		for y := area.Min.Y; y < area.Max.Y; y++ {
			row := b.Row(y, area.Min.X, area.Dx())
			for x := 0; x < area.Dx(); x++ {
				row[x*4+0] = byte((x*3 + y*2 + phase) % 256)
				row[x*4+1] = byte((x + y*5 + phase*2) % 256)
				row[x*4+2] = byte((x*7 + y + phase*3) % 256)
			}
		}
	}
	same := func(a, b *frame.Buffer, r image.Rectangle) bool {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			if !bytes.Equal(a.Row(y, r.Min.X, r.Dx()), b.Row(y, r.Min.X, r.Dx())) {
				return false
			}
		}
		return true
	}
	s := connectTest(t, base, ClientConfig{AllowNone: true, PreferTight: true, JPEGQuality: 50}, ServerConfig{AllowNone: true, AllowJPEG: true}, false)
	assertPixels(t, base, request(t, s.c, base.Bounds(), false).Buffer)
	f := base.Clone()
	draw(f, l, 13)
	draw(f, r, 23)
	if e := s.d.Publish(f); e != nil {
		t.Fatal(e)
	}
	u := request(t, s.c, f.Bounds(), true)
	if same(f, u.Buffer, l) || same(f, u.Buffer, r) {
		t.Fatal("both moving photos should be approximate")
	}
	if !same(f, u.Buffer, image.Rect(320, 0, 480, 320)) {
		t.Fatal("UI divider was blurred")
	}
	time.Sleep(tightJPEGIdleRepair + 20*time.Millisecond)
	f2 := f.Clone()
	draw(f2, r, 55)
	if e := s.d.Publish(f2); e != nil {
		t.Fatal(e)
	}
	u = request(t, s.c, f2.Bounds(), true)
	if !same(f2, u.Buffer, l) {
		t.Fatal("quiet left not refined independently")
	}
	if same(f2, u.Buffer, r) {
		t.Fatal("moving right not approximate")
	}
	assertPixels(t, f2, request(t, s.c, f2.Bounds(), true).Buffer)
}

func TestTightJPEGRegionDeadlinesAndExactCopies(t *testing.T) {
	now := time.Now()
	l, r := image.Rect(0, 0, 100, 100), image.Rect(200, 0, 300, 100)
	bounds := l.Union(r)
	var s tightJPEGRepair
	s.commit([]image.Rectangle{l}, []image.Rectangle{l}, now)
	s.commit([]image.Rectangle{r}, []image.Rectangle{r}, now.Add(200*time.Millisecond))
	if d := s.deadline(bounds); !d.Equal(now.Add(tightJPEGIdleRepair)) {
		t.Fatal(d)
	}
	due := s.due(bounds, []image.Rectangle{r}, now.Add(260*time.Millisecond), false)
	if len(due) != 1 || due[0] != l {
		t.Fatal(due)
	}
	if s.safeCopies([]copyOp{{rect: r, offset: image.Pt(-200, 0)}}) {
		t.Fatal("copied lossy left")
	}
	if !s.safeCopies([]copyOp{{rect: l, offset: image.Pt(100, 0)}}) {
		t.Fatal("unrelated exact source not reusable")
	}
	s.commit(due, nil, now.Add(260*time.Millisecond))
	if s.intersects(l) || !s.intersects(r) {
		t.Fatal(s.pending)
	}
}

func TestTightJPEGQualityPressure(t *testing.T) {
	var p jpegPressure
	p.observe(jpegWriteMeter{bytes: 65536, blocked: 150 * time.Millisecond})
	if q := p.quality(70); q != 60 {
		t.Fatal(q)
	}
	p.observe(jpegWriteMeter{bytes: 4, blocked: time.Second})
	if q := p.quality(70); q != 60 {
		t.Fatal(q)
	}
	for range 3 {
		p.observe(jpegWriteMeter{bytes: 65536, blocked: time.Millisecond})
	}
	if q := p.quality(70); q != 70 {
		t.Fatal(q)
	}
	if q := p.quality(20); q != 20 {
		t.Fatal(q)
	}
}
