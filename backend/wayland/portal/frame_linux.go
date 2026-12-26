//go:build linux && !android

package portal

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"time"

	"github.com/VaalaCat/go-desktop/backend/wayland/portal/internal/pipewire"
	"github.com/VaalaCat/go-desktop/desktop"
)

func (d *captured) onFrame(f *pipewire.Frame) {
	if f == nil {
		return
	}
	d.mu.Lock()
	if d.failure != nil {
		d.mu.Unlock()
		return
	}
	err := d.publishLocked(f)
	if err == nil && d.cursorMode == cursorMetadata && f.Cursor != nil {
		d.updateCursorLocked(f.Cursor)
	}
	d.mu.Unlock()
	if err != nil {
		d.fail(err)
	}
}
func (d *captured) publishLocked(f *pipewire.Frame) error {
	if len(f.Data) == 0 {
		return nil
	} // cursor-only update
	if f.Width <= 0 || f.Height <= 0 || f.Width > 65535 || f.Height > 65535 || int64(f.Width)*int64(f.Height) > int64(d.max) || f.Stride < f.Width*4 || f.Stride > f.Width*4+(1<<20) {
		return fmt.Errorf("portal: invalid or excessive PipeWire frame layout")
	}
	if int64(f.Stride)*int64(f.Height-1)+int64(f.Width)*4 > int64(len(f.Data)) {
		return fmt.Errorf("portal: short PipeWire frame")
	}
	swap := f.Format == pipewire.FormatRGBx || f.Format == pipewire.FormatRGBA
	if !swap && f.Format != pipewire.FormatBGRx && f.Format != pipewire.FormatBGRA {
		return fmt.Errorf("portal: unsupported PipeWire format %d", f.Format)
	}
	bounds := image.Rect(0, 0, f.Width, f.Height)
	dirty := image.Rectangle{}
	full := d.size != bounds.Size() || len(f.Damage) == 0
	for _, part := range f.Damage {
		if part.Empty() || !part.In(bounds) {
			full = true
			break
		}
		dirty = dirty.Union(part)
	}
	full = full || dirty.Empty() || dirty == bounds
	at := time.Now()
	var err error
	if full && !swap && f.Stride <= len(f.Data)/f.Height {
		// Borrow the slab only for PublishBGRA; it preserves immutable CPU pixels.
		err = d.store.PublishBGRA(f.Data, f.Stride, f.Width, f.Height, at)
	} else {
		r := dirty
		if full {
			r = bounds
		}
		row := r.Dx() * 4
		need := row * r.Dy()
		if cap(d.patch) < need {
			d.patch = make([]byte, need)
		} else {
			d.patch = d.patch[:need]
		}
		for y := 0; y < r.Dy(); y++ {
			a := (r.Min.Y+y)*f.Stride + r.Min.X*4
			src := f.Data[a : a+row]
			dst := d.patch[y*row : (y+1)*row]
			if !swap {
				copy(dst, src)
			} else {
				for x := 0; x < row; x += 4 {
					dst[x], dst[x+1], dst[x+2], dst[x+3] = src[x+2], src[x+1], src[x], 255
				}
			}
		}
		if full {
			err = d.store.PublishBGRA(d.patch, row, f.Width, f.Height, at)
		} else {
			err = d.store.PublishPatch(d.patch, row, r, at)
		}
	}
	if err == nil {
		if d.size != bounds.Size() {
			d.geometryRevision++
		}
		d.size = bounds.Size()
	}
	return err
}
func (d *captured) updateCursorLocked(c *pipewire.Cursor) {
	old := d.cursor
	next := old
	next.Position = image.Pt(c.X, c.Y)
	next.Visible = c.Visible && next.Position.In(image.Rectangle{Max: d.size})
	if len(c.Bitmap) > 0 && c.Width > 0 && c.Height > 0 && c.Width <= desktop.MaxCursorDimension && c.Height <= desktop.MaxCursorDimension && len(c.Bitmap) == c.Width*c.Height*4 {
		n := image.NewNRGBA(image.Rect(0, 0, c.Width, c.Height))
		for i := 0; i < len(n.Pix); i += 4 {
			n.Pix[i], n.Pix[i+1], n.Pix[i+2], n.Pix[i+3] = c.Bitmap[i+2], c.Bitmap[i+1], c.Bitmap[i], c.Bitmap[i+3]
		}
		hot := image.Pt(c.HotX, c.HotY)
		if hot.In(n.Bounds()) && (old.Shape == nil || old.Shape.Bounds() != n.Bounds() || old.Hotspot != hot || !bytes.Equal(old.Shape.Pix, n.Pix)) {
			next.Shape = n
			next.Hotspot = hot
			next.ShapeID++
		}
	}
	if next.Shape == nil {
		next.Visible = false
	}
	if next.Shape != old.Shape || next.Hotspot != old.Hotspot || next.Visible != old.Visible || next.Position != old.Position {
		if next.Validate() != nil {
			return
		}
		d.cursor = next
		close(d.cursorChange)
		d.cursorChange = make(chan struct{})
	}
}
func (d *captured) CursorSnapshot(ctx context.Context) (desktop.Cursor, <-chan struct{}, error) {
	if d.cursorMode != cursorMetadata {
		return desktop.Cursor{}, nil, desktop.ErrCursorUnavailable
	}
	if e := ctx.Err(); e != nil {
		return desktop.Cursor{}, nil, e
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.failure != nil {
		return desktop.Cursor{}, nil, d.failure
	}
	return d.cursor, d.cursorChange, nil
}

var _ desktop.CursorSource = (*captured)(nil)
