package framestore

import "encoding/binary"

const opaqueMask64 = uint64(0xff000000ff000000)

// Desktop alpha is always opaque; native readback alpha may be undefined.
// The portable implementation uses 64-bit little-endian masks and unrolls
// the common path. No unsafe conversion or allocation.
func opaquePortable(row []byte) {
	for len(row) >= 32 {
		r := row[:32]
		binary.LittleEndian.PutUint64(r[0:8], binary.LittleEndian.Uint64(r[0:8])|opaqueMask64)
		binary.LittleEndian.PutUint64(r[8:16], binary.LittleEndian.Uint64(r[8:16])|opaqueMask64)
		binary.LittleEndian.PutUint64(r[16:24], binary.LittleEndian.Uint64(r[16:24])|opaqueMask64)
		binary.LittleEndian.PutUint64(r[24:32], binary.LittleEndian.Uint64(r[24:32])|opaqueMask64)
		row = row[32:]
	}
	for len(row) >= 8 {
		binary.LittleEndian.PutUint64(row, binary.LittleEndian.Uint64(row)|opaqueMask64)
		row = row[8:]
	}
	if len(row) >= 4 {
		row[3] = 255
	}
}
