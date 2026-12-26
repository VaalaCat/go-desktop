package lossless

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"image"
	"io"
	"sort"

	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/zlibpool"
)

const rankPaletteMax = 4096
const rankShort = 240

// EncodeRankPalette targets antialiased text and UI with a dominant
// background and many individually rare colors. The most frequent 240
// ranks use one byte; the rest use two. Both exact BGRA table and ranks
// are in one bounded zlib stream. No font recognition or approximate colors.
func EncodeRankPalette(src frame.PixelReader, r image.Rectangle) ([]byte, error) {
	if src == nil || r.Empty() || !r.In(src.Bounds()) {
		return nil, nil
	}
	area64 := int64(r.Dx()) * int64(r.Dy())
	if area64 < 4096 || area64 > 512*1024 {
		return nil, nil
	}
	area := int(area64)
	// Cheap dominance probe; high-entropy/shader tiles use the existing
	// gradient/raw path without allocating a palette candidate.
	var sample [96]uint32
	var counts [96]int
	used, peak, seen := 0, 0, 0
	for i := 0; i < area && seen < len(sample); i += max(1, area/96) | 1 {
		p := src.Row(r.Min.Y+i/r.Dx(), r.Min.X+i%r.Dx(), 1)
		if len(p) != 4 {
			return nil, errors.New("lossless: invalid rank probe")
		}
		c := binary.LittleEndian.Uint32(p)
		j := 0
		for j < used && sample[j] != c {
			j++
		}
		if j == used {
			sample[j] = c
			used++
		}
		counts[j]++
		peak = max(peak, counts[j])
		seen++
	}
	if peak*3 < seen {
		return nil, nil
	}
	type entry struct {
		color uint32
		count int
	}
	table := make([]entry, 0, 512)
	var slots [8192]uint16
	ws := acquireRanks(area)
	defer releaseRanks(ws)
	ranks := ws.ranks
	at := 0
	for y := r.Min.Y; y < r.Max.Y; y++ {
		row := src.Row(y, r.Min.X, r.Dx())
		if len(row) != r.Dx()*4 {
			return nil, errors.New("lossless: invalid rank row")
		}
		for x := 0; x < len(row); {
			c := binary.LittleEndian.Uint32(row[x : x+4])
			end := x + 4
			for end < len(row) && binary.LittleEndian.Uint32(row[end:end+4]) == c {
				end += 4
			}
			slot := int((c * 0x9e3779b1) >> 19)
			var index int
			found := false
			for probe := 0; probe < 48; probe++ {
				v := slots[slot]
				if v == 0 {
					if len(table) == rankPaletteMax {
						return nil, nil
					}
					index = len(table)
					table = append(table, entry{color: c})
					slots[slot] = uint16(index + 1)
					found = true
					break
				}
				if table[v-1].color == c {
					index = int(v) - 1
					found = true
					break
				}
				slot = (slot + 1) & 8191
			}
			if !found {
				return nil, nil
			}
			run := (end - x) / 4
			table[index].count += run
			for i := 0; i < run; i++ {
				ranks[at+i] = uint16(index)
			}
			at += run
			x = end
		}
	}
	if len(table) == 0 {
		return nil, nil
	}
	order := make([]int, len(table))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(i, j int) bool {
		a, b := order[i], order[j]
		if table[a].count == table[b].count {
			return a < b
		}
		return table[a].count > table[b].count
	})
	remap := make([]uint16, len(table))
	packed := acquireBytes(len(table)*4 + 2 + area)
	data := packed.data[:2]
	defer func() { packed.data = data; releaseBytes(packed) }()
	binary.BigEndian.PutUint16(data, uint16(len(table)))
	for i, v := range order {
		remap[v] = uint16(i)
		data = binary.LittleEndian.AppendUint32(data, table[v].color)
	}
	for _, v := range ranks {
		k := int(remap[v])
		if k < rankShort {
			data = append(data, byte(k))
		} else {
			k -= rankShort
			data = append(data, byte(rankShort+k/256), byte(k))
		}
	}
	var out bytes.Buffer
	z := fastZlibWriters.Get().(*zlib.Writer)
	defer func() { z.Reset(io.Discard); fastZlibWriters.Put(z) }()
	z.Reset(&out)
	if _, e := z.Write(data); e != nil {
		return nil, e
	}
	if e := z.Close(); e != nil {
		return nil, e
	}
	if out.Len() >= area*4 {
		return nil, nil
	}
	return out.Bytes(), nil
}

// DecodeRankPalette verifies the full compressed stream, bounded expansion,
// rank range and exact pixel count before committing into a caller candidate.
func DecodeRankPalette(dst *frame.Buffer, r image.Rectangle, packet []byte) error {
	if dst == nil || r.Empty() || !r.In(dst.Bounds()) {
		return errors.New("lossless: invalid rank geometry")
	}
	area64 := int64(r.Dx()) * int64(r.Dy())
	if area64 < 4096 || area64 > 512*1024 || len(packet) == 0 || int64(len(packet)) >= area64*4 {
		return errors.New("lossless: invalid rank length")
	}
	area := int(area64)
	raw := bytes.NewReader(packet)
	z, e := zlibpool.Acquire(raw)
	if e != nil {
		return e
	}
	defer z.Close()
	maxBytes := 2 + rankPaletteMax*4 + area*2
	data, e := io.ReadAll(io.LimitReader(z, int64(maxBytes+1)))
	if e != nil || len(data) > maxBytes || len(data) < 2 || raw.Len() != 0 {
		return errors.New("lossless: invalid rank stream")
	}
	n := int(binary.BigEndian.Uint16(data))
	if n < 1 || n > rankPaletteMax || len(data) < 2+n*4 {
		return errors.New("lossless: invalid rank count")
	}
	colors := data[2 : 2+n*4]
	indices := data[2+n*4:]
	at := 0
	for y := r.Min.Y; y < r.Max.Y; y++ {
		row := dst.Row(y, r.Min.X, r.Dx())
		for x := 0; x < len(row); x += 4 {
			if at >= len(indices) {
				return errors.New("lossless: truncated rank indices")
			}
			k := int(indices[at])
			at++
			if k >= rankShort {
				if at >= len(indices) {
					return errors.New("lossless: truncated rank extension")
				}
				k = rankShort + (k-rankShort)*256 + int(indices[at])
				at++
			}
			if k >= n {
				return errors.New("lossless: rank out of range")
			}
			copy(row[x:x+4], colors[k*4:k*4+4])
		}
	}
	if at != len(indices) {
		return errors.New("lossless: trailing rank indices")
	}
	return nil
}
