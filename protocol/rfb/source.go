package rfb

import (
	"context"
	"errors"
	"fmt"
	"image"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/framestore"
)

// Source exposes a connected RFB client's framebuffer and controls as a desktop.
// Run owns the client and must be the only reader of its connection.
type Source struct {
	client *Client

	framesMu          sync.Mutex
	latest            frame.PixelFrame
	changed           chan struct{}
	done              chan struct{}
	runErr            error
	flatRead, rowRead uint64 // demand during the latest published sequence

	inputMu       sync.Mutex
	keysDown      map[uint32]struct{}
	pointer       image.Point
	pointerButton uint8
}

// NewSource prepares a source for a connected CPU framebuffer client.
func NewSource(client *Client) *Source {
	return &Source{client: client, changed: make(chan struct{}), done: make(chan struct{}), keysDown: make(map[uint32]struct{})}
}

// Run requests updates, publishes owned frames and closes the client on exit.
func (s *Source) Run(ctx context.Context) (err error) {
	// 1. Tie the connection and source notifications to this run.
	c := s.client
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()
	defer func() {
		_ = c.Close()
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		s.framesMu.Lock()
		s.runErr = err
		close(s.changed)
		close(s.done)
		s.framesMu.Unlock()
	}()
	if c.nativeMode {
		return ErrNativeVideoRequired
	}
	c.trackCopyRects = true
	if err = c.Request(c.framebufferBounds(), false); err != nil {
		return err
	}

	// 2. Read updates and request a full repaint when the dimensions change.
	resizedSincePublish := false
	for {
		update, err := c.ReadUpdate()
		if err != nil {
			return err
		}
		bounds := update.Buffer.Bounds()
		if update.Resized {
			resizedSincePublish = true
			if c.continuousActive.Load() {
				if err := c.SetContinuousUpdates(true, bounds); err != nil {
					return err
				}
			}
			if err := c.Request(bounds, false); err != nil {
				return err
			}
			continue
		}
		if len(update.Damage) != 0 {
			s.publish(update, c.decodedCopies, resizedSincePublish)
			resizedSincePublish = false
		}
		if !c.continuousActive.Load() {
			if err := c.Request(bounds, true); err != nil {
				return err
			}
		}
	}
}

// publish is reader-goroutine only. Build the immutable snapshot outside
// the notification lock so concurrent consumers never wait for pixel copying.
func (s *Source) publish(update frame.Update, copies []frame.CopyRegion, reset bool) {
	s.framesMu.Lock()
	prior := s.latest
	// A consumer that always asks for contiguous memory would otherwise pay
	// both the sparse freeze and a full materialization on every update.
	// Row consumers take precedence for mixed workloads (e.g. remote stream
	// plus an occasional Agent screenshot). A flat-only read is a per-frame
	// hint, not a permanent mode switch.
	preferFlat := prior.Sequence != 0 && s.flatRead == prior.Sequence && s.rowRead != prior.Sequence
	s.framesMu.Unlock()
	damage := update.Damage
	if reset || prior.Buffer == nil || prior.Buffer.Bounds() != update.Buffer.Bounds() {
		damage = nil
	}
	storagePrior := prior.Buffer
	if preferFlat {
		storagePrior = nil
	}
	pixels := framestore.DecodedSnapshot(storagePrior, update.Buffer, damage, copies)
	next := frame.PixelFrame{Buffer: pixels, Sequence: prior.Sequence + 1, Time: time.Now()}
	if damage != nil {
		next.DamageBase = prior.Sequence
		next.Damage = append([]image.Rectangle(nil), damage...)
		next.DamageTrail = frame.ExtendDamageTrail(prior.DamageTrail, prior.Sequence, next.Sequence, damage)
	}
	s.framesMu.Lock()
	s.latest = next
	close(s.changed)
	s.changed = make(chan struct{})
	s.framesMu.Unlock()
}

// Snapshot materializes contiguous pixels only when explicitly requested.
func (s *Source) Snapshot(ctx context.Context) (frame.Frame, <-chan struct{}, error) {
	f, changed, err := s.snapshot(ctx, false)
	return f.Materialize(), changed, err
}

