package hwcodec

import (
	"errors"
	"github.com/VaalaCat/go-desktop/frame"
)

// nv12BGRA is explicit CPU readback conversion, not used by native surface
// or native-region encoding. Visible dimensions may be smaller than the
// underlying padded NV12 allocation. Pitch and plane offsets are separate.
func nv12BGRA(yPlane, uvPlane []byte, pitch, w, h int, fullRange, bt601 bool) (*frame.Buffer, error) {
	if w <= 0 || h <= 0 || pitch < w || pitch < ((w+1)/2)*2 || len(yPlane) < w || len(uvPlane) < ((w+1)/2)*2 ||
		h > 1 && pitch > (len(yPlane)-w)/(h-1) || ((h+1)/2) > 1 && pitch > (len(uvPlane)-((w+1)/2)*2)/(((h+1)/2)-1) {
		return nil, errors.New("hwcodec: NV12 readback outside plane")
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
		cy := yPlane[y*pitch : y*pitch+w]
		uv := uvPlane[(y/2)*pitch:]
		row := out.Row(y, 0, w)
		for x := 0; x < w; x++ {
			c := max(0, int(cy[x])-yo) * yr
			u, v := int(uv[(x/2)*2])-128, int(uv[(x/2)*2+1])-128
			j := x * 4
			row[j], row[j+1], row[j+2], row[j+3] = clip((c+bu*u+128)>>8), clip((c-gu*u-gv*v+128)>>8), clip((c+rv*v+128)>>8), 255
		}
	}
	return out, nil
}
