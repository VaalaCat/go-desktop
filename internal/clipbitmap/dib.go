// Package clipbitmap converts the shared native clipboard image representations.
package clipbitmap

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/draw"
	"image/png"
	"math"

	"github.com/VaalaCat/go-desktop/desktop"
)

// DIBToPNG handles uncompressed 24/32-bit DIB and DIBV5 with conventional
// channel masks. It never interprets arbitrary profiles or bit masks.
func DIBToPNG(data []byte, maxBytes int) ([]byte, error) {
	bad := desktop.ErrInvalidClipboard
	if len(data) < 40 {
		return nil, bad
	}
	hdr := int(binary.LittleEndian.Uint32(data))
	if hdr != 40 && hdr != 108 && hdr != 124 || hdr > len(data) {
		return nil, bad
	}
	width, height := int32(binary.LittleEndian.Uint32(data[4:])), int32(binary.LittleEndian.Uint32(data[8:]))
	if width <= 0 || height == 0 || height == math.MinInt32 || binary.LittleEndian.Uint16(data[12:]) != 1 {
		return nil, bad
	}
	topDown := height < 0
	if topDown {
		height = -height
	}
	if int64(width)*int64(height) > desktop.MaxClipboardImagePixels {
		return nil, bad
	}
	bpp := int(binary.LittleEndian.Uint16(data[14:]))
	compression := binary.LittleEndian.Uint32(data[16:])
	if (bpp != 24 && bpp != 32) || (compression != 0 && compression != 3) {
		return nil, bad
	}
	pos := hdr
	alpha := false
	if compression == 3 {
		if bpp != 32 || len(data) < 52 {
			return nil, bad
		}
		if binary.LittleEndian.Uint32(data[40:]) != 0x00ff0000 || binary.LittleEndian.Uint32(data[44:]) != 0x0000ff00 || binary.LittleEndian.Uint32(data[48:]) != 0x000000ff {
			return nil, bad
		}
		if hdr == 40 {
			pos += 12
		} else if len(data) >= 56 {
			a := binary.LittleEndian.Uint32(data[52:])
			if a != 0 && a != 0xff000000 {
				return nil, bad
			}
			alpha = a != 0
		}
	}
	if hdr == 124 && (binary.LittleEndian.Uint32(data[112:]) != 0 || binary.LittleEndian.Uint32(data[116:]) != 0) {
		return nil, bad
	}
	colors := uint64(binary.LittleEndian.Uint32(data[32:])) * 4
	if colors > uint64(len(data)-pos) {
		return nil, bad
	}
	pos += int(colors)
	stride := ((int64(width)*int64(bpp) + 31) / 32) * 4
	if stride*int64(height) > int64(len(data)-pos) {
		return nil, bad
	}
	img := image.NewNRGBA(image.Rect(0, 0, int(width), int(height)))
	for y := 0; y < int(height); y++ {
		sy := y
		if !topDown {
			sy = int(height) - 1 - y
		}
		src := data[pos+sy*int(stride):]
		dst := img.Pix[y*img.Stride:]
		for x := 0; x < int(width); x++ {
			s := x * (bpp / 8)
			d := x * 4
			dst[d], dst[d+1], dst[d+2], dst[d+3] = src[s+2], src[s+1], src[s], 255
			if alpha {
				dst[d+3] = src[s+3]
			}
		}
	}
	buf := boundedBuffer{limit: maxBytes}
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

type boundedBuffer struct {
	bytes.Buffer
	limit int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.Len() {
		return 0, desktop.ErrInvalidClipboard
	}
	return b.Buffer.Write(p)
}

// PNGToDIBV5 provides a native Windows clipboard image format in addition
// to the registered PNG format. It preserves straight alpha and row order.
func PNGToDIBV5(data []byte) ([]byte, error) {
	return PNGToDIBV5Limit(data, desktop.MaxClipboardImagePixels*4+124)
}

// PNGToDIBV5Limit checks the decoded DIB dimensions and byte budget before
// allocating or decoding pixels.
func PNGToDIBV5Limit(data []byte, maxBytes int) ([]byte, error) {
	if err := (desktop.ClipboardContent{PNG: data}).Validate(); err != nil {
		return nil, err
	}
	cfg, e := png.DecodeConfig(bytes.NewReader(data))
	if e != nil {
		return nil, e
	}
	if maxBytes < 124 || int64(cfg.Width)*int64(cfg.Height) > int64(maxBytes-124)/4 {
		return nil, desktop.ErrInvalidClipboard
	}
	img, e := png.Decode(bytes.NewReader(data))
	if e != nil {
		return nil, e
	}
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	if w <= 0 || h <= 0 || int64(w)*int64(h) > desktop.MaxClipboardImagePixels {
		return nil, desktop.ErrInvalidClipboard
	}
	n := image.NewNRGBA(image.Rect(0, 0, w, h))
	draw.Draw(n, n.Bounds(), img, img.Bounds().Min, draw.Src)
	out := make([]byte, 124+w*h*4)
	put := func(off int, v uint32) { binary.LittleEndian.PutUint32(out[off:], v) }
	put(0, 124)
	put(4, uint32(w))
	put(8, uint32(-int32(h)))
	binary.LittleEndian.PutUint16(out[12:], 1)
	binary.LittleEndian.PutUint16(out[14:], 32)
	put(16, 3)
	put(20, uint32(w*h*4))
	put(40, 0x00ff0000)
	put(44, 0x0000ff00)
	put(48, 0x000000ff)
	put(52, 0xff000000)
	put(56, 0x73524742) // LCS_sRGB
	put(108, 4)         // LCS_GM_IMAGES
	for i := 0; i < w*h*4; i += 4 {
		out[124+i], out[125+i], out[126+i], out[127+i] = n.Pix[i+2], n.Pix[i+1], n.Pix[i], n.Pix[i+3]
	}
	return out, nil
}

// DIBV5ToPNGStrict accepts only a complete uncompressed BITMAPV5HEADER image,
// without file header, palette, embedded profile, or trailing bytes. The
// generic native decoder additionally supports older header types.
func DIBV5ToPNGStrict(data []byte, maxBytes int) ([]byte, error) {
	if len(data) < 124 || binary.LittleEndian.Uint32(data) != 124 || binary.LittleEndian.Uint32(data[32:]) != 0 {
		return nil, desktop.ErrInvalidClipboard
	}
	w, h := int64(int32(binary.LittleEndian.Uint32(data[4:]))), int64(int32(binary.LittleEndian.Uint32(data[8:])))
	if h < 0 {
		h = -h
	}
	bpp := int64(binary.LittleEndian.Uint16(data[14:]))
	if w <= 0 || h <= 0 || w*h > desktop.MaxClipboardImagePixels || (bpp != 24 && bpp != 32) {
		return nil, desktop.ErrInvalidClipboard
	}
	stride := ((w*bpp + 31) / 32) * 4
	if stride*h != int64(len(data)-124) {
		return nil, desktop.ErrInvalidClipboard
	}
	imageSize := int64(binary.LittleEndian.Uint32(data[20:]))
	if imageSize != 0 && imageSize != stride*h {
		return nil, desktop.ErrInvalidClipboard
	}
	return DIBToPNG(data, maxBytes)
}

func DIBV5Size(data []byte) (int, bool) {
	if len(data) > desktop.MaxClipboardBytes {
		return 0, false
	}
	c, e := png.DecodeConfig(bytes.NewReader(data))
	if e != nil || c.Width <= 0 || c.Height <= 0 || int64(c.Width)*int64(c.Height) > desktop.MaxClipboardImagePixels {
		return 0, false
	}
	return 124 + c.Width*c.Height*4, true
}
func PNGFitsDIBV5(data []byte, limit int) bool { n, ok := DIBV5Size(data); return ok && n <= limit }
