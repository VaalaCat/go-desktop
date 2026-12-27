package rfb

import (
	"bufio"
	"context"
	"fmt"
	"image"
	"io"
	"sync"
	"sync/atomic"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/rfb/internal/wire"
)

// Client manages one RFB connection. Connect takes ownership of the stream.
// Request and SendInput are write-serialized; exactly one caller may read updates.
type Client struct {
	keyboard                                      keyboardClient
	desktopSizeMu                                 sync.RWMutex
	desktopLayout                                 DesktopLayout
	desktopSizeReply                              chan DesktopSizeEvent
	desktopSizeEvent                              DesktopSizeEvent
	desktopSizeReceived                           bool
	extendedDesktopSize                           bool
	lastReadExtended                              bool // reader goroutine only
	legacyClipboardUTF8Fallback                   bool
	clipboardEnabled                              bool
	clipboardMu                                   sync.Mutex
	clipboard                                     desktop.ClipboardSnapshot
	clipboardChanged                              chan struct{}
	clipboardClosed                               bool
	clipExtendedRequested, clipExtendedNegotiated bool
	clipPeer                                      clipExtended
	clipLocal                                     desktop.ClipboardContent
	clipLocalKnown                                bool
	cursorEnabled                                 bool
	continuousRequested                           bool
	continuousSupported, continuousActive         atomic.Bool
	cursorMu                                      sync.RWMutex
	cursor                                        desktop.Cursor
	cursorChanged                                 chan struct{}
	cursorReceived                                bool
	ctx                                           context.Context
	video                                         videoDecoder
	nativeVideo                                   surfaceVideoDecoder
	nativeMode                                    bool
	nativeBounds                                  image.Rectangle
	nativeSequence                                uint64
	videoMu                                       sync.Mutex
	conn                                          io.ReadWriteCloser
	info                                          ServerInfo
	limits                                        Limits
	format                                        PixelFormat
	buffer                                        *frame.Buffer
	read                                          *bufio.Reader
	write                                         *bufio.Writer
	writeMu                                       sync.Mutex
	closeOnce                                     sync.Once
	closeErr                                      error
	stop                                          func() bool
	resize, copyRect                              bool
	zrleEnabled                                   bool
	tightEnabled                                  bool
	tight                                         tightDecoder
	zrle                                          zrleDecoder
	scratch                                       []byte
	lastRect                                      bool
	observeEncoding                               func(int32)
	observeImageEncoding                          func(string)
	metadataWake                                  chan<- struct{}
	trackCopyRects                                bool               // only the reader-owned Source enables this
	decodedCopies                                 []frame.CopyRegion // reused between framebuffer updates
}

