package rfb

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"image"
	"reflect"
	"testing"

	"github.com/VaalaCat/go-desktop/frame"
)

func lastRectClient(t *testing.T, data []byte, enabled bool, maxRects int) *Client {
	t.Helper()
	b, err := frame.New(2, 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	return &Client{buffer: b, read: bufio.NewReader(bytes.NewReader(data)), format: DefaultPixelFormat(), lastRect: enabled, resize: true, limits: Limits{MaxPixels: 16, MaxRectangles: maxRects}.normalized()}
}
func lastRectBytes(count uint16, rects ...[]byte) []byte {
	out := []byte{0, 0, 0}
	binary.BigEndian.PutUint16(out[1:], count)
	for _, r := range rects {
		out = append(out, r...)
	}
	return out
}
func testRawRect(p []byte) []byte {
	header := rectHeader(image.Rect(0, 0, 1, 1), EncodingRaw)
	return append(header[:], p...)
}
func TestLastRectPreservesFollowingUpdate(t *testing.T) {
	end := rectHeader(image.Rectangle{}, EncodingLastRect)
	first := lastRectBytes(65535, testRawRect([]byte{1, 2, 3, 0}), end[:])
	second := lastRectBytes(1, testRawRect([]byte{9, 8, 7, 0}))
	c := lastRectClient(t, append(first, second...), true, 1)
	var enc []int32
	c.observeEncoding = func(v int32) { enc = append(enc, v) }
	u, err := c.readFramebuffer()
	if err != nil || len(u.Damage) != 1 || !bytes.Equal(u.Buffer.Row(0, 0, 1), []byte{1, 2, 3, 255}) {
		t.Fatalf("first: %+v %v", u, err)
	}
	u, err = c.readFramebuffer()
	if err != nil || !bytes.Equal(u.Buffer.Row(0, 0, 1), []byte{9, 8, 7, 255}) {
		t.Fatalf("second: %+v %v", u, err)
	}
	if !reflect.DeepEqual(enc, []int32{EncodingRaw, EncodingLastRect, EncodingRaw}) {
		t.Fatalf("encodings: %v", enc)
	}
}
func TestLastRectBoundsAndNegotiation(t *testing.T) {
	end := rectHeader(image.Rectangle{}, EncodingLastRect)
	raw := testRawRect([]byte{1, 2, 3, 0})
	size := rectHeader(image.Rect(0, 0, 3, 3), EncodingDesktopSize)
	for _, tc := range []struct {
		name    string
		wire    []byte
		enabled bool
		max     int
	}{
		{"unnegotiated marker", lastRectBytes(1, end[:]), false, 2},
		{"unnegotiated sentinel", lastRectBytes(65535, end[:]), false, 2},
		{"budget", lastRectBytes(65535, raw, raw, end[:]), true, 1},
		{"missing terminator", lastRectBytes(65535, raw), true, 1},
		{"data after resize", lastRectBytes(65535, size[:], raw, end[:]), true, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := lastRectClient(t, tc.wire, tc.enabled, tc.max)
			if _, err := c.readFramebuffer(); err == nil {
				t.Fatal("unexpected success")
			}
		})
	}
	c := lastRectClient(t, lastRectBytes(65535, size[:], end[:]), true, 1)
	u, err := c.readFramebuffer()
	if err != nil || !u.Resized || u.Buffer.Bounds() != image.Rect(0, 0, 3, 3) {
		t.Fatalf("resize: %+v %v", u, err)
	}
}
