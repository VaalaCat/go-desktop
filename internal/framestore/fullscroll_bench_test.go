package framestore

import (
	"bytes"
	"context"
	"fmt"
	"github.com/VaalaCat/go-desktop/codec/lossless"
	"github.com/VaalaCat/go-desktop/frame"
	"image"
	"testing"
	"time"
)

func scrollFixture(w, h int) []byte {
	p := make([]byte, w*h*4)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i := (y*w + x) * 4
			c := uint32(0x182b42)
			if x >= 64 && x < w-64 && y%16 < 8 && y >= 16 {
				c = 0x305060 + uint32(y/16*2032&0x5f7f9f)
			}
			p[i], p[i+1], p[i+2] = byte(c), byte(c>>8), byte(c>>16)
		}
	}
	return p
}
func scrollNext(prior []byte, w, h, dy, seq int) []byte {
	p := make([]byte, len(prior))
	copy(p, prior[dy*w*4:])
	c := uint32(0x20466b + (seq*33031)&0xffffff)
	for i := (h - dy) * w * 4; i < len(p); i += 4 {
		p[i], p[i+1], p[i+2] = byte(c), byte(c>>8), byte(c>>16)
	}
	for i := 3; i < len(p); i += 4 {
		p[i] = 0
	}
	return p
}
func BenchmarkStoreFullScroll1080p(b *testing.B) {
	const w, h, dy = 1920, 1080, 16
	for _, compare := range []bool{false, true} {
		name := "publish"
		if compare {
			name = "publish_and_shift_row_equal"
		}
		b.Run(name, func(b *testing.B) {
			s := NewStore(0)
			defer s.Close()
			p := scrollFixture(w, h)
			if e := s.PublishOwnedBGRA(p, w, h, time.Time{}); e != nil {
				b.Fatal(e)
			}
			prior, _, _ := s.PixelSnapshot(context.Background())
			b.ReportAllocs()
			b.ResetTimer()
			for n := 0; n < b.N; n++ {
				b.StopTimer()
				p = scrollNext(p, w, h, dy, n)
				b.StartTimer()
				if e := s.PublishOwnedBGRA(p, w, h, time.Time{}); e != nil {
					b.Fatal(e)
				}
				next, _, _ := s.PixelSnapshot(context.Background())
				if next.Sequence == prior.Sequence {
					b.Fatal("no visual update")
				}
				if compare {
					for y := 0; y < h-dy; y++ {
						if !bytes.Equal(prior.Buffer.Row(y+dy, 0, w), next.Buffer.Row(y, 0, w)) {
							b.Fatal("wrong shifted row")
						}
					}
				}
				prior = next
			}
		})
	}
}
func BenchmarkStoreOwnedFullStatic1080p(b *testing.B) {
	const w, h = 1920, 1080
	s := NewStore(0)
	defer s.Close()
	p := scrollFixture(w, h)
	if e := s.PublishOwnedBGRA(p, w, h, time.Time{}); e != nil {
		b.Fatal(e)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		p = scrollFixture(w, h)
		b.StartTimer()
		if e := s.PublishOwnedBGRA(p, w, h, time.Time{}); e != nil {
			b.Fatal(e)
		}
	}
}

// Compare both capture representations with the exact same current motion
// planner in one binary; the old variant mirrors the P18 owned full path.
func BenchmarkStoreFullScrollPlanDelta1080p(b *testing.B) {
	const w, h, dy = 1920, 1080, 16
	bounds := image.Rect(0, 0, w, h)
	for _, reuse := range []bool{false, true} {
		b.Run(fmt.Sprintf("reuse=%t", reuse), func(b *testing.B) {
			p := scrollFixture(w, h)
			opaque(p)
			prior := rowsFromFlat(&frame.Buffer{Pix: p, Width: w, Height: h, Stride: w * 4})
			b.ReportAllocs()
			b.ResetTimer()
			for n := 0; n < b.N; n++ {
				b.StopTimer()
				p = scrollNext(p, w, h, dy, n)
				b.StartTimer()
				var hints []image.Rectangle
				var next *rows
				if reuse {
					opaque(p)
					hints, next = prior.ownedFull(p)
				} else {
					hints = prior.plan(p, w*4, bounds)
					opaque(p)
				}
				if next == nil {
					next = rowsFromFlat(&frame.Buffer{Pix: p, Width: w, Height: h, Stride: w * 4})
				}
				plan := lossless.PlanDelta(prior, next, mergeBands(hints), 256, true, true)
				if len(plan.Copies) == 0 {
					b.Fatal("no exact copy for fixture")
				}
				prior = next
			}
		})
	}
}
