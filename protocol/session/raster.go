package session

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/jpeg"
	"image/png"

	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/visual"
)

const (
	rasterHeader     = 14 // sequence, width, height, rectangle count
	rasterRectHeader = 13 // x, y, width, height, codec, length
	rasterTileSide   = 1024
	jpegExitPixels   = 32768
)

// RasterCodec identifies an independently decodable rectangle image.
// Lossless PNG preserves small text/cursor/UI changes alongside JPEG motion.
type RasterCodec uint8

const (
	RasterJPEG RasterCodec = 1
	RasterPNG  RasterCodec = 2
)

func (c RasterCodec) valid() bool { return c == RasterJPEG || c == RasterPNG }

func (c RasterCodec) MIMEType() string {
	switch c {
	case RasterJPEG:
		return "image/jpeg"
	case RasterPNG:
		return "image/png"
	default:
		return ""
	}
}

func (c RasterCodec) decodeConfig(data []byte) (image.Config, error) {
	switch c {
	case RasterJPEG:
		return jpeg.DecodeConfig(bytes.NewReader(data))
	case RasterPNG:
		return png.DecodeConfig(bytes.NewReader(data))
	default:
		return image.Config{}, ErrProtocol
	}
}

// RasterRect carries an independently compressed visual rectangle. Even
// exact PNG rectangles update presentation only, not the retained exact base.
type RasterRect struct {
	Rect  image.Rectangle
	Codec RasterCodec
	Data  []byte
}

// Decode validates compressed dimensions before allocating and returns an
// image whose local origin is (0,0). Place it at Rect.Min on the display.
func (r RasterRect) Decode() (image.Image, error) {
	if r.Rect.Empty() || r.Rect.Dx() > rasterTileSide || r.Rect.Dy() > rasterTileSide {
		return nil, ErrProtocol
	}
	cfg, err := r.Codec.decodeConfig(r.Data)
	if err != nil || cfg.Width != r.Rect.Dx() || cfg.Height != r.Rect.Dy() {
		return nil, ErrProtocol
	}
	switch r.Codec {
	case RasterJPEG:
		return jpeg.Decode(bytes.NewReader(r.Data))
	case RasterPNG:
		return png.Decode(bytes.NewReader(r.Data))
	default:
		return nil, ErrProtocol
	}
}

// RasterUpdate describes ordered independently coded image damage for one
// desktop acquisition.
type RasterUpdate struct {
	Sequence uint64
	Size     image.Point
	Rects    []RasterRect
}

func encodeRasterUpdate(update RasterUpdate, limit int) ([]byte, error) {
	if update.Sequence == 0 || update.Size.X <= 0 || update.Size.X > 65535 || update.Size.Y <= 0 || update.Size.Y > 65535 || len(update.Rects) == 0 || len(update.Rects) > 65535 || limit < rasterHeader {
		return nil, ErrProtocol
	}
	bounds := image.Rectangle{Max: update.Size}
	size := rasterHeader
	for _, tile := range update.Rects {
		r := tile.Rect
		if r.Empty() || !r.In(bounds) || r.Dx() > rasterTileSide || r.Dy() > rasterTileSide || !tile.Codec.valid() || len(tile.Data) == 0 || len(tile.Data) > limit-size-rasterRectHeader {
			return nil, ErrProtocol
		}
		size += rasterRectHeader + len(tile.Data)
	}
	out := make([]byte, rasterHeader, size)
	binary.BigEndian.PutUint64(out[0:8], update.Sequence)
	binary.BigEndian.PutUint16(out[8:10], uint16(update.Size.X))
	binary.BigEndian.PutUint16(out[10:12], uint16(update.Size.Y))
	binary.BigEndian.PutUint16(out[12:14], uint16(len(update.Rects)))
	for _, tile := range update.Rects {
		r := tile.Rect
		out = binary.BigEndian.AppendUint16(out, uint16(r.Min.X))
		out = binary.BigEndian.AppendUint16(out, uint16(r.Min.Y))
		out = binary.BigEndian.AppendUint16(out, uint16(r.Dx()))
		out = binary.BigEndian.AppendUint16(out, uint16(r.Dy()))
		out = append(out, byte(tile.Codec))
		out = binary.BigEndian.AppendUint32(out, uint32(len(tile.Data)))
		out = append(out, tile.Data...)
	}
	return out, nil
}

func parseRasterUpdate(payload []byte, maxPixels, limit int) (RasterUpdate, error) {
	if len(payload) < rasterHeader || len(payload) > limit {
		return RasterUpdate{}, ErrProtocol
	}
	seq := binary.BigEndian.Uint64(payload[0:8])
	w, h := int(binary.BigEndian.Uint16(payload[8:10])), int(binary.BigEndian.Uint16(payload[10:12]))
	count := int(binary.BigEndian.Uint16(payload[12:14]))
	payload = payload[rasterHeader:]
	total := int64(w) * int64(h)
	if seq == 0 || total == 0 || total > int64(maxPixels) || count == 0 || count > len(payload)/(rasterRectHeader+1) {
		return RasterUpdate{}, ErrProtocol
	}
	update := RasterUpdate{Sequence: seq, Size: image.Pt(w, h), Rects: make([]RasterRect, 0, count)}
	var area int64
	for i := 0; i < count; i++ {
		if len(payload) < rasterRectHeader {
			return RasterUpdate{}, ErrProtocol
		}
		x, y := int(binary.BigEndian.Uint16(payload[0:2])), int(binary.BigEndian.Uint16(payload[2:4]))
		tw, th := int(binary.BigEndian.Uint16(payload[4:6])), int(binary.BigEndian.Uint16(payload[6:8]))
		codec := RasterCodec(payload[8])
		size := uint64(binary.BigEndian.Uint32(payload[9:13]))
		payload = payload[rasterRectHeader:]
		area += int64(tw) * int64(th)
		if !codec.valid() || tw == 0 || th == 0 || tw > rasterTileSide || th > rasterTileSide || x+tw > w || y+th > h || area > total || size == 0 || size > uint64(len(payload)) {
			return RasterUpdate{}, ErrProtocol
		}
		data := payload[:int(size):int(size)]
		cfg, err := codec.decodeConfig(data)
		if err != nil || cfg.Width != tw || cfg.Height != th {
			return RasterUpdate{}, ErrProtocol
		}
		update.Rects = append(update.Rects, RasterRect{Rect: image.Rect(x, y, x+tw, y+th), Codec: codec, Data: data})
		payload = payload[int(size):]
	}
	if len(payload) != 0 {
		return RasterUpdate{}, ErrProtocol
	}
	return update, nil
}

