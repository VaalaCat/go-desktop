// Package client adapts the RDP wire client to stable go-desktop frames and input.
package client

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	grdp "github.com/VaalaCat/go-desktop/protocol/rdp/internal/clientwire"
	"github.com/VaalaCat/go-desktop/protocol/rdp/internal/keymap"
)

type ClientConfig struct {
	Domain, Username, Password, CertificateFingerprint string
	// RequireNLA refuses a TLS-only or other non-CredSSP session.
	RequireNLA bool
	// SPNEGO uses SPNEGO-wrapped NTLM rather than the default bare token.
	SPNEGO        bool
	Width, Height int
	Timeout       time.Duration
	// DisableGFX explicitly requests legacy bitmap updates. Normally the
	// graphics pipeline is offered, with legacy fallback if not negotiated.
	// Actual negotiated mode is observable with GFXActive.
	DisableGFX bool
	// H264Decoder additionally enables GFX AVC420/444 capability negotiation.
	// The decoder must return unmodified planar YCbCr 4:2:0 samples in order.
	// Supplying a factory with DisableGFX is invalid. No decoder is loaded by default.
	H264Decoder h264.YCbCrDecoderFactory
	// EnableClipboard is explicit consent to exchange host-supplied clipboard data.
	// No automatic local or remote clipboard reading is performed by this adapter.
	EnableClipboard bool
	// EnableFileClipboard explicitly allows host-owned file offers and range pulls.
	EnableFileClipboard bool
	// EnableCursor enables immutable remote pointer shape/position snapshots.
	EnableCursor bool
	// MaxTouchContacts explicitly enables standard RDPEI input (1–256 local contacts).
	// Zero does not open the input virtual channel. The remote server may limit contacts.
	MaxTouchContacts uint16
}

var ErrNoUpdate = errors.New("rdp: no graphical update")

type Client struct {
	c               *grdp.Client
	conn            net.Conn
	stop            func() bool
	pumpMu, inputMu sync.Mutex
	once            sync.Once
	seq             uint64
	buttons         uint8
	compositor      *grdp.Compositor
	cancel          context.CancelFunc
	gfxVideoUpdates atomic.Uint64
	clipboard       *clipboardState
	pointer         *pointerState
	closed          atomic.Bool
	digitizer       *digitizerState
	gfxSerial       uint64 // mutated synchronously by PumpFrame callbacks under pumpMu
}

// Connect requires an explicitly pinned SHA256 certificate fingerprint and a
// caller-owned net.Conn. No default insecure certificate acceptance, no
// legacy Standard Security, no drive/clipboard file redirection enabled.
func Connect(ctx context.Context, conn net.Conn, cfg ClientConfig) (*Client, error) {
	return connect(ctx, conn, cfg, "")
}

