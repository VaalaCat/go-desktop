// Package pixelmatch provides exact aligned BGRA row search for motion
// candidate nomination. An index hit is never a rectangle identity proof.
package pixelmatch

import (
	"bytes"
	"encoding/binary"
)

// Needle borrows the immutable pixel sequence. A short discriminating
// two-pixel word avoids hashing a long needle again for every source row.
type Needle struct {
	pixels []byte
	offset int
	key    [8]byte
}

// New picks a nonuniform adjacent pair with few appearances in the
// needle. The selection changes search cost only, never matching rules.
func New(pixels []byte) Needle {
	n := Needle{pixels: pixels}
	if len(pixels) < 8 || len(pixels)%4 != 0 {
		return n
	}
	best := len(pixels)
	for i := 0; i+8 <= len(pixels); i += 4 {
		if binary.LittleEndian.Uint32(pixels[i:]) == binary.LittleEndian.Uint32(pixels[i+4:]) {
			continue
		}
		v := binary.LittleEndian.Uint64(pixels[i:])
		count := 0
		for j := 0; j+8 <= len(pixels); j += 4 {
			if binary.LittleEndian.Uint64(pixels[j:]) == v {
				count++
			}
		}
		if count < best {
			best = count
			n.offset = i
			if count == 1 {
				break
			}
		}
	}
	copy(n.key[:], pixels[n.offset:n.offset+8])
	return n
}

// Index returns the first exact match at a four-byte pixel boundary or -1.
// The search keys are only candidates; all bytes, including alpha, are
// compared before returning a hit. No bytes beyond either slice are read.
func (n Needle) Index(hay []byte) int {
	w := len(n.pixels)
	if w == 0 || w%4 != 0 || len(hay) < w {
		return -1
	}
	if w < 8 {
		for i := 0; i+w <= len(hay); i += 4 {
			if bytes.Equal(hay[i:i+w], n.pixels) {
				return i
			}
		}
		return -1
	}
	max := len(hay) - w
	base := n.offset
	limit := max + n.offset + 8
	for base+8 <= limit {
		j := bytes.Index(hay[base:limit], n.key[:])
		if j < 0 {
			break
		}
		at := base + j - n.offset
		if at%4 == 0 && bytes.Equal(hay[at:at+w], n.pixels) {
			return at
		}
		base += j + 1
	}
	return -1
}