func Connect(ctx context.Context, conn io.ReadWriteCloser, cfg ClientConfig) (*Client, error) {
	if conn == nil {
		return nil, fmt.Errorf("rfb: nil connection")
	}
	if cfg.JPEGQuality < 0 || cfg.JPEGQuality > 100 || cfg.JPEGQuality > 0 && (cfg.DisableTight || cfg.H264SurfaceDecoder != nil) {
		conn.Close()
		return nil, fmt.Errorf("rfb: JPEG quality requires Tight and a value 1..100")
	}
	c := &Client{continuousRequested: cfg.ContinuousUpdates, clipboardEnabled: cfg.EnableClipboard, clipboardChanged: make(chan struct{}), cursorEnabled: cfg.EnableCursor, ctx: ctx, video: videoDecoder{factory: cfg.H264Decoder}, nativeVideo: surfaceVideoDecoder{factory: cfg.H264SurfaceDecoder}, nativeMode: cfg.H264SurfaceDecoder != nil, conn: conn, limits: cfg.Limits.normalized(), format: DefaultPixelFormat(), resize: !cfg.DisableResize, copyRect: !cfg.DisableCopyRect, zrleEnabled: !cfg.DisableZRLE, tightEnabled: !cfg.DisableTight}
	c.legacyClipboardUTF8Fallback = cfg.LegacyClipboardUTF8Fallback
	c.lastRect = cfg.EnableLastRect && !c.nativeMode
	c.observeEncoding = cfg.ObserveEncoding
	c.observeImageEncoding = cfg.ObserveImageEncoding
	c.metadataWake = cfg.MetadataWake
	if c.cursorEnabled {
		c.cursorChanged = make(chan struct{})
	}
	c.clipExtendedRequested = cfg.EnableClipboard && !cfg.DisableExtendedClipboard
	c.extendedDesktopSize = cfg.EnableExtendedDesktopSize && !cfg.DisableResize
	c.stop = context.AfterFunc(ctx, func() { _ = conn.Close() })
	c.keyboard.physicalRequested = cfg.EnablePhysicalKeys
	c.keyboard.textRequested = cfg.EnableTypeText
	ok := false
	defer func() {
		if !ok {
			_ = c.Close()
		}
	}()
	if cfg.PixelFormat != nil {
		c.format = *cfg.PixelFormat
	}
	if e := c.format.validate(); e != nil {
		return nil, e
	}
	if c.nativeMode {
		if cfg.H264Decoder != nil || c.format.Depth != 24 {
			return nil, fmt.Errorf("%w: incompatible client codec/pixel format", ErrNativeVideoRequired)
		}
		c.copyRect = false
		c.tightEnabled = false
		c.zrleEnabled = false
	}
	password := cfg.VNCPassword
	if cfg.TruncateVNCPassword && len(password) > 8 {
		password = password[:8]
	}
	var e error
	c.info, e = clientHandshake(conn, c.limits, cfg.AllowNone, password)
	if e != nil {
		return nil, e
	}
	if c.nativeMode {
		size := image.Pt(c.info.Width, c.info.Height)
		if e = validateVideoSize(size, c.limits.MaxPixels); e != nil {
			return nil, e
		}
		c.nativeBounds = image.Rectangle{Max: size}
	} else {
		c.buffer, e = frame.New(c.info.Width, c.info.Height, c.limits.MaxPixels)
		if e != nil {
			return nil, e
		}
	}
	c.read = bufio.NewReaderSize(conn, 64*1024)
	c.write = bufio.NewWriterSize(wire.FullWriter{Writer: conn}, 16*1024)
	var pf [20]byte
	format := c.format.marshal()
	copy(pf[4:], format[:])
	if e = wire.Write(c.write, pf[:]); e != nil {
		return nil, e
	}
	enc := []int32{}
	if c.nativeMode || c.video.factory != nil && c.format.Depth == 24 {
		enc = append(enc, EncodingOpenH264)
	}
	if c.tightEnabled && cfg.PreferTight {
		enc = append(enc, EncodingTight)
	}
	if c.zrleEnabled {
		enc = append(enc, EncodingZRLE)
	}
	if c.tightEnabled && !cfg.PreferTight {
		enc = append(enc, EncodingTight)
	}
	if c.tightEnabled && cfg.JPEGQuality > 0 {
		enc = append(enc, EncodingJPEGQuality0+int32((cfg.JPEGQuality-1)/10))
	}
	if c.cursorEnabled {
		enc = append(enc, EncodingRichCursor, EncodingPointerPos, EncodingVMwarePointerPos)
	}
	if c.clipExtendedRequested {
		enc = append(enc, EncodingExtendedClipboard)
	}
	if !c.nativeMode {
		enc = append(enc, EncodingRaw)
	}
	if c.copyRect {
		enc = append(enc, EncodingCopyRect)
	}
	if c.lastRect {
		enc = append(enc, EncodingLastRect)
	}
	if c.resize {
		enc = append(enc, EncodingDesktopSize)
	}
	if c.extendedDesktopSize {
		enc = append(enc, EncodingExtendedDesktopSize)
	}
	if c.continuousRequested {
		enc = append(enc, EncodingContinuousUpdates)
	}
	if c.keyboard.physicalRequested {
		enc = append(enc, EncodingQEMUExtendedKeyEvent)
	}
	if c.keyboard.textRequested {
		enc = append(enc, EncodingGoDesktopTypeText)
	}
	b := make([]byte, 4+4*len(enc))
	b[0] = msgEncodings
	wire.Put16(b[2:], uint16(len(enc)))
	for i, v := range enc {
		wire.Put32(b[4+4*i:], uint32(v))
	}
	if e = wire.Write(c.write, b); e != nil {
		return nil, e
	}
	if e = c.write.Flush(); e != nil {
		return nil, e
	}
	ok = true
	return c, nil
}
func (c *Client) Info() ServerInfo { return c.info }
func (c *Client) Close() error {
	c.closeOnce.Do(func() {
		c.closeKeyboard()
		c.closeClipboard()
		c.cursorMu.Lock()
		if c.cursorChanged != nil {
			close(c.cursorChanged)
			c.cursorChanged = nil
		}
		c.cursorMu.Unlock()
		if c.stop != nil {
			c.stop()
		}
		c.closeErr = c.conn.Close()
		c.videoMu.Lock()
		c.video.resetAll()
		c.nativeVideo.close()
		c.videoMu.Unlock()
	})
	return c.closeErr
}
func (c *Client) send(b []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if e := wire.Write(c.write, b); e != nil {
		return e
	}
	return c.write.Flush()
}

