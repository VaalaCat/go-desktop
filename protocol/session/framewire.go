package session

import (
	"encoding/binary"
	"image"
)

// Native Session's canonical frame envelope uses bounded canonical varints
// for small geometry, counts and lengths. Codec payloads and transport remain
// independent; a rectangle mode escape leaves space for additional codecs.
const minFramePayload = 7 + frameChecksumSize

type exactFrameHeader struct {
	flags                byte
	width, height, count int
	sequence, base       uint64
}

func appendExactFrameHeader(h exactFrameHeader) []byte {
	return appendExactFrameHeaderTo(make([]byte, 0, 32), h)
}
func appendExactFrameHeaderTo(b []byte, h exactFrameHeader) []byte {
	b = append(b, framePayloadVersion, h.flags)
	for _, v := range []uint64{uint64(h.width), uint64(h.height), h.sequence, h.base, uint64(h.count)} {
		b = binary.AppendUvarint(b, v)
	}
	return b
}

// Take one canonical unsigned varint from an untrusted packet.
func takeVar(b *[]byte, max uint64) (uint64, bool) {
	v, n := binary.Uvarint(*b)
	if n <= 0 || v > max || n > 1 && (*b)[n-1] == 0 {
		return 0, false
	}
	*b = (*b)[n:]
	return v, true
}
func readExactFrameHeader(b []byte) (h exactFrameHeader, rest []byte, ok bool) {
	if len(b) < 2 || b[0] != framePayloadVersion || b[1]&^byte(frameFullFlag|frameRegionRepairFlag|frameReleaseAnchorFlag) != 0 {
		return
	}
	h.flags = b[1]
	b = b[2:]
	var v uint64
	var good bool
	v, good = takeVar(&b, 65535)
	if !good {
		return
	}
	h.width = int(v)
	v, good = takeVar(&b, 65535)
	if !good {
		return
	}
	h.height = int(v)
	h.sequence, good = takeVar(&b, ^uint64(0))
	if !good {
		return
	}
	h.base, good = takeVar(&b, ^uint64(0))
	if !good {
		return
	}
	v, good = takeVar(&b, maxFrameRects)
	if !good {
		return
	}
	h.count = int(v)
	return h, b, true
}
func appendExactRectHeader(dst []byte, r image.Rectangle, mode byte, n int) []byte {
	for _, v := range []int{r.Min.X, r.Min.Y, r.Dx(), r.Dy()} {
		dst = binary.AppendUvarint(dst, uint64(v))
	}
	if mode < 31 {
		return binary.AppendUvarint(dst, uint64(n)<<5|uint64(mode))
	}
	dst = binary.AppendUvarint(dst, uint64(n)<<5|31)
	return binary.AppendUvarint(dst, uint64(mode))
}
func readExactRectHeader(b []byte) (r image.Rectangle, mode byte, n uint64, rest []byte, ok bool) {
	var v [4]uint64
	for i := range v {
		var good bool
		v[i], good = takeVar(&b, 65535)
		if !good {
			return
		}
	}
	packed, good := takeVar(&b, (uint64(1<<32-1)<<5)|31)
	if !good {
		return
	}
	mode = byte(packed & 31)
	n = packed >> 5
	if mode == 31 {
		ext, good := takeVar(&b, 255)
		if !good || ext < 31 {
			return
		}
		mode = byte(ext)
	}
	return image.Rect(int(v[0]), int(v[1]), int(v[0]+v[2]), int(v[1]+v[3])), mode, n, b, true
}

// Signed ZigZag offsets are bounded to the complete uint16 coordinate domain.
func appendMoveCoordinates(dst []byte, r image.Rectangle, src image.Point) []byte {
	dst = binary.AppendVarint(dst, int64(src.X-r.Min.X))
	return binary.AppendVarint(dst, int64(src.Y-r.Min.Y))
}
func readMoveCoordinates(b []byte, r image.Rectangle) (image.Point, []byte, bool) {
	x, ok := takeVar(&b, 131070)
	if !ok {
		return image.Point{}, nil, false
	}
	y, ok := takeVar(&b, 131070)
	if !ok {
		return image.Point{}, nil, false
	}
	signed := func(v uint64) int {
		n := int(v >> 1)
		if v&1 != 0 {
			return ^n
		}
		return n
	}
	return r.Min.Add(image.Pt(signed(x), signed(y))), b, true
}
func appendAnchorReference(dst []byte, seq uint64, r image.Rectangle, src image.Point) []byte {
	return appendMoveCoordinates(binary.AppendUvarint(dst, seq), r, src)
}
