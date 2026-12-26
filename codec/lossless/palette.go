package lossless

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"image"
	"io"

	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/zlibpool"
)

const maxPalette = 512

// Palette bitstream: u16 BE color count [1..512], exact little-endian BGRA
// colors in first-appearance order, zlib stream of indices (8-bit when <=256,
// little-endian 16-bit otherwise). It is self-contained, not anchor-based.
func EncodePalette(src frame.PixelReader, r image.Rectangle) ([]byte, error) {
	if src == nil || r.Empty() || !r.In(src.Bounds()) {
		return nil, nil
	}
	area := int64(r.Dx()) * int64(r.Dy())
	if area < 1024 || area > 512*1024 {
		return nil, nil
	}
	// Sample palette candidates cheaply; adversarial or dense images bail out.
	var sample [48]uint32
	n := 0
	for i := 0; i < int(area); i += max(1, int(area)/96) | 1 {
		p := src.Row(r.Min.Y+i/r.Dx(), r.Min.X+i%r.Dx(), 1)
		if len(p) != 4 {
			return nil, errors.New("lossless: invalid palette row")
		}
		c := binary.LittleEndian.Uint32(p)
		j := 0
		for j < n && sample[j] != c {
			j++
		}
		if j == n {
			if n == len(sample) {
				return nil, nil
			}
			sample[n] = c
			n++
		}
	}
	// Fixed, open-addressed palette table. Zero means absent; palette indices
	// are stored as i+1, including the full BGRA value zero.
	var slots [1024]uint16
	var colors [maxPalette]uint32
	count := 0
	ws := acquireBytes(int(area) * 2)
	defer releaseBytes(ws)
	indices := ws.data
	at := 0
	for y := r.Min.Y; y < r.Max.Y; y++ {
		row := src.Row(y, r.Min.X, r.Dx())
		if len(row) != r.Dx()*4 {
			return nil, errors.New("lossless: invalid palette row")
		}
		for x := 0; x < len(row); x += 4 {
			c := binary.LittleEndian.Uint32(row[x : x+4])
			slot := int((c * 0x9e3779b1) >> (32 - 10))
			var index uint16
			for {
				v := slots[slot]
				if v == 0 {
					if count == maxPalette {
						return nil, nil
					}
					colors[count] = c
					slots[slot] = uint16(count + 1)
					index = uint16(count)
					count++
					break
				}
				if colors[v-1] == c {
					index = v - 1
					break
				}
				slot = (slot + 1) & 1023
			}
			binary.LittleEndian.PutUint16(indices[at:at+2], index)
			at += 2
		}
	}
	if count <= 256 {
		for i := 0; i < int(area); i++ {
			indices[i] = indices[i*2]
		}
		indices = indices[:int(area)]
	}
	var out bytes.Buffer
	var nbuf [2]byte
	binary.BigEndian.PutUint16(nbuf[:], uint16(count))
	out.Write(nbuf[:])
	for _, v := range colors[:count] {
		var p [4]byte
		binary.LittleEndian.PutUint32(p[:], v)
		out.Write(p[:])
	}
	z := fastZlibWriters.Get().(*zlib.Writer)
	defer func() { z.Reset(io.Discard); fastZlibWriters.Put(z) }()
	z.Reset(&out)
	if _, err := z.Write(indices); err != nil {
		return nil, err
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
func DecodePalette(dst *frame.Buffer, r image.Rectangle, packet []byte) error {
	if dst == nil || r.Empty() || !r.In(dst.Bounds()) || len(packet) < 7 {
		return errors.New("lossless: invalid palette geometry")
	}
	area := int64(r.Dx()) * int64(r.Dy())
	if area < 1024 || area > 512*1024 || int64(len(packet)) >= area*4 {
		return errors.New("lossless: invalid palette length")
	}
	n := int(binary.BigEndian.Uint16(packet[:2]))
	if n == 0 || n > maxPalette || len(packet) <= 2+n*4 {
		return errors.New("lossless: invalid palette count")
	}
	colors := packet[2 : 2+n*4]
	raw := bytes.NewReader(packet[2+n*4:])
	z, err := zlibpool.Acquire(raw)
	if err != nil {
		return err
	}
	defer z.Close()
	stride := 1
	if n > 256 {
		stride = 2
	}
	ws := acquireBytes(int(area) * stride)
	defer releaseBytes(ws)
	indices := ws.data
	if _, err = io.ReadFull(z, indices); err != nil {
		return err
	}
	var tail [1]byte
	if m, e := z.Read(tail[:]); m != 0 || e != io.EOF || raw.Len() != 0 {
		return errors.New("lossless: invalid palette stream end")
	}
	at := 0
	for y := r.Min.Y; y < r.Max.Y; y++ {
		row := dst.Row(y, r.Min.X, r.Dx())
		for x := 0; x < len(row); x += 4 {
			i := int(indices[at])
			if stride == 2 {
				i = int(binary.LittleEndian.Uint16(indices[at : at+2]))
			}
			at += stride
			if i >= n {
				return errors.New("lossless: invalid palette index")
			}
			copy(row[x:x+4], colors[i*4:i*4+4])
		}
	}
	return nil
}