// Request asks for a framebuffer update. For incremental=false, the server
// should send every pixel in r. The next response can contain a DesktopSize.
func (c *Client) Request(r image.Rectangle, incremental bool) error {
	if r.Empty() || r.Min.X < 0 || r.Min.Y < 0 || r.Max.X > 65535 || r.Max.Y > 65535 {
		return fmt.Errorf("rfb: invalid update request %v", r)
	}
	var b [10]byte
	b[0] = msgRequest
	if incremental {
		b[1] = 1
	}
	wire.Put16(b[2:], uint16(r.Min.X))
	wire.Put16(b[4:], uint16(r.Min.Y))
	wire.Put16(b[6:], uint16(r.Dx()))
	wire.Put16(b[8:], uint16(r.Dy()))
	return c.send(b[:])
}
func (c *Client) SendInput(e desktop.Event) error {
	switch e.Kind {
	case desktop.Key:
		var b [8]byte
		b[0] = msgKey
		if e.Down {
			b[1] = 1
		}
		wire.Put32(b[4:], e.Keysym)
		return c.send(b[:])
	case desktop.Pointer:
		if e.Position.X < 0 || e.Position.Y < 0 || e.Position.X > 65535 || e.Position.Y > 65535 {
			return fmt.Errorf("rfb: invalid pointer coordinates")
		}
		var b [6]byte
		b[0] = msgPointer
		b[1] = e.Buttons
		wire.Put16(b[2:], uint16(e.Position.X))
		wire.Put16(b[4:], uint16(e.Position.Y))
		return c.send(b[:])
	case desktop.Clipboard:
		return c.SetClipboard(c.ctx, desktop.ClipboardContent{Text: e.Text})
	default:
		return fmt.Errorf("rfb: unsupported input kind %d", e.Kind)
	}
}

// ReadUpdate processes the next framebuffer update. The caller must not retain
// Buffer beyond the next call without cloning it. Bell and server clipboard
// messages are consumed; an enabled ClipboardSnapshot observes text independently.
func (c *Client) ReadUpdate() (frame.Update, error) {
	if c.nativeMode {
		return frame.Update{}, fmt.Errorf("%w: use ReadSurfaceUpdate", ErrNativeVideoRequired)
	}
	if e := c.nextFramebufferMessage(); e != nil {
		return frame.Update{}, e
	}
	return c.readFramebuffer()
}

