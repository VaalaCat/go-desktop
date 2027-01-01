// SPDX-License-Identifier: BSD-3-Clause
package rdp

import (
	"encoding/binary"
	"fmt"
	"image"
	"time"
)

// AVC420Encoder emits a complete Annex-B access unit synchronously.
type AVC420Encoder interface {
	Encode(*Frame, bool) ([]byte, error)
	Close() error
}

// AVC444Encoder emits luma and auxiliary Annex-B pictures from one encoder.
type AVC444Encoder interface {
	EncodePair(*Frame, bool) ([]byte, []byte, error)
	Close() error
}

const maxAVCWire = 16 << 20

func (g *gfxHandler) avcCodec() uint16 {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.capsDone {
		return 0
	}
	return g.avcMode
}

// Region masks select which pixels of the coded picture are painted on
// the RDP surface (MS-RDPEGFX 2.2.4.4/5). Keep the full-size coded picture,
// but leave other regions available for exact updates in the same frame.
func avc420Stream(w, h int, regions []image.Rectangle, au []byte) ([]byte, error) {
	bounds := image.Rect(0, 0, w, h)
	if w <= 0 || h <= 0 || w > 65535 || h > 65535 || len(au) == 0 || len(au) > maxAVCWire || len(regions) == 0 || len(regions) > 4096 {
		return nil, fmt.Errorf("rdp: invalid AVC stream")
	}
	meta := &writer{}
	meta.u32(uint32(len(regions)))
	for _, r := range regions {
		if r.Empty() || !r.In(bounds) {
			return nil, fmt.Errorf("rdp: invalid AVC region")
		}
		meta.u16(uint16(r.Min.X))
		meta.u16(uint16(r.Min.Y))
		meta.u16(uint16(r.Max.X))
		meta.u16(uint16(r.Max.Y))
	}
	// All region rectangles precede all quantization/quality entries.
	for range regions {
		meta.u8(26)
		meta.u8(50)
	}
	meta.bytes(au)
	return meta.b, nil
}
func avc444Stream(w, h int, regions []image.Rectangle, main, aux []byte) ([]byte, error) {
	if len(main) == 0 || len(aux) == 0 || len(main) > maxAVCWire-len(aux) {
		return nil, fmt.Errorf("rdp: invalid AVC444 pair")
	}
	first, err := avc420Stream(w, h, regions, main)
	if err != nil {
		return nil, err
	}
	second, err := avc420Stream(w, h, regions, aux)
	if err != nil {
		return nil, err
	}
	payload := make([]byte, 4, 4+len(first)+len(second))
	binary.LittleEndian.PutUint32(payload, uint32(len(first)))
	payload = append(payload, first...)
	payload = append(payload, second...)
	return payload, nil
}

func avcSurfacePDU(w, h int, codec uint16, payload []byte) []byte {
	rect := &writer{}
	rect.u16(gfxSurfaceID)
	rect.u16(codec)
	rect.u8(gfxPixelFormatXRGB)
	rect.u16(0)
	rect.u16(0)
	rect.u16(uint16(w))
	rect.u16(uint16(h))
	rect.u32(uint32(len(payload)))
	rect.bytes(payload)
	return gfxPDU(gfxWireToSurface1, rect.b)
}

func (g *gfxHandler) sendAVC(w, h int, codec uint16, payload []byte) error {
	g.mu.Lock()
	id := g.nextFrame
	g.nextFrame++
	g.mu.Unlock()
	start := &writer{}
	start.u32(gfxTimestamp(time.Now()))
	start.u32(id)
	end := &writer{}
	end.u32(id)
	p := gfxPDU(gfxStartFrame, start.b)
	p = append(p, avcSurfacePDU(w, h, codec, payload)...)
	p = append(p, gfxPDU(gfxEndFrame, end.b)...)
	g.mu.Lock()
	g.flow.record(id, len(p), time.Now())
	g.stFrames++
	g.stBytes += len(p)
	g.mu.Unlock()
	return g.send(p)
}