// PixelSnapshot pairs immutable, potentially shared row storage with the same
// sequence and notification as Snapshot. Encoders can avoid materialization.
func (s *Source) PixelSnapshot(ctx context.Context) (frame.PixelFrame, <-chan struct{}, error) {
	return s.snapshot(ctx, true)
}

func (s *Source) snapshot(ctx context.Context, row bool) (frame.PixelFrame, <-chan struct{}, error) {
	for {
		if err := ctx.Err(); err != nil {
			return frame.PixelFrame{}, nil, err
		}
		s.framesMu.Lock()
		snapshot, changed, err := s.latest, s.changed, s.runErr
		if snapshot.Buffer != nil && err == nil {
			if row {
				s.rowRead = snapshot.Sequence
			} else {
				s.flatRead = snapshot.Sequence
			}
		}
		s.framesMu.Unlock()
		if err != nil || snapshot.Buffer != nil {
			return snapshot, changed, err
		}
		select {
		case <-ctx.Done():
			return frame.PixelFrame{}, nil, ctx.Err()
		case <-changed:
		}
	}
}

var _ desktop.PixelSource = (*Source)(nil)

// Input sends an event and records the pressed keys and buttons for reset.
func (s *Source) Input(ctx context.Context, event desktop.Event) error {
	if event.Kind == desktop.Clipboard {
		return s.SetClipboard(ctx, desktop.ClipboardContent{Text: event.Text})
	}
	return s.withInput(ctx, func() error { return s.sendInput(event) })
}

// sendInput updates the pressed state after a successful write, under inputMu.
func (s *Source) sendInput(event desktop.Event) error {
	if err := s.client.SendInput(event); err != nil {
		return err
	}
	switch event.Kind {
	case desktop.Key:
		if event.Down {
			s.keysDown[event.Keysym] = struct{}{}
		} else {
			delete(s.keysDown, event.Keysym)
		}
	case desktop.Pointer:
		s.pointer, s.pointerButton = event.Position, event.Buttons
	}
	return nil
}

