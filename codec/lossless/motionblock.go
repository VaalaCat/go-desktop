package lossless

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"

	"github.com/klauspost/compress/s2"
)

var motionCRC = crc32.MakeTable(crc32.Castagnoli)

// Motion repairs use a single S2 block with an uncompressed CRC32C.
// The literal pixel format is outside the compressed block. Both S2
// encoder levels have the same block grammar and decode path.
func encodeMotionBlock(out *bytes.Buffer, bpp int, raw []byte) {
	out.WriteByte(byte(4 - bpp))
	var hash [4]byte
	binary.LittleEndian.PutUint32(hash[:], crc32.Checksum(raw, motionCRC))
	out.Write(hash[:])
	out.Grow(s2.MaxEncodedLen(len(raw)))
	var encoded []byte
	// Use the deeper match finder for larger blocks. For small
	// packets its larger table costs more than its byte savings.
	if len(raw) >= 16<<10 {
		encoded = s2.EncodeBetter(out.AvailableBuffer(), raw)
	} else {
		encoded = s2.Encode(out.AvailableBuffer(), raw)
	}
	out.Write(encoded)
}

func decodeMotionBlock(packet []byte, max int) (*byteScratch, []byte, error) {
	// Check declared expansion before allocation; the caller supplies
	// the precise maximum imposed by region geometry and literal format.
	if len(packet) < 5 || max < 0 {
		return nil, nil, errors.New("lossless: bad block")
	}
	n, err := s2.DecodedLen(packet[4:])
	if err != nil || n < 0 || n > max {
		return nil, nil, errors.New("lossless: bad block length")
	}
	work := acquireBytes(n)
	p, err := s2.Decode(work.data[:0:n], packet[4:])
	if err != nil || len(p) != n || crc32.Checksum(p, motionCRC) != binary.LittleEndian.Uint32(packet) {
		releaseBytes(work)
		return nil, nil, errors.New("lossless: bad block content")
	}
	return work, p, nil
}
