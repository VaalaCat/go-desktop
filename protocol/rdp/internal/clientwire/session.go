// Copyright 2026 The casbin Authors. All Rights Reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package rdp

import (
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"time"

	"github.com/gen2brain/rdp/bitmap"
	"github.com/gen2brain/rdp/pdu"
	"github.com/gen2brain/rdp/sec"
	"github.com/gen2brain/rdp/tpkt"
)

// Framebuffer returns the current desktop image. It is updated in place by
// PumpUpdates, so callers should copy it if they need a stable snapshot.
func (c *Client) Framebuffer() *image.RGBA {
	return c.fb
}

func (c *Client) initFramebuffer() {
	w, h := int(c.width), int(c.height)
	if w == 0 {
		w = 1024
	}
	if h == 0 {
		h = 768
	}
	c.fb = image.NewRGBA(image.Rect(0, 0, w, h))
}

// received is one PDU (or the read error that ended the stream) from the
// background reader.
type received struct {
	channelID uint16
	msg       *tpkt.PDU
	err       error
}

// startReader reads PDUs in the background once the session is up, so the pump
// can wait on them with a timeout. Read deadlines on the TLS connection would
// abandon a PDU that is half read when the deadline hits and desync the stream.
func (c *Client) startReader() {
	c.recv = make(chan received, 256)
	c.done = make(chan struct{})
	go func() {
		for {
			channelID, msg, err := c.mcs.Receive()
			select {
			case c.recv <- received{channelID, msg, err}:
			case <-c.done:
				return
			}
			if err != nil {
				return
			}
		}
	}()
}

// next returns the next PDU, waiting up to d. ok is false on timeout.
func (c *Client) next(d time.Duration) (r received, ok bool) {
	if d <= 0 {
		select {
		case r = <-c.recv:
			return r, true
		default:
			return r, false
		}
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case r = <-c.recv:
		return r, true
	case <-timer.C:
		return r, false
	}
}

// PumpUpdates reads server updates for up to d and applies bitmap updates to the
// framebuffer. It returns the number of rectangles applied.
func (c *Client) PumpUpdates(d time.Duration) (int, error) {
	if c.fb == nil {
		c.initFramebuffer()
	}
	deadline := time.Now().Add(d)
	rects := 0
	for {
		left := time.Until(deadline)
		if left <= 0 {
			return rects, nil
		}
		r, ok := c.next(left)
		if !ok {
			return rects, nil
		}
		n, err := c.process(r)
		rects += n
		if err != nil {
			return rects, err
		}
	}
}

// Frame pacing for PumpFrame: a burst of updates that arrive less than
// frameIdle apart is one frame, but a frame is cut after frameMax so a steady
// stream (a video playing) still reaches the viewer.
const (
	frameIdle = 12 * time.Millisecond
	frameMax  = 80 * time.Millisecond
)

// PumpFrame waits up to wait for the server to send something, then applies
// updates until the server pauses, so that everything Windows sends for one
// change (a window being repainted tile by tile) is applied together; the
// caller then sends the accumulated changes to its viewer at once. It returns the number of rectangles
// applied, 0 when nothing arrived within wait.
func (c *Client) PumpFrame(wait time.Duration) (int, error) {
	if c.fb == nil {
		c.initFramebuffer()
	}
	r, ok := c.next(wait)
	if !ok {
		return 0, nil
	}
	cut := time.Now().Add(frameMax)
	rects := 0
	for {
		n, err := c.process(r)
		rects += n
		if err != nil {
			return rects, err
		}
		idle := min(frameIdle, time.Until(cut))
		if idle <= 0 {
			return rects, nil
		}
		if r, ok = c.next(idle); !ok {
			return rects, nil
		}
	}
}

func (c *Client) forIO(channelID uint16, msg *tpkt.PDU) (bool, error) {
	if msg.FastPath || channelID == c.mcs.Server.IOChannelID {
		return true, nil
	}
	if c.handleChannelData(channelID, msg.Payload) {
		if err := c.channelErr; err != nil {
			c.channelErr = nil
			return false, err
		}
	}
	return false, nil
}

