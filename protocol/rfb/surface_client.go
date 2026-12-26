package rfb

import (
	"context"
	"fmt"
	"image"

	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/rfb/internal/wire"
)

// SurfaceUpdate contains one full decoded native picture, or nil Surface for
// a cursor-only update or resize. Independent cursor and clipboard can be
// observed using the existing Client APIs. The receiver of ReadSurfaceUpdate
// owns its frame lease and must Close it. A retained lease may outlive this
// update, decoder resets, and the connection.
type SurfaceUpdate struct {
	Frame   frame.SurfaceFrame
	Bounds  image.Rectangle
	Resized bool
}

func (u SurfaceUpdate) Close() error { return u.Frame.Close() }

// ReadSurfaceUpdate accepts only negotiated OpenH264 full-frame pictures and
// standard pseudo encodings. No CPU framebuffer is allocated. On a protocol
// or decode error the native connection is closed: callers may explicitly
// reconnect using the regular lossless or CPU H264 mode.
func (c *Client) ReadSurfaceUpdate() (out SurfaceUpdate, err error) {
	c.lastReadExtended = false
	if !c.nativeMode {
		return out, fmt.Errorf("%w: native decoder not configured", ErrNativeVideoRequired)
	}
	defer func() {
		if err != nil {
			_ = out.Close()
			out = SurfaceUpdate{}
			_ = c.Close()
		}
	}()
	if err = c.nextFramebufferMessage(); err != nil {
		return out, err
	}
	var head [3]byte
	if err = wire.Read(c.read, head[:]); err != nil {
		return out, err
	}
	n := int(wire.U16(head[1:]))
	if n > c.limits.MaxRectangles {
		return out, fmt.Errorf("rfb: too many native rectangles %d", n)
	}
	videoSeen := false
	for i := 0; i < n; i++ {
		var h [12]byte
		if err = wire.Read(c.read, h[:]); err != nil {
			return out, err
		}
		x, y, w, hh := int(wire.U16(h[:])), int(wire.U16(h[2:])), int(wire.U16(h[4:])), int(wire.U16(h[6:]))
		enc := int32(wire.U32(h[8:]))
		r := image.Rect(x, y, x+w, y+hh)
		if handled, e := c.handleKeyboardAck(enc, x, y, w, hh); handled {
			if e != nil {
				return out, e
			}
			continue
		}
		switch enc {
		case EncodingExtendedDesktopSize:
			if videoSeen {
				return out, fmt.Errorf("rfb: native video mixed with ExtendedDesktopSize")
			}
			resized, e := c.readExtendedDesktopSize(x, y, w, hh, videoSeen)
			if e != nil {
				return out, e
			}
			out.Resized = out.Resized || resized
		case EncodingRichCursor, EncodingPointerPos, EncodingVMwarePointerPos:
			if err = c.readCursor(enc, x, y, w, hh); err != nil {
				return out, err
			}
		case EncodingDesktopSize:
			if c.lastReadExtended {
				return out, fmt.Errorf("rfb: mixed native DesktopSize variants")
			}
			if !c.resize || i != n-1 || x != 0 || y != 0 {
				return out, fmt.Errorf("rfb: unexpected native DesktopSize")
			}
			size := image.Pt(w, hh)
			if err = validateVideoSize(size, c.limits.MaxPixels); err != nil {
				return out, err
			}
			_ = out.Close()
			out.Frame = frame.SurfaceFrame{}
			c.videoMu.Lock()
			c.nativeVideo.close()
			c.videoMu.Unlock()
			c.nativeBounds = image.Rectangle{Max: size}
			out.Resized = true
		case EncodingOpenH264:
			if c.lastReadExtended {
				return out, fmt.Errorf("rfb: native video mixed with ExtendedDesktopSize")
			}
			if videoSeen || r != c.nativeBounds || c.format.Depth != 24 {
				return out, fmt.Errorf("%w: invalid native video rect %v", ErrNativeVideoRequired, r)
			}
			videoSeen = true
			c.videoMu.Lock()
			f, e := c.nativeVideo.decode(c.ctx, c.read, r.Size(), c.limits.MaxPixels)
			c.videoMu.Unlock()
			if e != nil {
				return out, e
			}
			if f.Surface != nil {
				c.nativeSequence++
				f.Sequence = c.nativeSequence
				out.Frame = f
			}
		default:
			return out, fmt.Errorf("%w: server sent CPU encoding %d", ErrNativeVideoRequired, enc)
		}
	}
	out.Bounds = c.nativeBounds
	return out, nil
}

// RunSurface drives the full-frame request loop. The callback borrows the
// update lease through the callback's return; it may Retain the Surface
// through asynchronous GPU work and close that reference at GPU completion.
// Returning from the callback releases the loop's lease before another
// frame is requested, preventing an unbounded pool of captured pictures.
func (c *Client) RunSurface(ctx context.Context, render func(SurfaceUpdate) error) error {
	if !c.nativeMode {
		return fmt.Errorf("%w: native decoder not configured", ErrNativeVideoRequired)
	}
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()
	defer c.Close()
	if e := c.Request(c.nativeBounds, false); e != nil {
		return e
	}
	for {
		u, e := c.ReadSurfaceUpdate()
		if e != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return e
		}
		e = func() error {
			defer u.Close()
			if render != nil && (!c.lastReadExtended || u.Resized) {
				return render(u)
			}
			return nil
		}()
		if e != nil {
			return e
		}
		if c.continuousActive.Load() {
			if !u.Resized {
				continue
			}
			if e = c.SetContinuousUpdates(true, c.nativeBounds); e != nil {
				return e
			}
		}
		if e = c.Request(c.nativeBounds, !u.Resized || c.lastReadExtended); e != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return e
		}
	}
}