func (c *Client) framebufferBounds() image.Rectangle {
	if c.nativeMode {
		return c.nativeBounds
	}
	return c.buffer.Bounds()
}
func (c *Client) nextFramebufferMessage() error {
	for {
		var typ [1]byte
		if e := wire.Read(c.read, typ[:]); e != nil {
			return e
		}
		switch typ[0] {
		case 0:
			return nil
		case msgGoDesktopTypeText:
			if e := c.readTextResponse(); e != nil {
				return e
			}
			continue
		case 2:
			continue // Bell
		case 150:
			if !c.continuousRequested {
				return fmt.Errorf("rfb: unsolicited ContinuousUpdates message")
			}
			first := !c.continuousSupported.Swap(true)
			c.continuousActive.Store(false)
			if first {
				if e := c.SetContinuousUpdates(true, c.framebufferBounds()); e != nil {
					return e
				}
			}
			continue
		case 3:
			var pad [3]byte
			if e := wire.Read(c.read, pad[:]); e != nil {
				return e
			}
			text, ext, e := readCutText(c.read, c.limits, c.clipExtendedRequested)
			if e != nil {
				return e
			}
			if ext != nil {
				if e = c.handleExtendedClipboard(*ext); e != nil {
					return e
				}
			} else {
				c.publishClipboard(text)
			}
		default:
			return fmt.Errorf("rfb: unsupported server message %d", typ[0])
		}
	}
}
func (c *Client) readFramebuffer() (frame.Update, error) {
	c.decodedCopies = c.decodedCopies[:0]
	var out frame.Update
	c.lastReadExtended = false
	pixelSeen := false
	var head [3]byte
	if e := wire.Read(c.read, head[:]); e != nil {
		return out, e
	}
	n := int(wire.U16(head[1:]))
	unknownCount := n == 65535 && c.lastRect
	if !unknownCount && n > c.limits.MaxRectangles {
		return out, fmt.Errorf("rfb: too many rectangles %d", n)
	}
	if unknownCount {
		// Allow one extra header for LastRect, never one extra data rectangle.
		n = min(65535, c.limits.MaxRectangles+1)
	}
	terminated := false
	legacySizeSeen := false
	var total int64
	limit := min(int64(c.limits.MaxPixels), int64(65535)*65535) * 4
	for i := 0; i < n; i++ {
		var h [12]byte
		if e := wire.Read(c.read, h[:]); e != nil {
			return out, e
		}
		x, y, w, hh := int(wire.U16(h[:])), int(wire.U16(h[2:])), int(wire.U16(h[4:])), int(wire.U16(h[6:]))
		enc := int32(wire.U32(h[8:]))
		if c.observeEncoding != nil {
			c.observeEncoding(enc)
		}
		if enc == EncodingLastRect {
			if !c.lastRect {
				return out, fmt.Errorf("rfb: unsolicited LastRect")
			}
			terminated = true
			break
		}
		if i >= c.limits.MaxRectangles {
			return out, fmt.Errorf("rfb: rectangle budget exceeded")
		}
		if legacySizeSeen {
			return out, fmt.Errorf("rfb: rectangle after DesktopSize")
		}
		r := image.Rect(x, y, x+w, y+hh)
		if handled, e := c.handleKeyboardAck(enc, x, y, w, hh); handled {
			if e != nil {
				return out, e
			}
			continue
		}
		if enc == EncodingExtendedDesktopSize {
			resized, e := c.readExtendedDesktopSize(x, y, w, hh, pixelSeen)
			if e != nil {
				return out, e
			}
			out.Resized = out.Resized || resized
			continue
		}
		if enc == EncodingRichCursor || enc == EncodingPointerPos || enc == EncodingVMwarePointerPos {
			if e := c.readCursor(enc, x, y, w, hh); e != nil {
				return out, e
			}
			continue
		}
		if enc == EncodingDesktopSize {
			if c.lastReadExtended {
				return out, fmt.Errorf("rfb: mixed DesktopSize variants")
			}
			if !c.resize || (i != n-1 && !c.lastRect) || x != 0 || y != 0 {
				return out, fmt.Errorf("rfb: unexpected DesktopSize")
			}
			b, e := frame.New(w, hh, c.limits.MaxPixels)
			if e != nil {
				return out, e
			}
			c.videoMu.Lock()
			c.video.resetAll()
			c.videoMu.Unlock()
			c.buffer = b
			legacySizeSeen = true
			out.Resized = true
			out.Damage = nil
			continue
		}
		pixelSeen = true
		if r.Empty() || !r.In(c.buffer.Bounds()) {
			return out, fmt.Errorf("rfb: invalid rectangle %v (bounds %v)", r, c.buffer.Bounds())
		}
		total += int64(w) * int64(hh)
		if total > limit {
			return out, fmt.Errorf("rfb: framebuffer update pixel budget exceeded")
		}
		var name string
		switch enc {
		case EncodingRaw:
			name = "Raw"
			rowBytes := w * c.format.bytes()
			if cap(c.scratch) < rowBytes {
				c.scratch = make([]byte, rowBytes)
			}
			scratch := c.scratch[:rowBytes]
			for yy := y; yy < y+hh; yy++ {
				if e := wire.Read(c.read, scratch); e != nil {
					return out, e
				}
				c.format.decode(c.buffer.Row(yy, x, w), scratch)
			}
		case EncodingOpenH264:
			name = "OpenH264"
			if c.video.factory == nil || c.format.Depth != 24 {
				return out, fmt.Errorf("rfb: H264 not enabled")
			}
			c.videoMu.Lock()
			e := c.video.decode(c.ctx, c.read, c.buffer, r)
			c.videoMu.Unlock()
			if e != nil {
				return out, e
			}
		case EncodingTight:
			name = "Tight"
			if !c.tightEnabled {
				return out, fmt.Errorf("rfb: Tight not enabled")
			}
			if e := c.tight.decode(c.read, c.buffer, r, c.format); e != nil {
				return out, e
			}
			if c.tight.decodedJPEG {
				name = "Tight JPEG"
			}
		case EncodingZRLE:
			name = "ZRLE"
			if !c.zrleEnabled {
				return out, fmt.Errorf("rfb: ZRLE not enabled")
			}
			if e := c.zrle.decode(c.read, c.buffer, r, c.format); e != nil {
				return out, e
			}
		case EncodingCopyRect:
			name = "CopyRect"
			if !c.copyRect {
				return out, fmt.Errorf("rfb: CopyRect not enabled")
			}
			var src [4]byte
			if e := wire.Read(c.read, src[:]); e != nil {
				return out, e
			}
			sx, sy := int(wire.U16(src[:])), int(wire.U16(src[2:]))
			sr := image.Rect(sx, sy, sx+w, sy+hh)
			if !sr.In(c.buffer.Bounds()) {
				return out, fmt.Errorf("rfb: invalid CopyRect source %v", sr)
			}
			if c.trackCopyRects && len(c.decodedCopies) < 256 {
				c.decodedCopies = append(c.decodedCopies, frame.CopyRegion{Destination: r, Source: sr.Min})
			}
			if y > sy && y < sy+hh {
				for k := hh - 1; k >= 0; k-- {
					copy(c.buffer.Row(y+k, x, w), c.buffer.Row(sy+k, sx, w))
				}
			} else {
				for k := 0; k < hh; k++ {
					copy(c.buffer.Row(y+k, x, w), c.buffer.Row(sy+k, sx, w))
				}
			}
		default:
			return out, fmt.Errorf("rfb: unsupported encoding %d", enc)
		}
		if c.observeImageEncoding != nil {
			c.observeImageEncoding(name)
		}
		out.Damage = append(out.Damage, r)
	}
	if unknownCount && !terminated {
		return out, fmt.Errorf("rfb: missing LastRect terminator")
	}
	out.Buffer = c.buffer
	return out, nil
}

