package hwcodec

import (
	"errors"
	"github.com/VaalaCat/go-desktop/frame"
	"image"
)

// nv12BGRA is explicit CPU readback conversion, not used by native surface
// or native-region encoding. Visible dimensions may be smaller than the
// underlying padded NV12 allocation. Pitch and plane offsets are separate.
func nv12BGRA(yPlane, uvPlane []byte, pitch, w, h int, fullRange, bt601 bool) (*frame.Buffer, error) {
	return YUV420BGRA(yPlane, uvPlane, nil, pitch, pitch, image.Rect(0, 0, w, h), fullRange, bt601)
}

// YUV420BGRA converts a cropped NV12 (no vPlane) or I420 image to BGRA.
func YUV420BGRA(yPlane, uPlane, vPlane []byte, pitch, chromaPitch int, crop image.Rectangle, fullRange, bt601 bool) (*frame.Buffer, error) {
	step, vOffset := 1, 0
	if vPlane == nil {
		step, vOffset, vPlane = 2, 1, uPlane
	}
	w, h := crop.Dx(), crop.Dy()
	chromaWidth := ((crop.Max.X + 1) / 2) * step
	if w <= 0 || h <= 0 || crop.Min.X < 0 || crop.Min.Y < 0 || pitch < crop.Max.X || chromaPitch < chromaWidth ||
		int64(crop.Max.Y-1)*int64(pitch)+int64(crop.Max.X) > int64(len(yPlane)) ||
		int64((crop.Max.Y-1)/2)*int64(chromaPitch)+int64(chromaWidth) > int64(min(len(uPlane), len(vPlane))) {
		return nil, errors.New("hwcodec: YUV420 readback outside plane")
	}
	out, e := frame.New(w, h, 0)
	if e != nil {
		return nil, e
	}
	clip := func(v int) byte { return byte(max(0, min(255, v))) }
	// BT.709/601 limited-range or full-range fixed-point conversion.
	yr, yo, rv, gu, gv, bu := 298, 16, 459, 55, 136, 541
	if bt601 {
		rv, gu, gv, bu = 409, 100, 208, 516
	}
	if fullRange {
		yr, yo, rv, gu, gv, bu = 256, 0, 403, 48, 120, 475
		if bt601 {
			rv, gu, gv, bu = 359, 88, 183, 454
		}
	}
	for y := 0; y < h; y++ {
		start := (crop.Min.Y+y)*pitch + crop.Min.X
		cy := yPlane[start : start+w]
		chroma := ((crop.Min.Y + y) / 2) * chromaPitch
		uRow, vRow := uPlane[chroma:chroma+chromaWidth], vPlane[chroma:chroma+chromaWidth]
		row := out.Row(y, 0, w)
		for x := 0; x < w; x++ {
			c := max(0, int(cy[x])-yo) * yr
			i := ((crop.Min.X + x) / 2) * step
			u, v := int(uRow[i])-128, int(vRow[i+vOffset])-128
			j := x * 4
			row[j], row[j+1], row[j+2], row[j+3] = clip((c+bu*u+128)>>8), clip((c-gu*u-gv*v+128)>>8), clip((c+rv*v+128)>>8), 255
		}
	}
	return out, nil
}
