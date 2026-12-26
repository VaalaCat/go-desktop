package server

import (
	"context"
	"errors"
	"image"
	"net"
	"sync"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	yard "github.com/tailscale/yardparty/rdp"
)

const resizeTimeout = 3 * time.Second

type resizeAdapter struct {
	ctx           context.Context
	source        desktop.Source
	target        desktop.Resizer
	controller    *sync.Mutex // one connection owns resolution for this Server
	mu            sync.Mutex
	owned, closed bool
	original      image.Point
	restoreErr    error
}

func validResize(w, h int) bool {
	return w >= 200 && w <= 8192 && w&1 == 0 && h >= 200 && h <= 8192 && int64(w)*int64(h) <= frame.DefaultMaxPixels
}

func (r *resizeAdapter) SetSize(w, h int) error {
	if !validResize(w, h) {
		return errors.New("rdp: invalid requested display size")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return net.ErrClosed
	}
	if err := r.ctx.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(r.ctx, resizeTimeout)
	defer cancel()
	if !r.owned {
		if !r.controller.TryLock() {
			return desktop.ErrControlBusy
		}
		f, _, err := desktop.ReadPixels(ctx, r.source)
		if err != nil || f.Buffer == nil {
			r.controller.Unlock()
			if err != nil {
				return err
			}
			return errors.New("rdp: no current display size")
		}
		r.original = f.Buffer.Bounds().Size()
		if r.original.X <= 0 || r.original.Y <= 0 {
			r.controller.Unlock()
			return errors.New("rdp: invalid original display size")
		}
		// Hold this lease even if the resize fails part-way through; restore
		// the original dimensions before permitting another session to resize.
		r.owned = true
	}
	return r.target.Resize(ctx, image.Pt(w, h))
}

// RestoreSize also seals the adapter against late debounced SetSize calls.
// The pinned upstream handler may race its timer with disconnect. Never
// permit a resize after restoration or after the underlying Desktop closes.
func (r *resizeAdapter) RestoreSize() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return r.restoreErr
	}
	r.closed = true
	if !r.owned {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), resizeTimeout)
	defer cancel()
	r.restoreErr = r.target.Resize(ctx, r.original)
	r.owned = false
	r.controller.Unlock()
	return r.restoreErr
}

type restoreDesktop struct {
	yard.Desktop
	resize *resizeAdapter
}

func (d *restoreDesktop) Close() error { return errors.Join(d.resize.RestoreSize(), d.Desktop.Close()) }
