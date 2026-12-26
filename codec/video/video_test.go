package video

import (
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
	"image"
	"testing"
)

func TestNativeCropGeometry(t *testing.T) {
	c := EncoderConfig{Codec: media.H265, Native: true, Size: image.Pt(64, 48), SourceSize: image.Pt(128, 96), Region: image.Rect(16, 16, 80, 64)}
	c, e := c.Normalize()
	if e != nil {
		t.Fatal(e)
	}
	s, e := frame.NewSurface(frame.SurfaceDesc{Kind: frame.SurfaceD3D11Texture, Format: frame.SurfaceBGRA, Size: c.SourceSize}, frame.D3D11TextureHandle{}, nil, func() {})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	if e = (Input{Surface: s, TimeScale: c.TimeScale}).Validate(c); e != nil {
		t.Fatal(e)
	}
	for _, mutate := range []func(*EncoderConfig){func(c *EncoderConfig) { c.Native = false }, func(c *EncoderConfig) { c.Region = image.Rect(80, 60, 144, 108) }, func(c *EncoderConfig) { c.Size = image.Pt(32, 32) }, func(c *EncoderConfig) { c.SourceSize = image.Point{} }} {
		x := c
		mutate(&x)
		if _, e = x.Normalize(); e == nil {
			t.Fatal("invalid crop accepted", x)
		}
	}
}