// Run performs the usual full then incremental update loop. The callback
// runs on the reader goroutine, so renderers should return promptly or clone
// the borrowed frame themselves. Cancellation closes the owned connection.
func (c *Client) Run(ctx context.Context, render func(frame.Update) error) error {
	if c.nativeMode {
		return fmt.Errorf("%w: use RunSurface", ErrNativeVideoRequired)
	}
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()
	defer c.Close()
	if e := c.Request(c.buffer.Bounds(), false); e != nil {
		return e
	}
	for {
		u, e := c.ReadUpdate()
		if e != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return e
		}
		if render != nil && (!c.lastReadExtended || u.Resized || len(u.Damage) != 0) {
			if e = render(u); e != nil {
				return e
			}
		}
		if c.continuousActive.Load() {
			if !u.Resized {
				continue
			}
			if e = c.SetContinuousUpdates(true, c.buffer.Bounds()); e != nil {
				return e
			}
		}
		if e = c.Request(c.buffer.Bounds(), !u.Resized || c.lastReadExtended); e != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return e
		}
	}
}

// ContinuousUpdates reports acknowledged server support and current mode.
func (c *Client) ContinuousUpdates() (supported, active bool) {
	return c.continuousSupported.Load(), c.continuousActive.Load()
}

// SetContinuousUpdates changes server-driven region after negotiation. A
// disable is acknowledged asynchronously; ReadUpdate must own the reader.
func (c *Client) SetContinuousUpdates(enable bool, r image.Rectangle) error {
	if !c.continuousSupported.Load() {
		return fmt.Errorf("rfb: continuous updates not negotiated")
	}
	if enable && (r.Empty() || r.Min.X < 0 || r.Min.Y < 0 || r.Max.X > 65535 || r.Max.Y > 65535) {
		return fmt.Errorf("rfb: invalid continuous region")
	}
	var b [10]byte
	b[0] = 150
	if enable {
		b[1] = 1
		wire.Put16(b[2:], uint16(r.Min.X))
		wire.Put16(b[4:], uint16(r.Min.Y))
		wire.Put16(b[6:], uint16(r.Dx()))
		wire.Put16(b[8:], uint16(r.Dy()))
	}
	if e := c.send(b[:]); e != nil {
		return e
	}
	c.continuousActive.Store(enable)
	return nil
}