// TypeText uses negotiated text input or sends Unicode key presses and releases.
func (s *Source) TypeText(ctx context.Context, text string) error {
	return s.withInput(ctx, func() error {
		if s.client.TypeTextSupported() {
			return s.client.TypeText(ctx, text)
		}
		if !validTypeText(text, s.client.limits) {
			return ErrInvalidTypeText
		}
		// 1. Validate the whole string and encode printable characters as X11 keysyms.
		keysyms := make([]uint32, 0, len(text))
		for _, r := range text {
			keysym := uint32(r)
			switch r {
			case '\t':
				keysym = 0xff09
			case '\n':
				keysym = 0xff0d
			default:
				if unicode.IsControl(r) {
					return desktop.ErrUnsupportedInput
				}
				if r > 255 {
					keysym |= 0x01000000
				}
			}
			keysyms = append(keysyms, keysym)
		}
		// 2. Type each key, synthesizing Shift only for US shifted ASCII.
		const shiftL, shiftR = 0xffe1, 0xffe2
		_, leftHeld := s.keysDown[shiftL]
		_, rightHeld := s.keysDown[shiftR]
		for _, keysym := range keysyms {
			if err := ctx.Err(); err != nil {
				return err
			}
			shift := !leftHeld && !rightHeld && (keysym >= 'A' && keysym <= 'Z' ||
				strings.ContainsRune("~!@#$%^&*()_+{}|:\"<>?", rune(keysym)))
			if shift {
				if err := s.sendInput(desktop.Event{Kind: desktop.Key, Keysym: shiftL, Down: true}); err != nil {
					return err
				}
			}
			if err := s.sendInput(desktop.Event{Kind: desktop.Key, Keysym: keysym, Down: true}); err != nil {
				return err
			}
			if err := s.sendInput(desktop.Event{Kind: desktop.Key, Keysym: keysym}); err != nil {
				return err
			}
			if shift {
				if err := s.sendInput(desktop.Event{Kind: desktop.Key, Keysym: shiftL}); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// ResetInput releases the keys and buttons pressed through this source.
func (s *Source) ResetInput(ctx context.Context) error {
	return s.withInput(ctx, func() error {
		var err error
		for keysym := range s.keysDown {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			err = errors.Join(err, s.sendInput(desktop.Event{Kind: desktop.Key, Keysym: keysym}))
		}
		if s.pointerButton != 0 {
			err = errors.Join(err, s.sendInput(desktop.Event{Kind: desktop.Pointer, Position: s.pointer}))
		}
		return err
	})
}

// withInput serializes input and closes the connection on cancellation to unblock writes.
func (s *Source) withInput(ctx context.Context, write func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { _ = s.client.Close() })
	defer stop()
	s.inputMu.Lock()
	defer s.inputMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	err := write()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// Resize waits at most five seconds for the server to answer a single-screen resize request.
// A timed-out request blocks further resizes until its reply arrives or the client reconnects.
func (s *Source) Resize(ctx context.Context, size image.Point) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	c := s.client

	// 1. Register one pending request before writing. RFB replies have no request ID.
	c.desktopSizeMu.Lock()
	select {
	case <-s.done:
		c.desktopSizeMu.Unlock()
		return s.runErr
	default:
	}
	if !c.desktopLayout.isSingleScreen() {
		c.desktopSizeMu.Unlock()
		return desktop.ErrUnsupportedDisplayMode
	}
	if c.desktopSizeReply != nil {
		c.desktopSizeMu.Unlock()
		return fmt.Errorf("rfb: previous resize has not been answered")
	}
	reply := make(chan DesktopSizeEvent, 1)
	c.desktopSizeReply = reply
	c.desktopSizeMu.Unlock()

	// 2. Send the request without holding the read-side layout lock.
	// A canceled write cannot leave a partial message on the byte stream.
	stopWrite := context.AfterFunc(ctx, func() { _ = c.Close() })
	err := c.ResizeDesktop(size)
	stopWrite()
	if err != nil {
		c.desktopSizeMu.Lock()
		if c.desktopSizeReply == reply {
			c.desktopSizeReply = nil
		}
		c.desktopSizeMu.Unlock()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}

	// 3. Leave a timed-out request registered until its reply is consumed.
	select {
	case event := <-reply:
		if event.Status != DesktopSizeSuccess {
			return fmt.Errorf("rfb: resize rejected (status %d): %w", event.Status, desktop.ErrDisplayModeUnavailable)
		}
		if event.Layout.Size != size {
			return fmt.Errorf("rfb: resize returned %v, requested %v: %w", event.Layout.Size, size, desktop.ErrDisplayModeUnavailable)
		}
		return nil
	case <-s.done:
		return s.runErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

// IsResizeSupported reports whether the server advertised a resizable single screen.
func (s *Source) IsResizeSupported() bool {
	layout, ok := s.client.DesktopLayout()
	return ok && layout.isSingleScreen()
}

// CursorSnapshot returns the latest independent pointer and its notification.
func (s *Source) CursorSnapshot(ctx context.Context) (desktop.Cursor, <-chan struct{}, error) {
	if err := ctx.Err(); err != nil {
		return desktop.Cursor{}, nil, err
	}
	c := s.client
	c.cursorMu.RLock()
	defer c.cursorMu.RUnlock()
	if c.cursorChanged == nil {
		return desktop.Cursor{}, nil, desktop.ErrCursorUnavailable
	}
	return c.cursor, c.cursorChanged, nil
}

// ClipboardSnapshot returns the remote clipboard and its notification.
func (s *Source) ClipboardSnapshot(ctx context.Context) (desktop.ClipboardSnapshot, <-chan struct{}, error) {
	return s.client.ClipboardSnapshot(ctx)
}

// SetClipboard sets the remote clipboard using the negotiated RFB mode.
func (s *Source) SetClipboard(ctx context.Context, content desktop.ClipboardContent) error {
	return s.withInput(ctx, func() error { return s.client.SetClipboard(ctx, content) })
}