func (c *Client) receiveIO() (*tpkt.PDU, error) {
	for {
		channelID, msg, err := c.mcs.Receive()
		if err != nil {
			return nil, err
		}
		io, err := c.forIO(channelID, msg)
		if err != nil {
			return nil, err
		}
		if io {
			return msg, nil
		}
	}
}

// process applies one received PDU.
func (c *Client) process(r received) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	channelID, msg := r.channelID, r.msg
	// Under Standard RDP Security the header tells heartbeats, auto-detect
	// requests and late licensing PDUs apart; none of them are share PDUs.
	if !msg.FastPath && msg.SecFlags&(sec.FlagHeartbeat|sec.FlagAutodetectReq|sec.FlagLicensePkt|sec.FlagRedirectionPkt) != 0 {
		return 0, nil
	}
	if io, err := c.forIO(channelID, msg); !io {
		return 0, err
	}
	if !msg.FastPath {
		return c.handleSlowPath(msg.Payload)
	}

	updates, err := c.fpReasm.Parse(msg.Payload)
	if err != nil {
		return 0, err
	}
	rects := 0
	for _, u := range updates {
		if c.OnFastPath != nil {
			c.OnFastPath(u.Code, u.Data)
		}
		switch u.Code {
		case pdu.FastPathUpdateOrders:
			if c.rail != nil {
				if e := c.railOrders(u.Data); e != nil {
					return rects, e
				}
			}
		case pdu.FastPathUpdateBitmap:
			if c.rail != nil && !c.rail.open {
				return rects, errors.New("rdp: pixels before RAIL window authorization")
			}
			n, err := c.applyBitmapUpdate(u.Data)
			if err != nil {
				return rects, err
			}
			rects += n
		case pdu.FastPathUpdatePointerNull, pdu.FastPathUpdatePointerDef, pdu.FastPathUpdateColor,
			pdu.FastPathUpdateCached, pdu.FastPathUpdatePointer, pdu.FastPathUpdateLargePointer:
			if err := c.handlePointerUpdate(u.Code, u.Data); err != nil {
				return rects, err
			}
		}
	}
	return rects, nil
}

func (c *Client) handleSlowPath(payload []byte) (int, error) {
	sc, err := pdu.ReadShareControl(payload)
	if err != nil {
		return 0, err
	}
	if sc.PduType == pdu.PdutypeDemandActive {
		// The server re-sends Demand Active to reactivate the session, which is
		// how it applies a desktop resize requested over the DisplayControl
		// channel. Re-run the capability exchange at the new size.
		return 0, c.reactivate(sc.Body)
	}
	if sc.PduType != pdu.PdutypeData {
		return 0, nil
	}
	sd, err := pdu.ReadShareData(sc.Body)
	if err != nil {
		return 0, err
	}
	if sd.PduType2 == pdu.Pdutype2SaveSession {
		c.saveSession(sd.Body)
		return 0, nil
	}
	if sd.PduType2 != pdu.Pdutype2Update {
		return 0, nil
	}
	// Slow-path update: updateType then, for bitmap, the rectangles.
	if len(sd.Body) < 2 {
		return 0, nil
	}
	updateType := uint16(sd.Body[0]) | uint16(sd.Body[1])<<8
	if updateType == 0 && c.rail != nil {
		if len(sd.Body) < 8 {
			return 0, errors.New("rdp: truncated slow-path RAIL orders")
		}
		b := append(append([]byte(nil), sd.Body[4:6]...), sd.Body[8:]...)
		return 0, c.railOrders(b)
	}
	if updateType != 0x0001 { // UPDATETYPE_BITMAP
		return 0, nil
	}
	if c.rail != nil && !c.rail.open {
		return 0, errors.New("rdp: pixels before RAIL window authorization")
	}
	return c.applyBitmapUpdate(sd.Body)
}

const (
	infoTypeLogon         = 0
	infoTypeLogonLong     = 1
	infoTypePlainNotify   = 2
	infoTypeLogonExtended = 3

	logonExAutoReconnect = 0x1
)