func connect(ctx context.Context, conn net.Conn, cfg ClientConfig, remoteAlias string) (*Client, error) {
	if conn == nil {
		return nil, errors.New("rdp: nil stream")
	}
	if e := ctx.Err(); e != nil {
		conn.Close()
		return nil, e
	}
	pin := strings.ReplaceAll(cfg.CertificateFingerprint, ":", "")
	if b, e := hex.DecodeString(pin); e != nil || len(b) != 32 {
		conn.Close()
		return nil, errors.New("rdp: verified SHA-256 certificate fingerprint required")
	}
	if cfg.MaxTouchContacts > 256 {
		conn.Close()
		return nil, errors.New("rdp: invalid touch contact count")
	}
	if cfg.Width <= 0 {
		cfg.Width = 1024
	}
	if cfg.Height <= 0 {
		cfg.Height = 768
	}
	if int64(cfg.Width)*int64(cfg.Height) > frame.DefaultMaxPixels || cfg.Width > 65535 || cfg.Height > 65535 {
		conn.Close()
		return nil, errors.New("rdp: invalid desktop request")
	}
	if cfg.H264Decoder != nil && cfg.DisableGFX {
		conn.Close()
		return nil, errors.New("rdp: H264 decoder requires the graphics pipeline")
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 10 * time.Second
	}
	used := false
	opts := []grdp.Option{grdp.WithDesktopSize(uint16(cfg.Width), uint16(cfg.Height)), grdp.WithServerCertFingerprint(pin), grdp.WithClientName("go-desktop"), grdp.WithTimeout(cfg.Timeout), grdp.WithDialer(func(_, _ string) (net.Conn, error) {
		if used {
			return nil, errors.New("rdp: caller stream already used")
		}
		used = true
		return conn, nil
	})}
	if remoteAlias != "" {
		opts = append(opts, grdp.WithRemoteApp(remoteAlias))
	}
	if cfg.RequireNLA {
		opts = append(opts, grdp.WithRequireNLA())
	}
	if cfg.SPNEGO {
		opts = append(opts, grdp.WithSPNEGO())
	}
	sessionCtx, cancel := context.WithCancel(ctx)
	client := &Client{conn: conn, cancel: cancel}
	if cfg.MaxTouchContacts > 0 {
		client.digitizer = &digitizerState{}
		opts = append(opts, grdp.WithDigitizer(cfg.MaxTouchContacts))
	}
	if !cfg.DisableGFX && remoteAlias == "" {
		client.compositor = grdp.NewCompositor()
		client.compositor.OnFrame = func(_ image.Rectangle) { client.gfxSerial++ }
		opts = append(opts, grdp.WithGFX(client.compositor, client.videoOptions(sessionCtx, cfg)))
	}
	g := grdp.NewClient("host-owned:3389", cfg.Domain, cfg.Username, cfg.Password, opts...)
	if cfg.EnableFileClipboard && !cfg.EnableClipboard {
		cancel()
		conn.Close()
		return nil, errors.New("rdp: file clipboard requires EnableClipboard")
	}
	if cfg.EnableClipboard {
		client.clipboard = newClipboardState()
		client.clipboard.allowFiles = cfg.EnableFileClipboard
		g.AllowFileClipboard = cfg.EnableFileClipboard
		g.OnClipboardFormats = client.clipboard.announce
	}
	if cfg.EnableCursor {
		client.pointer = newPointerState()
		g.OnPointer = client.pointer.shape
		g.OnFastPath = client.pointer.fastPath
	}
	stop := context.AfterFunc(sessionCtx, func() { conn.Close() })
	if e := g.Connect(); e != nil {
		stop()
		cancel()
		_ = g.Close()
		conn.Close()
		return nil, e
	}
	client.c, client.stop = g, stop
	return client, nil
}

// NLA reports actual negotiated CredSSP.
func (c *Client) NLA() bool { return c.c.NLA() }

// GFXActive reports the negotiated RDP graphics pipeline, not merely that it
// was advertised. The legacy mode is false even if the client offered GFX.
func (c *Client) GFXActive() bool { c.pumpMu.Lock(); defer c.pumpMu.Unlock(); return c.c.GFXActive() }

// ReadFrame owns upstream PumpFrame and converts its mutable RGBA to a stable
// BGRA8 buffer. Single reader; no GUI or raw TCP dialing in the adapter.
func (c *Client) ReadFrame(wait time.Duration) (frame.Frame, error) {
	c.pumpMu.Lock()
	defer c.pumpMu.Unlock()
	before := c.gfxSerial
	n, e := c.c.PumpFrame(wait)
	if e != nil {
		return frame.Frame{}, e
	}
	var pix []byte
	var w, h, stride int
	if c.compositor != nil && c.c.GFXActive() {
		for codec, count := range c.c.GFXUnsupported() {
			if count > 0 {
				return frame.Frame{}, fmt.Errorf("rdp: unsupported GFX codec %#x (%d updates)", codec, count)
			}
		}
		// Dynamic graphics channel updates may leave PumpFrame's legacy bitmap
		// rectangle count at zero; OnFrame observes the compositor's actual frame.
		if c.gfxSerial == before {
			return frame.Frame{}, ErrNoUpdate
		}
		pix, w, h = c.compositor.Picture()
		stride = w * 4
	} else {
		if n == 0 {
			return frame.Frame{}, ErrNoUpdate
		}
		im := c.c.Framebuffer()
		if im == nil {
			return frame.Frame{}, ErrNoUpdate
		}
		w, h = im.Bounds().Dx(), im.Bounds().Dy()
		stride = im.Stride
		pix = im.Pix[im.PixOffset(im.Bounds().Min.X, im.Bounds().Min.Y):]
	}
	b, e := copyRGBA(pix, stride, w, h)
	if e != nil {
		return frame.Frame{}, e
	}
	c.seq++
	c.observeDigitizerLocked(image.Pt(w, h))
	return frame.Frame{Buffer: b, Sequence: c.seq, Time: time.Now()}, nil
}

