package framestore

import (
	"image"
	"testing"
	"time"
)

// Measure capture-store update itself, independent of transport and encoder.
// Every iteration changes a 256x128 box inside 1920x1080.
func BenchmarkStorePatch1080p(b *testing.B) {
	s := NewStore(0)
	defer s.Close()
	bounds := image.Rect(1300, 300, 1556, 428)
	p := make([]byte, bounds.Dx()*bounds.Dy()*4)
	q := make([]byte, len(p))
	for i := 0; i < len(q); i += 4 {
		q[i] = 255
	}
	if e := s.PublishBGRA(make([]byte, 1920*1080*4), 1920*4, 1920, 1080, time.Time{}); e != nil {
		b.Fatal(e)
	}
	b.ReportAllocs()
	b.SetBytes(int64(len(p)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		pixels := p
		if i%2 == 0 {
			pixels = q
		}
		if e := s.PublishPatch(pixels, bounds.Dx()*4, bounds, time.Time{}); e != nil {
			b.Fatal(e)
		}
	}
}
