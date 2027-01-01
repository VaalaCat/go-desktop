package host

import (
	"encoding/binary"
	"io"

	native "github.com/VaalaCat/go-desktop/protocol/session"
)

const RasterTileHeader = 24

type RasterInfo struct {
	Sequence                    uint64
	Width, Height, Tiles, Bytes int
}

// CopyRaster transfers a complete pending raster update as independent image
// records. Each record contains six little-endian uint32s: x, y, width,
// height, native RasterCodec (1 JPEG, 2 PNG), byte length, then image bytes.
// A short destination returns metadata without consuming visual credit;
// ErrVisualPending means no raster is currently available. Render only the
// supplied regions and await the reliable exact repair.
func (s *Session) CopyRaster(dst []byte) (RasterInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status != Ready || s.client == nil || s.videoOnly {
		return RasterInfo{}, ErrClosed
	}
	if s.visual.Mode != native.VisualRaster || s.visual.Preview != nil {
		return RasterInfo{}, ErrVisualPending
	}
	r := s.visual.Raster
	i := RasterInfo{Sequence: r.Sequence, Width: r.Size.X, Height: r.Size.Y, Tiles: len(r.Rects)}
	for _, t := range r.Rects {
		i.Bytes += RasterTileHeader + len(t.Data)
	}
	if len(dst) < i.Bytes {
		return i, io.ErrShortBuffer
	}
	for _, t := range r.Rects {
		dst = writeRasterTile(dst, t)
	}
	s.consumeVisualLocked()
	return i, nil
}

// PreviewInfo describes a separate transparent-layer update.
type PreviewInfo struct {
	RasterInfo
	Reset bool
}

// CopyPreview copies the pending overlay without consuming a reliable visual.
// Probe with nil, then copy into a nonnil destination before CopyVisual or
// CopyRaster. Each record is a RasterTileHeader followed by JPEG or PNG bytes; codec
// zero and empty bytes mean clear that rectangle. Decode raster off-thread only
// if later clears and replacements can invalidate the outstanding decode.
func (s *Session) CopyPreview(dst []byte) (PreviewInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status != Ready || s.client == nil || s.videoOnly {
		return PreviewInfo{}, ErrClosed
	}
	p := s.visual.Preview
	if p == nil {
		return PreviewInfo{}, ErrVisualPending
	}
	size := s.visual.Size()
	i := PreviewInfo{RasterInfo: RasterInfo{Sequence: s.visual.Sequence(), Width: size.X, Height: size.Y, Tiles: len(p.Clear) + len(p.Rects)}, Reset: p.Reset}
	i.Bytes = i.Tiles * RasterTileHeader
	for _, t := range p.Rects {
		i.Bytes += len(t.Data)
	}
	if dst == nil || len(dst) < i.Bytes {
		return i, io.ErrShortBuffer
	}
	for _, r := range p.Clear {
		dst = writeRasterTile(dst, native.RasterRect{Rect: r})
	}
	for _, r := range p.Rects {
		dst = writeRasterTile(dst, r)
	}
	if s.visual.Mode == native.VisualPreview {
		s.consumeVisualLocked()
	} else {
		s.visual.Preview = nil
	}
	return i, nil
}

func writeRasterTile(dst []byte, t native.RasterRect) []byte {
	binary.LittleEndian.PutUint32(dst, uint32(t.Rect.Min.X))
	binary.LittleEndian.PutUint32(dst[4:], uint32(t.Rect.Min.Y))
	binary.LittleEndian.PutUint32(dst[8:], uint32(t.Rect.Dx()))
	binary.LittleEndian.PutUint32(dst[12:], uint32(t.Rect.Dy()))
	binary.LittleEndian.PutUint32(dst[16:], uint32(t.Codec))
	binary.LittleEndian.PutUint32(dst[20:], uint32(len(t.Data)))
	copy(dst[RasterTileHeader:], t.Data)
	return dst[RasterTileHeader+len(t.Data):]
}