func (c *Client) saveSession(body []byte) {
	if c.loggedOn || len(body) < 4 {
		return
	}
	switch binary.LittleEndian.Uint32(body) {
	case infoTypeLogon, infoTypeLogonLong, infoTypePlainNotify:
	case infoTypeLogonExtended:
		if len(body) < 10 || binary.LittleEndian.Uint32(body[6:])&logonExAutoReconnect == 0 {
			return
		}
	default:
		return
	}
	c.loggedOn = true
	if c.OnLogon != nil {
		c.OnLogon()
	}
}

func (c *Client) applyBitmapUpdate(data []byte) (int, error) {
	rects, err := bitmap.ParseBitmapUpdate(data)
	if err != nil {
		return 0, err
	}
	// The upstream pixel decoder returns the aligned source bitmap width,
	// not TS_BITMAP_DATA's inclusive destination bounds. Preserve the wire
	// bounds here so a padded narrow update cannot overwrite adjacent pixels.
	destinations, err := bitmapDestinations(data, rects)
	if err != nil {
		return 0, err
	}
	for i, rect := range rects {
		c.lastBpp = rect.Bpp
		c.blit(rect, destinations[i])
	}
	if c.OnBitmap != nil && len(rects) > 0 {
		c.OnBitmap(rects)
	}
	return len(rects), nil
}

// LastBpp returns the bits-per-pixel of the most recent bitmap rectangle, which
// reports the color depth the server actually chose.
func (c *Client) LastBpp() int {
	return c.lastBpp
}

// DesktopSize returns the negotiated desktop size.
func (c *Client) DesktopSize() (width, height int) {
	w, h := int(c.width), int(c.height)
	if w == 0 {
		w = 1024
	}
	if h == 0 {
		h = 768
	}
	return w, h
}

// bitmapDestinations reads only the per-rectangle geometry and advances over
// the same compressed/raw bodies as the delegated pixel decoder. Bitmap
// source dimensions may include padding; destRight/destBottom are inclusive.
func bitmapDestinations(data []byte, rects []bitmap.Rect) ([]image.Rectangle, error) {
	if len(data) < 4 {
		return nil, errors.New("rdp: truncated bitmap update")
	}
	data = data[4:]
	out := make([]image.Rectangle, len(rects))
	for i, rect := range rects {
		if len(data) < 18 {
			return nil, errors.New("rdp: truncated bitmap rectangle")
		}
		dest := image.Rectangle{
			Min: image.Pt(int(binary.LittleEndian.Uint16(data[0:])), int(binary.LittleEndian.Uint16(data[2:]))),
			Max: image.Pt(int(binary.LittleEndian.Uint16(data[4:]))+1, int(binary.LittleEndian.Uint16(data[6:]))+1),
		}
		if dest.Min.X != rect.DestLeft || dest.Min.Y != rect.DestTop || dest.Empty() || dest.Dx() > rect.Width || dest.Dy() > rect.Height {
			return nil, fmt.Errorf("rdp: invalid bitmap destination %v for %dx%d source", dest, rect.Width, rect.Height)
		}
		out[i] = dest
		flags := binary.LittleEndian.Uint16(data[14:])
		length := int(binary.LittleEndian.Uint16(data[16:]))
		data = data[18:]
		// Compressed bitmaps may carry an eight-byte TS_CD_HEADER.
		if flags&0x0001 != 0 && flags&0x0400 == 0 {
			if len(data) < 8 {
				return nil, errors.New("rdp: truncated bitmap compression header")
			}
			length = int(binary.LittleEndian.Uint16(data[2:]))
			data = data[8:]
		}
		if length > len(data) {
			return nil, errors.New("rdp: truncated bitmap payload")
		}
		data = data[length:]
	}
	return out, nil
}

func (c *Client) blit(rect bitmap.Rect, destination image.Rectangle) {
	r := destination.Intersect(c.fb.Bounds())
	if r.Empty() {
		return
	}
	// Copy whole visible scanline slices, respecting padded source stride
	// and the framebuffer's own stride. Padding never touches the display.
	for y := r.Min.Y; y < r.Max.Y; y++ {
		src := ((y-destination.Min.Y)*rect.Width + r.Min.X - destination.Min.X) * 4
		dst := c.fb.PixOffset(r.Min.X, y)
		copy(c.fb.Pix[dst:dst+r.Dx()*4], rect.RGBA[src:src+r.Dx()*4])
	}
}