// The upstream framebuffer is mutable and borrowed until the next pump.
// Copy tightly packed BGRA once, from either the legacy or GFX RGBA output.
func copyRGBA(pix []byte, stride, w, h int) (*frame.Buffer, error) {
	b, e := frame.New(w, h, 0)
	if e != nil {
		return nil, e
	}
	// A subimage may end partway through its backing store's last row.
	if stride < w*4 || len(pix) < w*4 || (h-1) > ((len(pix)-w*4)/stride) {
		return nil, fmt.Errorf("rdp: invalid RGBA surface layout")
	}
	for y := 0; y < h; y++ {
		src, dst := pix[y*stride:y*stride+w*4], b.Row(y, 0, w)
		frame.SwapRedBlue(dst, src, true)
	}
	return b, nil
}
func (c *Client) SendInput(ev desktop.Event) error {
	c.inputMu.Lock()
	defer c.inputMu.Unlock()
	switch ev.Kind {
	case desktop.Key:
		if s, ok := keymap.Scancode(ev.Keysym); ok {
			return c.c.KeyScancode(s.Code, ev.Down, s.Extended)
		}
		if ev.Keysym&0xff000000 == 0x01000000 {
			if ev.Down {
				return c.writeUnicodeRune(rune(ev.Keysym & 0xffffff))
			}
			return nil
		}
		return desktop.ErrUnsupportedInput
	case desktop.Scroll:
		if err := ev.ValidateScroll(); err != nil {
			return err
		}
		if ev.ScrollUnit != desktop.ScrollWheel120 {
			return desktop.ErrUnsupportedInput
		}
		return c.c.MouseScroll(uint16(ev.Position.X), uint16(ev.Position.Y), ev.ScrollX, ev.ScrollY)
	case desktop.Pointer:
		if ev.Position.X < 0 || ev.Position.Y < 0 || ev.Position.X > 65535 || ev.Position.Y > 65535 {
			return fmt.Errorf("rdp: invalid pointer position")
		}
		x, y := uint16(ev.Position.X), uint16(ev.Position.Y)
		if e := c.c.MouseMove(x, y); e != nil {
			return e
		}
		for _, m := range []struct {
			mask uint8
			b    grdp.MouseButton
		}{{1, grdp.ButtonLeft}, {2, grdp.ButtonMiddle}, {4, grdp.ButtonRight}} {
			if ev.Buttons&m.mask != c.buttons&m.mask {
				if e := c.c.MouseButton(m.b, ev.Buttons&m.mask != 0, x, y); e != nil {
					return e
				}
			}
		}
		if ev.Buttons&8 != 0 && c.buttons&8 == 0 {
			if e := c.c.MouseWheel(x, y, 120); e != nil {
				return e
			}
		}
		if ev.Buttons&16 != 0 && c.buttons&16 == 0 {
			if e := c.c.MouseWheel(x, y, -120); e != nil {
				return e
			}
		}
		if c.c.HorizontalWheel() {
			if ev.Buttons&32 != 0 && c.buttons&32 == 0 {
				if err := c.c.MouseScroll(x, y, -120, 0); err != nil {
					return err
				}
			}
			if ev.Buttons&64 != 0 && c.buttons&64 == 0 {
				if err := c.c.MouseScroll(x, y, 120, 0); err != nil {
					return err
				}
			}
		}
		c.buttons = ev.Buttons
		return nil
	default:
		return desktop.ErrUnsupportedInput
	}
}
func (c *Client) Close() error {
	var e error
	c.once.Do(func() {
		c.closed.Store(true)
		c.cancel()
		c.stop()
		c.conn.Close()
		c.pumpMu.Lock()
		defer c.pumpMu.Unlock()
		c.inputMu.Lock()
		defer c.inputMu.Unlock()
		if c.clipboard != nil {
			c.clipboard.close()
		}
		if c.pointer != nil {
			c.pointer.close()
		}
		e = c.c.Close()
	})
	return e
}
