// Package visual contains content analysis shared by desktop graphics adapters.
// It does not own capture, codecs, a session or a transport.
package visual

import (
	"encoding/binary"
	"image"

	"github.com/VaalaCat/go-desktop/frame"
)

// Content is a conservative, sampled description of pixel structure. It is
// not semantic recognition: an uncertain region may still contain text.
type Content uint8

const (
	Continuous Content = iota
	Structured
)

// Classify samples flat runs and color diversity, rather than equating a large
// dirty rectangle with video. The bounded probe is independent of resolution.
func Classify(src frame.PixelReader, r image.Rectangle) Content {
	if src == nil || r.Empty() || !r.In(src.Bounds()) {
		return Continuous
	}
	const grid = 16
	var colors [17]uint32
	used, equal, comparisons := 0, 0, 0
	nx, ny := min(grid, r.Dx()), min(grid, r.Dy())
	for iy := 0; iy < ny; iy++ {
		y := r.Min.Y + (2*iy+1)*r.Dy()/(2*ny)
		row := src.Row(y, r.Min.X, r.Dx())
		var down []byte
		if y+1 < r.Max.Y {
			down = src.Row(y+1, r.Min.X, r.Dx())
		}
		for ix := 0; ix < nx; ix++ {
			x := (2*ix + 1) * r.Dx() / (2 * nx)
			p := binary.LittleEndian.Uint32(row[x*4:]) & 0xffffff
			if used < len(colors) {
				i := 0
				for i < used && colors[i] != p {
					i++
				}
				if i == used {
					colors[used] = p
					used++
				}
			}
			if x+1 < r.Dx() {
				comparisons++
				if p == binary.LittleEndian.Uint32(row[(x+1)*4:])&0xffffff {
					equal++
				}
			}
			if down != nil {
				comparisons++
				if p == binary.LittleEndian.Uint32(down[x*4:])&0xffffff {
					equal++
				}
			}
		}
	}
	if used < len(colors) || comparisons > 0 && equal*10 >= comparisons*6 {
		return Structured
	}
	return Continuous
}

// Region describes a non-overlapping rectangle and its sampled structure.
type Region struct {
	Rect    image.Rectangle
	Content Content
}

// Partition returns a disjoint cover. It keeps homogeneous areas together;
// when content types differ, it separates contiguous runs of similar cells.
// It never drops pixels, changes geometry or infers a dirty rectangle.
func Partition(src frame.PixelReader, bounds image.Rectangle, cell int) []Region {
	if src == nil || bounds.Empty() || !bounds.In(src.Bounds()) || cell <= 0 {
		return nil
	}
	cols := (bounds.Dx() + cell - 1) / cell
	rows := (bounds.Dy() + cell - 1) / cell
	classes := make([]Content, cols*rows)
	for y := range rows {
		for x := range cols {
			r := image.Rect(bounds.Min.X+x*cell, bounds.Min.Y+y*cell, min(bounds.Min.X+(x+1)*cell, bounds.Max.X), min(bounds.Min.Y+(y+1)*cell, bounds.Max.Y))
			classes[y*cols+x] = Classify(src, r)
		}
	}
	var out []Region
	// Merge identical horizontal runs vertically, preserving a bounded
	// deterministic order. Different classes are never combined.
	for y := range rows {
		for x := 0; x < cols; {
			start, class := x, classes[y*cols+x]
			for x++; x < cols && classes[y*cols+x] == class; x++ {
			}
			r := image.Rect(bounds.Min.X+start*cell, bounds.Min.Y+y*cell, min(bounds.Min.X+x*cell, bounds.Max.X), min(bounds.Min.Y+(y+1)*cell, bounds.Max.Y))
			merged := false
			for i := len(out) - 1; i >= 0; i-- {
				p := &out[i]
				if p.Content == class && p.Rect.Min.X == r.Min.X && p.Rect.Max.X == r.Max.X && p.Rect.Max.Y == r.Min.Y {
					p.Rect.Max.Y = r.Max.Y
					merged = true
					break
				}
			}
			if !merged {
				out = append(out, Region{Rect: r, Content: class})
			}
		}
	}
	return out
}
