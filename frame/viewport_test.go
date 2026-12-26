package frame

import (
	"image"
	"testing"
)

func TestViewportFitAndRender(t *testing.T) {
	sz := image.Pt(3840, 2160)
	v, e := NewViewport(sz, image.Pt(320, 240))
	if e != nil || v.Content != image.Rect(0, 30, 320, 210) {
		t.Fatal(v, e)
	}
	b, _ := New(sz.X, sz.Y, 0)
	for y := 0; y < b.Height; y++ {
		for x := 0; x < b.Width; x++ {
			i := y*b.Stride + x*4
			b.Pix[i], b.Pix[i+1], b.Pix[i+2], b.Pix[i+3] = 32, 100, 200, 255
		}
	}
	r, e := v.Render(b)
	if e != nil || r.Bounds() != image.Rect(0, 0, 320, 240) {
		t.Fatal(r, e)
	}
	for y := 0; y < 240; y++ {
		row := r.Row(y, 0, 320)
		for x := 0; x < 320; x++ {
			i := x * 4
			want := [4]byte{32, 100, 200, 255}
			if y < 30 || y >= 210 {
				want = [4]byte{0, 0, 0, 255}
			}
			if [4]byte(row[i:i+4]) != want {
				t.Fatal(x, y)
			}
		}
	}
	if _, ok := v.ToSource(image.Pt(0, 0)); ok {
		t.Fatal("letterbox mapped")
	}
	if p, ok := v.ToSource(image.Pt(160, 120)); !ok || p != image.Pt(1926, 1086) {
		t.Fatal(p, ok)
	}
	if p, ok := v.ToOutput(image.Pt(1926, 1086)); !ok || p != image.Pt(160, 120) {
		t.Fatal(p, ok)
	}
	id, _ := NewViewport(sz, sz)
	x, e := id.Render(b)
	if e != nil || x != b {
		t.Fatal("identity copied", e)
	}
	for _, invalid := range []image.Point{{0, 1}, {-1, 100}, {65536, 1}, {8000, 8000}} {
		if _, e := NewViewport(sz, invalid); e == nil {
			t.Fatal(invalid)
		}
	}
}
func TestViewportBilinearCenterAndAlpha(t *testing.T) {
	b, _ := New(2, 2, 0)
	copy(b.Pix, []byte{0, 0, 0, 255, 100, 0, 0, 255, 0, 100, 0, 255, 100, 100, 100, 255})
	v, _ := NewViewport(image.Pt(2, 2), image.Pt(1, 1))
	out, e := v.Render(b)
	if e != nil || [4]byte(out.Row(0, 0, 1)) != [4]byte{50, 50, 25, 255} {
		t.Fatal(out, e)
	}
}
func BenchmarkViewport4KTo320x240(b *testing.B) {
	src, _ := New(3840, 2160, 0)
	v, _ := NewViewport(src.Bounds().Size(), image.Pt(320, 240))
	b.ReportAllocs()
	for b.Loop() {
		_, e := v.Render(src)
		if e != nil {
			b.Fatal(e)
		}
	}
}

func TestScaledViewport(t *testing.T) {
	for _, tc := range []struct {
		name         string
		source, want image.Point
		scale        int
	}{
		{"half", image.Pt(1920, 1080), image.Pt(960, 540), 50},
		{"round both axes", image.Pt(1280, 720), image.Pt(640, 360), 50},
		{"rounded without padding", image.Pt(14, 10), image.Pt(10, 6), 75},
		{"minimum", image.Pt(1, 1), image.Pt(2, 2), 1},
		{"identity keeps odd size", image.Pt(13, 9), image.Pt(13, 9), 100},
		{"invalid scale", image.Pt(14, 10), image.Point{}, 101},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, e := NewScaledViewport(tc.source, tc.scale, image.Point{})
			if tc.want == (image.Point{}) {
				if e == nil {
					t.Fatal("accepted invalid scale")
				}
				return
			}
			if e != nil || v.Output != tc.want || v.Content != (image.Rectangle{Max: tc.want}) {
				t.Fatalf("viewport=%v, err=%v", v, e)
			}
			b, _ := New(tc.source.X, tc.source.Y, 0)
			for i := 0; i < len(b.Pix); i += 4 {
				copy(b.Pix[i:], []byte{32, 100, 200, 255})
			}
			p, e := v.Render(b)
			if e != nil {
				t.Fatal(e)
			}
			for y := range tc.want.Y {
				for x := range tc.want.X {
					if px := [4]byte(p.Row(y, x, 1)); px != [4]byte{32, 100, 200, 255} {
						t.Fatalf("pixel %v: %v", image.Pt(x, y), px)
					}
				}
			}
			if tc.scale == 100 && p != b {
				t.Fatal("identity copied")
			}
		})
	}
}
