package lossless

import (
	"encoding/binary"
	"image"
	"math/bits"
)

// checkOutsideReference walks only the excluded spans, not the valid
// rectangular interior. A failed predicate leaves the candidate untouched.
func checkOutsideReference(r, valid image.Rectangle, check func(start, end int) bool) bool {
	if valid == r {
		return true
	}
	w := r.Dx()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		base := (y - r.Min.Y) * w
		if y < valid.Min.Y || y >= valid.Max.Y {
			if !check(base, base+w) {
				return false
			}
		} else if !check(base, base+valid.Min.X-r.Min.X) || !check(base+valid.Max.X-r.Min.X, base+w) {
			return false
		}
	}
	return true
}
func literalMaskRange(mask []byte, start, end int) bool {
	for start < end && start&7 != 0 {
		if mask[start>>3]&(1<<uint(start&7)) == 0 {
			return false
		}
		start++
	}
	for end-start >= 64 {
		if binary.LittleEndian.Uint64(mask[start>>3:]) != ^uint64(0) {
			return false
		}
		start += 64
	}
	for end-start >= 8 {
		if mask[start>>3] != 255 {
			return false
		}
		start += 8
	}
	for start < end {
		if mask[start>>3]&(1<<uint(start&7)) == 0 {
			return false
		}
		start++
	}
	return true
}
func selectorRangeExcludes(mask []byte, start, end int, code byte) bool {
	for start < end && start&3 != 0 {
		if mask[start>>2]>>uint((start&3)*2)&3 == code {
			return false
		}
		start++
	}
	const low = uint64(0x5555555555555555)
	for end-start >= 32 {
		v := binary.LittleEndian.Uint64(mask[start>>2:])
		if code == 0 {
			if ^(v|(v>>1))&low != 0 {
				return false
			}
		} else if v&^(v>>1)&low != 0 {
			return false
		}
		start += 32
	}
	for end-start >= 4 {
		v := mask[start>>2]
		if code == 0 {
			if ^(v|(v>>1))&0x55 != 0 {
				return false
			}
		} else if v&^(v>>1)&0x55 != 0 {
			return false
		}
		start += 4
	}
	for start < end {
		if mask[start>>2]>>uint((start&3)*2)&3 == code {
			return false
		}
		start++
	}
	return true
}
func countSelectors(mask []byte) (literals int, ok bool) {
	for len(mask) >= 8 {
		v := binary.LittleEndian.Uint64(mask)
		if v&(v>>1)&0x5555555555555555 != 0 {
			return 0, false
		}
		literals += bits.OnesCount64(v & 0xaaaaaaaaaaaaaaaa)
		mask = mask[8:]
	}
	for _, v := range mask {
		if v&(v>>1)&0x55 != 0 {
			return 0, false
		}
		literals += bits.OnesCount8(v & 0xaa)
	}
	return literals, true
}

// The packet literal count and geometry have already been validated when
// this function is used. Fixed-size stores avoid per-pixel memmove calls.
func writeMotionLiteral(dst []byte, offset int, values []byte, at, bpp int) {
	_ = dst[offset+3]
	if bpp == 4 {
		binary.LittleEndian.PutUint32(dst[offset:], binary.LittleEndian.Uint32(values[at:]))
	} else {
		_ = values[at+2]
		dst[offset], dst[offset+1], dst[offset+2], dst[offset+3] = values[at], values[at+1], values[at+2], 255
	}
}
