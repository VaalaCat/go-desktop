package frame

import (
	"bytes"
	"fmt"
	"testing"
)

func TestReduceColors(t *testing.T) {
	for _, tc := range []struct {
		depth ColorDepth
		want  []byte
		limit int
	}{
		{ColorDepthOriginal, []byte{122, 128, 237, 255}, 0},
		{ColorDepthRGB565, []byte{123, 130, 239, 255}, 0},
		{ColorDepthOffice, []byte{102, 153, 255, 255}, 256},
		{ColorDepthEconomy, []byte{175, 130, 234, 255}, 16},
	} {
		t.Run(fmt.Sprint(tc.depth), func(t *testing.T) {
			src, _ := New(129, 128, 0)
			for i := 0; i < len(src.Pix); i += 4 {
				src.Pix[i], src.Pix[i+1], src.Pix[i+2], src.Pix[i+3] = byte(i/4), byte(i/4>>2), byte(i/4>>6), 255
			}
			copy(src.Pix, []byte{122, 128, 237, 255})
			copy(src.Pix[src.Stride-4:], []byte{255, 255, 255, 255})
			old := bytes.Clone(src.Pix)
			got, err := tc.depth.ReduceColors(src)
			if err != nil {
				t.Fatal(err)
			}
			if (got == src) != (tc.depth == ColorDepthOriginal) {
				t.Fatal("original fast path or reduced buffer alias")
			}
			row := got.Row(0, 0, src.Width)
			if !bytes.Equal(row[:4], tc.want) || !bytes.Equal(row[len(row)-4:], []byte{255, 255, 255, 255}) || !bytes.Equal(src.Pix, old) {
				t.Fatalf("pixel=%v white=%v", row[:4], row[len(row)-4:])
			}
			if tc.limit != 0 {
				palette := map[[4]byte]bool{}
				for y := 0; y < src.Height; y++ {
					line := got.Row(y, 0, src.Width)
					for len(line) > 0 {
						palette[[4]byte(line)] = true
						line = line[4:]
					}
				}
				if n := len(palette); n > tc.limit || n < 2 {
					t.Fatal(n)
				}
			}
		})
	}
}

func BenchmarkColorDepth1080p(b *testing.B) {
	src, _ := New(1920, 1080, 0)
	dst, _ := New(1920, 1080, 0)
	for i := 0; i < len(src.Pix); i += 4 {
		src.Pix[i], src.Pix[i+1], src.Pix[i+2], src.Pix[i+3] = byte(i/4), byte(i/4>>4), byte(i/4>>8), 255
	}
	for _, d := range []ColorDepth{32, 16, 8, 4} {
		b.Run(fmt.Sprint(d), func(b *testing.B) {
			b.ReportAllocs()
			var table *[1 << 18]uint32
			switch d {
			case 8:
				table = officeColors()
			case 4:
				table = economyColors()
			}
			for b.Loop() {
				switch d {
				case 16:
					reduceRGB565(dst.Pix, src.Pix)
				case 8, 4:
					reducePalette(dst.Pix, src.Pix, table)
				}
			}
		})
	}
}
