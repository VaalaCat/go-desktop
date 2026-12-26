package session

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"testing"

	"github.com/VaalaCat/go-desktop/frame"
)

func TestVisualRasterWire(t *testing.T) {
	buf := solid(t, 1034, 1038, 32)
	area := image.Rect(3, 7, 1034, 1038)
	previous := solid(t, 1034, 1038, 12)
	full, err := prepareRaster(frame.PixelFrame{Buffer: buf, Sequence: 42}, previous, []image.Rectangle{area}, MaxPayloadBytes)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(full[:4], []byte{4, 0, 0, 0}) {
		t.Fatalf("visual header = %v", full[:4])
	}
	b := full[4:]
	if got := binary.BigEndian.Uint64(b); got != 42 || binary.BigEndian.Uint16(b[8:]) != 1034 || binary.BigEndian.Uint16(b[10:]) != 1038 || binary.BigEndian.Uint16(b[12:]) != 4 {
		t.Fatalf("JPEG header = %x", b[:14])
	}
	if got := b[14:22]; !bytes.Equal(got, []byte{0, 3, 0, 7, 4, 0, 4, 0}) {
		t.Fatalf("first rectangle header = %x", got)
	}
	u, err := parseRasterUpdate(b, 1034*1038, len(b))
	if err != nil || u.Sequence != 42 || u.Size != image.Pt(1034, 1038) || len(u.Rects) != 4 {
		t.Fatalf("parseRasterUpdate: seq=%d size=%v rects=%d error=%v", u.Sequence, u.Size, len(u.Rects), err)
	}
	for i, want := range []image.Rectangle{
		image.Rect(3, 7, 1027, 1031), image.Rect(1027, 7, 1034, 1031),
		image.Rect(3, 1031, 1027, 1038), image.Rect(1027, 1031, 1034, 1038),
	} {
		got := u.Rects[i]
		if got.Rect != want {
			t.Fatalf("tile %d = %v, want %v", i, got.Rect, want)
		}
		img, err := got.Decode()
		if err != nil || img.Bounds().Size() != want.Size() {
			t.Fatalf("JPEG %d did not decode at tile size: %v", i, err)
		}
		r, g, blue, _ := img.At(0, 0).RGBA()
		if r <= g || g <= blue {
			t.Fatalf("JPEG %d did not preserve RGB channel order: %d %d %d", i, r, g, blue)
		}
	}
	if encoded, err := encodeRasterUpdate(u, len(b)); err != nil || !bytes.Equal(encoded, b) {
		t.Fatalf("JPEG round trip: %v", err)
	}
	if _, err := encodeRasterUpdate(u, len(b)-1); !errors.Is(err, ErrProtocol) {
		t.Fatalf("encode with short limit = %v", err)
	}
	for _, tc := range []struct {
		name             string
		edit             func([]byte) []byte
		maxPixels, limit int
	}{
		{"zero sequence", func(p []byte) []byte { clear(p[:8]); return p }, frame.DefaultMaxPixels, len(b)},
		{"truncated header", func(p []byte) []byte { return p[:13] }, frame.DefaultMaxPixels, len(b)},
		{"truncated data", func(p []byte) []byte { return p[:len(p)-1] }, frame.DefaultMaxPixels, len(b)},
		{"out of bounds tile", func(p []byte) []byte { binary.BigEndian.PutUint16(p[14:], 100); return p }, frame.DefaultMaxPixels, len(b)},
		{"tile JPEG dimensions mismatch", func(p []byte) []byte { binary.BigEndian.PutUint16(p[18:], 1023); return p }, frame.DefaultMaxPixels, len(b)},
		{"trailing byte", func(p []byte) []byte { return append(p, 0) }, frame.DefaultMaxPixels, len(b) + 1},
		{"payload limit", nil, frame.DefaultMaxPixels, len(b) - 1},
		{"pixel limit", nil, 1034*1038 - 1, len(b)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := bytes.Clone(b)
			if tc.edit != nil {
				p = tc.edit(p)
			}
			if _, err := parseRasterUpdate(p, tc.maxPixels, tc.limit); !errors.Is(err, ErrProtocol) {
				t.Fatalf("parseRasterUpdate = %v, want ErrProtocol", err)
			}
		})
	}
	c := Client{n: negotiation{features: FeatureHybridVisual | FeatureVisualRaster, pixels: frame.DefaultMaxPixels, limit: MaxPayloadBytes}, visualMode: VisualRaster, visualSeq: 42, decoder: FrameDecoder{last: frame.Frame{Buffer: buf, Sequence: 41}}}
	if _, err := c.applyVisual(full); !errors.Is(err, ErrProtocol) {
		t.Fatalf("duplicate JPEG sequence = %v, want ErrProtocol", err)
	}
}

func TestMixedRasterExactSmallAndLossyPhoto(t *testing.T) {
	base := solid(t, 384, 256, 12)
	next := noisyVisual(base, image.Rect(128, 0, 384, 256), 1)
	// Thin foreground UI changes beside a dense moving region.
	small := image.Rect(4, 4, 24, 20)
	for y := small.Min.Y; y < small.Max.Y; y++ {
		row := next.Row(y, small.Min.X, small.Dx())
		for i := 0; i < len(row); i += 4 {
			row[i+2] = 210
		}
	}
	body, e := prepareRaster(frame.PixelFrame{Buffer: next, Sequence: 2}, base, []image.Rectangle{small, image.Rect(128, 0, 384, 256)}, MaxPayloadBytes)
	if e != nil {
		t.Fatal(e)
	}
	v, e := parseRasterUpdate(body[4:], frame.DefaultMaxPixels, MaxPayloadBytes)
	if e != nil || len(v.Rects) != 2 {
		t.Fatal(v, e)
	}
	if v.Rects[0].Codec != RasterPNG || v.Rects[1].Codec != RasterJPEG {
		t.Fatalf("unexpected codecs %v, %v", v.Rects[0].Codec, v.Rects[1].Codec)
	}
	img, e := v.Rects[0].Decode()
	if e != nil {
		t.Fatal(e)
	}
	for y := 0; y < small.Dy(); y++ {
		for x := 0; x < small.Dx(); x++ {
			rr, gg, bb, aa := img.At(x, y).RGBA()
			src := next.Row(y+small.Min.Y, x+small.Min.X, 1)
			if byte(rr>>8) != src[2] || byte(gg>>8) != src[1] || byte(bb>>8) != src[0] || byte(aa>>8) != src[3] {
				t.Fatal("lossless UI pixel mismatch", x, y)
			}
		}
	}
	// Codec is independently checked; PNG bytes must never be interpreted
	// as JPEG by a peer, and dimensions must match before decode.
	invalid := bytes.Clone(body[4:])
	invalid[14+8] = 255
	if _, e = parseRasterUpdate(invalid, frame.DefaultMaxPixels, MaxPayloadBytes); !errors.Is(e, ErrProtocol) {
		t.Fatal("unknown raster codec accepted", e)
	}
	invalid[14+8] = byte(RasterJPEG)
	if _, e = parseRasterUpdate(invalid, frame.DefaultMaxPixels, MaxPayloadBytes); !errors.Is(e, ErrProtocol) {
		t.Fatal("mismatched image codec accepted", e)
	}
}