// prepareRaster encodes changed tiles, including verified copy destinations.
// No body is returned when all candidate tiles are unchanged.
func prepareRaster(f frame.PixelFrame, previous frame.PixelReader, dirty []image.Rectangle, limit int) ([]byte, error) {
	return prepareRasterQuality(f, previous, dirty, limit, 80)
}

func prepareRasterQuality(f frame.PixelFrame, previous frame.PixelReader, dirty []image.Rectangle, limit, quality int) ([]byte, error) {
	update := RasterUpdate{Sequence: f.Sequence, Size: f.Buffer.Bounds().Size()}
	remaining := limit - visualHeader - rasterHeader
	for _, r := range dirty {
		for y := r.Min.Y; y < r.Max.Y; y += rasterTileSide {
			for x := r.Min.X; x < r.Max.X; x += rasterTileSide {
				tile := image.Rect(x, y, min(x+rasterTileSide, r.Max.X), min(y+rasterTileSide, r.Max.Y))
				// Dirty rectangles can contain both scrolling text and moving imagery.
				// Partition by local structure, not dirty-area size. Homogeneous
				// regions keep a single image and wire header.
				for _, region := range visual.Partition(f.Buffer, tile, 256) {
					rect := region.Rect
					changed := false
					for yy := rect.Min.Y; yy < rect.Max.Y; yy++ {
						if !bytes.Equal(previous.Row(yy, rect.Min.X, rect.Dx()), f.Buffer.Row(yy, rect.Min.X, rect.Dx())) {
							changed = true
							break
						}
					}
					if !changed {
						continue
					}
					pixels := image.NewRGBA(rect)
					for yy := rect.Min.Y; yy < rect.Max.Y; yy++ {
						src := f.Buffer.Row(yy, rect.Min.X, rect.Dx())
						dst := pixels.Pix[pixels.PixOffset(rect.Min.X, yy):]
						frame.SwapRedBlue(dst, src, true)
					}
					codec, data, err := encodeRasterTile(pixels, quality, region.Content)
					if err != nil {
						return nil, err
					}
					remaining -= rasterRectHeader + len(data)
					if remaining < 0 {
						return nil, ErrProtocol
					}
					update.Rects = append(update.Rects, RasterRect{Rect: rect, Codec: codec, Data: data})
				}
			}
		}
	}
	if len(update.Rects) == 0 {
		return nil, nil
	}
	body, err := encodeRasterUpdate(update, limit-visualHeader)
	if err != nil {
		return nil, err
	}
	return wrapVisual(VisualRaster, body, limit)
}

// Keep structured desktop content exact when its compressed cost is
// reasonable, including large text regions during a lossy motion run.
// An independently decodable photo tile is still JPEG. This does not
// promise semantic recognition or exact quality in unrestricted weak links.
func encodeRasterTile(pixels *image.RGBA, quality int, content visual.Content) (RasterCodec, []byte, error) {
	area := pixels.Rect.Dx() * pixels.Rect.Dy()
	var exact bytes.Buffer
	if content == visual.Structured || area <= 128*128 {
		encoder := png.Encoder{CompressionLevel: png.BestSpeed}
		if err := encoder.Encode(&exact, pixels); err != nil {
			return 0, nil, err
		}
		budget := 4096
		if content == visual.Structured {
			// Keep the independently coded text budget bounded and reduce it
			// with the negotiated lossy quality when the link is congested.
			budget = max(budget, min(64<<10, area*normalizeJPEGQuality(quality)/400))
		}
		if exact.Len() <= budget {
			return RasterPNG, exact.Bytes(), nil
		}
	}
	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, pixels, &jpeg.Options{Quality: quality}); err != nil {
		return 0, nil, err
	}
	if content == visual.Structured && exact.Len() > 0 && exact.Len() <= encoded.Len() {
		return RasterPNG, exact.Bytes(), nil
	}
	return RasterJPEG, encoded.Bytes(), nil
}

// jpegChangedPixels counts unequal pixels up to the JPEG exit threshold.
func jpegChangedPixels(old, next frame.PixelReader, dirty []image.Rectangle) int {
	changed := 0
	for _, r := range dirty {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			a, b := old.Row(y, r.Min.X, r.Dx()), next.Row(y, r.Min.X, r.Dx())
			if bytes.Equal(a, b) {
				continue
			}
			for i := 0; i < len(a); i += 4 {
				if !bytes.Equal(a[i:i+4], b[i:i+4]) {
					changed++
					if changed == jpegExitPixels {
						return changed
					}
				}
			}
		}
	}
	return changed
}
