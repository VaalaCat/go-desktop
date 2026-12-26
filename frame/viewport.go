package frame

import (
	"fmt"
	"image"
)

// Viewport maps an immutable capture to an output that may include letterbox padding.
// Coordinates use pixel centers; the same mapping is used for pointer input.
// It does not change the captured display or perform a full-size readback.
type Viewport struct {
	Source, Output image.Point
	Content        image.Rectangle
	x, y           []sampleAxis
}

type sampleAxis struct {
	lo, hi, weight int // 8-bit fractional weight of hi
}

// NewViewport creates an aspect-preserving fit, or an identity fast path.
func NewViewport(source, output image.Point) (*Viewport, error) {
	if !validViewportSize(source) || !validViewportSize(output) {
		return nil, fmt.Errorf("frame: invalid viewport %v -> %v", source, output)
	}
	w, h := output.X, output.Y
	if int64(source.X)*int64(h) > int64(source.Y)*int64(w) {
		h = max(1, int(int64(w)*int64(source.Y)/int64(source.X)))
	} else {
		w = max(1, int(int64(h)*int64(source.X)/int64(source.Y)))
	}
	p := image.Pt((output.X-w)/2, (output.Y-h)/2)
	return newViewport(source, output, image.Rectangle{Min: p, Max: p.Add(image.Pt(w, h))}), nil
}

// NewScaledViewport scales to a percentage of the source, then fits within
// nonzero maximum dimensions. It fills the output without letterboxing.
func NewScaledViewport(source image.Point, percent int, maxSize image.Point) (*Viewport, error) {
	if percent < 1 || percent > 100 || !validViewportSize(source) || maxSize.X < 0 || maxSize.Y < 0 || maxSize.X > 65535 || maxSize.Y > 65535 {
		return nil, fmt.Errorf("frame: invalid scaled viewport %v at %d%% within %v", source, percent, maxSize)
	}
	num, den := int64(percent), int64(100)
	if maxSize.X > 0 && int64(maxSize.X)*den < int64(source.X)*num {
		num, den = int64(maxSize.X), int64(source.X)
	}
	if maxSize.Y > 0 && int64(maxSize.Y)*den < int64(source.Y)*num {
		num, den = int64(maxSize.Y), int64(source.Y)
	}
	output := source
	if num < den {
		output = image.Pt(max(2, int(int64(source.X)*num/den)&^1), max(2, int(int64(source.Y)*num/den)&^1))
		if !validViewportSize(output) {
			return nil, fmt.Errorf("frame: invalid scaled output %v", output)
		}
	}
	return newViewport(source, output, image.Rectangle{Max: output}), nil
}

func validViewportSize(p image.Point) bool {
	return p.X > 0 && p.Y > 0 && p.X <= 65535 && p.Y <= 65535 && int64(p.X)*int64(p.Y) <= DefaultMaxPixels
}

func newViewport(source, output image.Point, content image.Rectangle) *Viewport {
	v := &Viewport{Source: source, Output: output, Content: content}
	if source != output {
		v.x = axis(source.X, content.Dx())
		v.y = axis(source.Y, content.Dy())
	}
	return v
}
func axis(src, dst int) []sampleAxis {
	a := make([]sampleAxis, dst)
	for i := range a {
		q := max(int64(0), min(int64(src-1)*256, (int64(2*i+1)*int64(src)*128)/int64(dst)-128))
		lo := int(q / 256)
		a[i] = sampleAxis{lo, min(src-1, lo+1), int(q % 256)}
	}
	return a
}
func center(p, src, dst int) int {
	return min(dst-1, int(int64(2*p+1)*int64(dst)/(2*int64(src))))
}

// ToSource returns false for black letterbox padding.
func (v *Viewport) ToSource(p image.Point) (image.Point, bool) {
	if !p.In(v.Content) {
		return image.Point{}, false
	}
	p = p.Sub(v.Content.Min)
	return image.Pt(center(p.X, v.Content.Dx(), v.Source.X), center(p.Y, v.Content.Dy(), v.Source.Y)), true
}
func (v *Viewport) ToOutput(p image.Point) (image.Point, bool) {
	if !p.In(image.Rectangle{Max: v.Source}) {
		return image.Point{}, false
	}
	return v.Content.Min.Add(image.Pt(center(p.X, v.Source.X, v.Content.Dx()), center(p.Y, v.Source.Y, v.Content.Dy()))), true
}

// Render returns the source unchanged for identity views. Scaling samples
// only two rows per output row, never materializing the full source image.
// A fresh opaque output is immutable after publication.
func (v *Viewport) Render(src PixelReader) (PixelReader, error) {
	if src == nil || src.Bounds() != (image.Rectangle{Max: v.Source}) {
		return nil, fmt.Errorf("frame: viewport source geometry changed")
	}
	if v.Source == v.Output {
		return src, nil
	}
	out, e := New(v.Output.X, v.Output.Y, 0)
	if e != nil {
		return nil, e
	}
	for i := 3; i < len(out.Pix); i += 4 {
		out.Pix[i] = 255
	}
	var aScratch, bScratch []byte
	if _, ok := src.(ScratchPixelReader); ok {
		aScratch = make([]byte, v.Source.X*4)
		bScratch = make([]byte, v.Source.X*4)
	}
	for dy, ay := range v.y {
		a := scratchRow(src, ay.lo, 0, v.Source.X, aScratch)
		b := a
		if ay.hi != ay.lo && ay.weight != 0 {
			b = scratchRow(src, ay.hi, 0, v.Source.X, bScratch)
		}
		row := out.Row(dy+v.Content.Min.Y, v.Content.Min.X, v.Content.Dx())
		for dx, ax := range v.x {
			x0, x1 := ax.lo*4, ax.hi*4
			w0, w1 := 256-ax.weight, ax.weight
			for c := 0; c < 3; c++ {
				t := int(a[x0+c])*w0 + int(a[x1+c])*w1
				bot := int(b[x0+c])*w0 + int(b[x1+c])*w1
				row[dx*4+c] = byte((t*(256-ay.weight) + bot*ay.weight + 32768) >> 16)
			}
		}
	}
	return out, nil
}
