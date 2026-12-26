package client

import (
	"bytes"
	"context"
	"errors"
	"image"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/codec/h264"
)

// The reference decoder fixture is deliberately test-only. Production never
// spawns ffmpeg, and requires a caller supplied decoder factory for AVC.
type referenceH264Decoder struct {
	ffmpeg string
	data   []byte
	closed bool
}

func (d *referenceH264Decoder) Decode(ctx context.Context, au []byte) (*image.YCbCr, error) {
	d.data = append(d.data, au...)
	cmd := exec.CommandContext(ctx, d.ffmpeg, "-nostdin", "-v", "error", "-threads", "1", "-f", "h264", "-i", "pipe:0", "-pix_fmt", "yuv420p", "-f", "rawvideo", "pipe:1")
	cmd.Stdin = bytes.NewReader(d.data)
	out, e := cmd.Output()
	if e != nil {
		return nil, e
	}
	const w, h = 320, 180
	const n = w * h * 3 / 2
	if len(out) < n || len(out)%n != 0 {
		return nil, errors.New("invalid reference output")
	}
	last := out[len(out)-n:]
	p := image.NewYCbCr(image.Rect(0, 0, w, h), image.YCbCrSubsampleRatio420)
	copy(p.Y, last)
	copy(p.Cb, last[w*h:])
	copy(p.Cr, last[w*h+w*h/4:])
	return p, nil
}
func (d *referenceH264Decoder) Close() error { d.closed = true; return nil }
func fixtureAUs(data []byte) [][]byte {
	var pos []int
	for i := 0; i+5 <= len(data); i++ {
		if data[i] != 0 || data[i+1] != 0 {
			continue
		}
		n := i + 2
		if data[n] == 0 {
			n++
		}
		if data[n] == 1 && data[n+1]&31 == 9 {
			pos = append(pos, i)
			i = n
		}
	}
	if len(pos) != 2 {
		return nil
	}
	return [][]byte{data[:pos[1]], data[pos[1]:]}
}
func TestGFXH264FactoryReferenceDecode(t *testing.T) {
	ffmpeg, e := exec.LookPath("ffmpeg")
	if e != nil {
		t.Skip("reference ffmpeg test adapter unavailable")
	}
	b, e := os.ReadFile("../../../codec/h264/hwcodec/testdata/synthetic-2frames.h264")
	if e != nil {
		t.Fatal(e)
	}
	aus := fixtureAUs(b)
	if len(aus) != 2 {
		t.Fatal("expected two access units")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c := &Client{}
	var d *referenceH264Decoder
	opts := c.videoOptions(ctx, ClientConfig{Timeout: 5 * time.Second, H264Decoder: func(context.Context) (h264.YCbCrDecoder, error) {
		d = &referenceH264Decoder{ffmpeg: ffmpeg}
		return d, nil
	}})
	if opts.H264 == nil {
		t.Fatal("H264 not advertised")
	}
	v, e := opts.H264()
	if e != nil {
		t.Fatal(e)
	}
	p1, e := v.Decode(aus[0])
	if e != nil || p1 == nil {
		t.Fatalf("first picture: %v", e)
	}
	p2, e := v.Decode(aus[1])
	if e != nil || p2 == nil {
		t.Fatalf("second picture: %v", e)
	}
	if p1.Rect != image.Rect(0, 0, 320, 180) || p2.Rect != p1.Rect || bytes.Equal(p1.Y, p2.Y) || c.GFXVideoUpdates() != 2 {
		t.Fatal("expected two distinct decoded planar pictures")
	}
	if e = v.Close(); e != nil || !d.closed {
		t.Fatal("decoder not closed")
	}
	if _, e = v.Decode(aus[0]); e == nil {
		t.Fatal("closed decoder reused")
	}
	if c.videoOptions(ctx, ClientConfig{}).H264 != nil {
		t.Fatal("default AVC advertised")
	}
	t.Log("PASS opt-in GFX factory consumed two actual H264 access units and returned independent 4:2:0 pictures; ffmpeg is test-only")
}
func TestYCbCrBounds(t *testing.T) {
	p := image.NewYCbCr(image.Rect(0, 0, 33, 17), image.YCbCrSubsampleRatio420)
	if e := validateYCbCr(p); e != nil {
		t.Fatal(e)
	}
	p.YStride = 1 << 60
	if e := validateYCbCr(p); e == nil {
		t.Fatal("overflowing stride accepted")
	}
	for _, v := range []*image.YCbCr{
		image.NewYCbCr(image.Rect(1, 0, 33, 17), image.YCbCrSubsampleRatio420),
		image.NewYCbCr(image.Rect(0, 0, 33, 17), image.YCbCrSubsampleRatio444),
		{Rect: image.Rect(0, 0, 65535, 65535), SubsampleRatio: image.YCbCrSubsampleRatio420},
	} {
		if e := validateYCbCr(v); e == nil {
			t.Fatalf("invalid layout %+v accepted", v)
		}
	}
}
