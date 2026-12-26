package session

import "encoding/binary"

// Decode only the canonical framing of a known-good test fixture, preserving
// raw codec payload bytes. Malformation tests mutate these fields and rebuild
// the packet rather than depending on fixed offsets into a variable header.
func testWireParts(p []byte) (exactFrameHeader, []frameRect) {
	if len(p) < minFramePayload {
		panic("short test packet")
	}
	h, b, ok := readExactFrameHeader(p[:len(p)-frameChecksumSize])
	if !ok {
		panic("invalid test header")
	}
	parts := make([]frameRect, 0, h.count)
	for i := 0; i < h.count; i++ {
		r, m, n, next, ok := readExactRectHeader(b)
		if !ok || n > uint64(len(next)) {
			panic("invalid test rect")
		}
		parts = append(parts, frameRect{r: r, mode: m, data: next[:n]})
		b = next[n:]
	}
	if len(b) != 0 {
		panic("trailing fixture bytes")
	}
	return h, parts
}
func testWireBuild(h exactFrameHeader, parts []frameRect) []byte {
	h.count = len(parts)
	out := appendExactFrameHeader(h)
	for _, p := range parts {
		out = appendExactRectHeader(out, p.r, p.mode, len(p.data))
		out = append(out, p.data...)
	}
	out = binary.BigEndian.AppendUint32(out, 0)
	return reFrameCRC(out)
}
func testWireCount(p []byte) int                 { h, _ := testWireParts(p); return h.count }
func testWireMode(p []byte, index int) byte      { _, rs := testWireParts(p); return rs[index].mode }
func testWireRect(p []byte, index int) frameRect { _, rs := testWireParts(p); return rs[index] }
