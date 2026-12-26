package darwin

import (
	"bytes"
	"image"
	"image/png"

	"github.com/VaalaCat/go-desktop/desktop"
	"golang.org/x/image/tiff"
)

type boundedImageBuffer struct {
	bytes.Buffer
	limit int
}

func (b *boundedImageBuffer) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.Len() {
		return 0, desktop.ErrInvalidClipboard
	}
	return b.Buffer.Write(p)
}
func validClipboardConfig(c image.Config) bool {
	return c.Width > 0 && c.Height > 0 && int64(c.Width) <= desktop.MaxClipboardImagePixels/int64(c.Height)
}

// TIFF is a common AppKit clipboard representation. Decode dimensions before
// allocating pixels, then bound the outgoing encoded representation while
// compressing, not after accumulating an arbitrarily large output.
func clipboardTIFFToPNG(src []byte, limit int) ([]byte, error) {
	if len(src) == 0 || len(src) > desktop.MaxClipboardBytes || limit <= 0 {
		return nil, desktop.ErrInvalidClipboard
	}
	c, e := tiff.DecodeConfig(bytes.NewReader(src))
	if e != nil || !validClipboardConfig(c) {
		return nil, desktop.ErrInvalidClipboard
	}
	im, e := tiff.Decode(bytes.NewReader(src))
	if e != nil {
		return nil, desktop.ErrInvalidClipboard
	}
	out := &boundedImageBuffer{limit: limit}
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if e = enc.Encode(out, im); e != nil {
		return nil, e
	}
	return out.Bytes(), nil
}
func clipboardPNGToTIFF(src []byte, limit int) ([]byte, error) {
	if len(src) == 0 || len(src) > desktop.MaxClipboardBytes || limit <= 0 {
		return nil, desktop.ErrInvalidClipboard
	}
	c, e := png.DecodeConfig(bytes.NewReader(src))
	if e != nil || !validClipboardConfig(c) {
		return nil, desktop.ErrInvalidClipboard
	}
	im, e := png.Decode(bytes.NewReader(src))
	if e != nil {
		return nil, desktop.ErrInvalidClipboard
	}
	out := &boundedImageBuffer{limit: limit}
	if e = tiff.Encode(out, im, &tiff.Options{Compression: tiff.Deflate}); e != nil {
		return nil, e
	}
	return out.Bytes(), nil
}
