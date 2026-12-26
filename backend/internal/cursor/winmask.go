package cursor

import (
	"errors"
	"image"

	"github.com/VaalaCat/go-desktop/desktop"
)

// Win32's traditional AND/XOR cursor can invert the destination. A normal
// RGBA overlay (and RFB RichCursor) cannot represent this operation faithfully;
// reject such cursors rather than claiming an exact independent image.
var ErrXORCursor = errors.New("cursor: destination-dependent Win32 XOR shape is not representable as RGBA")

// Win32Shape converts top-down 32-bit GDI bitmap rows obtained with GetDIBits.
// With a color bitmap the mask has h rows; with monochrome cursor it has 2h
// rows (AND then XOR). Color cursors with explicit alpha are premultiplied.
func Win32Shape(pix, mask []byte, w, h int) (*image.NRGBA, error) {
	if w <= 0 || h <= 0 || w > desktop.MaxCursorDimension || h > desktop.MaxCursorDimension {
		return nil, desktop.ErrCursorUnavailable
	}
	n := w * h * 4
	if (len(pix) == 0 && len(mask) != 2*n) || (len(pix) != 0 && (len(pix) != n || len(mask) != n)) {
		return nil, desktop.ErrCursorUnavailable
	}
	im := image.NewNRGBA(image.Rect(0, 0, w, h))
	alpha := false
	for i := 3; i < len(pix); i += 4 {
		if pix[i] != 0 {
			alpha = true
			break
		}
	}
	unpremul := func(v, a byte) byte {
		if a == 0 {
			return 0
		}
		return byte(min(255, (int(v)*255+int(a)/2)/int(a)))
	}
	for i := 0; i < n; i += 4 {
		andBit := mask[i] != 0 || mask[i+1] != 0 || mask[i+2] != 0
		switch {
		case len(pix) == 0:
			xor := mask[n+i] != 0 || mask[n+i+1] != 0 || mask[n+i+2] != 0
			if andBit && xor {
				return nil, ErrXORCursor
			}
			if andBit {
				continue
			}
			if xor {
				im.Pix[i], im.Pix[i+1], im.Pix[i+2] = 255, 255, 255
			}
			im.Pix[i+3] = 255
		case alpha:
			a := pix[i+3]
			im.Pix[i], im.Pix[i+1], im.Pix[i+2], im.Pix[i+3] = unpremul(pix[i+2], a), unpremul(pix[i+1], a), unpremul(pix[i], a), a
		default:
			if andBit {
				if pix[i] != 0 || pix[i+1] != 0 || pix[i+2] != 0 {
					return nil, ErrXORCursor
				}
				continue
			}
			im.Pix[i], im.Pix[i+1], im.Pix[i+2], im.Pix[i+3] = pix[i+2], pix[i+1], pix[i], 255
		}
	}
	return im, nil
}
