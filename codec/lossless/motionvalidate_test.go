package lossless

import (
	"image"
	"math/rand"
	"testing"
)

func TestMotionPackedValidation(t *testing.T) {
	rng := rand.New(rand.NewSource(1749))
	for trial := 0; trial < 1500; trial++ {
		n := 1 + rng.Intn(260)
		m := make([]byte, (n+7)/8)
		s := make([]byte, (n+3)/4)
		rng.Read(m)
		rng.Read(s)
		if trial%3 == 0 {
			for i := range m {
				m[i] = 255
			}
			for i := range s {
				s[i] = 0xaa
			}
		}
		start := rng.Intn(n)
		end := start + rng.Intn(n-start+1)
		literal := true
		for i := start; i < end; i++ {
			literal = literal && (m[i>>3]&(1<<uint(i&7)) != 0)
		}
		if got := literalMaskRange(m, start, end); got != literal {
			t.Fatalf("mask range %d:%d got %t want %t", start, end, got, literal)
		}
		for code := byte(0); code < 2; code++ {
			excludes := true
			for i := start; i < end; i++ {
				excludes = excludes && (s[i>>2]>>uint((i&3)*2)&3 != code)
			}
			if got := selectorRangeExcludes(s, start, end, code); got != excludes {
				t.Fatalf("selector range %d:%d code %d got %t want %t", start, end, code, got, excludes)
			}
		}
		want, valid := 0, true
		for i := 0; i < len(s)*4; i++ {
			code := s[i>>2] >> uint((i&3)*2) & 3
			if code == 3 {
				valid = false
			}
			if code == 2 {
				want++
			}
		}
		got, ok := countSelectors(s)
		if ok != valid || ok && got != want {
			t.Fatalf("selector count got %d,%t want %d,%t", got, ok, want, valid)
		}
	}
}

func TestMotionExcludedSpans(t *testing.T) {
	r := image.Rect(-3, 4, 72, 13)
	for _, valid := range []image.Rectangle{r, image.Rect(0, 6, 67, 12), image.Rect(-3, 4, 22, 13), image.Rect(12, 5, 72, 13), image.Rect(-3, 5, 72, 7)} {
		seen := make([]bool, r.Dx()*r.Dy())
		if !checkOutsideReference(r, valid, func(start, end int) bool {
			if start < 0 || end < start || end > len(seen) {
				t.Fatal("invalid excluded span")
			}
			for i := start; i < end; i++ {
				if seen[i] {
					t.Fatal("overlapping excluded span")
				}
				seen[i] = true
			}
			return true
		}) {
			t.Fatal("valid span failed")
		}
		for i, got := range seen {
			p := image.Pt(r.Min.X+i%r.Dx(), r.Min.Y+i/r.Dx())
			if got == p.In(valid) {
				t.Fatalf("wrong exclusion at %v in %v", p, valid)
			}
		}
	}
}
