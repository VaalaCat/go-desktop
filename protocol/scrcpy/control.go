package scrcpy

import (
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"io"
	"strings"
	"unicode/utf8"
)

// Control is the write-only subset of v5.2 client input messages. Caller must
// have opened the separate second socket after video, with audio=false,
// control=true, clipboard_autosync=false; no device messages are requested.
// It does not access or synchronize clipboard, install apps, or manage the host.
// Writes are serialized, and Close is safe concurrently.
type Control struct {
	*stream
	w         io.Writer
	writeGate chan struct{}
}

// OpenControl takes ownership of the established control stream on success.
// There is no wire handshake or authentication on this socket.
func OpenControl(w io.WriteCloser, serverVersion string) (*Control, error) {
	if e := checkVersion(serverVersion); e != nil {
		return nil, e
	}
	if w == nil {
		return nil, fmt.Errorf("scrcpy: nil control stream")
	}
	return &Control{stream: newStream(w), w: w, writeGate: make(chan struct{}, 1)}, nil
}

type KeyAction uint8

const (
	KeyDown KeyAction = iota
	KeyUp
)

// KeyEvent uses Android KeyEvent constants, not USB HID or a host scancode.
// For true HID/UHID keyboards an additional negotiated control implementation
// is required. This adapter never silently translates physical codes.
type KeyEvent struct {
	Action    KeyAction
	KeyCode   uint32
	Repeat    uint32
	MetaState uint32
}

func (c *Control) SendKey(ctx context.Context, e KeyEvent) error {
	if e.Action > KeyUp || e.KeyCode > 0x7fffffff || e.Repeat > 0x7fffffff {
		return fmt.Errorf("scrcpy: invalid key event")
	}
	var b [14]byte
	b[1] = byte(e.Action)
	binary.BigEndian.PutUint32(b[2:6], e.KeyCode)
	binary.BigEndian.PutUint32(b[6:10], e.Repeat)
	binary.BigEndian.PutUint32(b[10:14], e.MetaState)
	return c.write(ctx, b[:])
}

type TouchAction uint8

const (
	TouchDown TouchAction = iota
	TouchUp
	TouchMove
	TouchCancel
)

// TouchEvent uses a client-selected pointer ID (uint64 bit pattern, including
// upstream reserved IDs) and coordinates in the current capture dimensions,
// not the host display. Pressure is unsigned 0.16 fixed-point (65535 means 1).
// Button fields use Android MotionEvent.button constants.
type TouchEvent struct {
	Action       TouchAction
	PointerID    uint64
	Position     image.Point
	Size         image.Point
	Pressure     uint16
	ActionButton uint32
	Buttons      uint32
}

func (c *Control) SendTouch(ctx context.Context, e TouchEvent) error {
	if e.Action > TouchCancel || e.Size.X < 1 || e.Size.Y < 1 || e.Size.X > 65535 || e.Size.Y > 65535 ||
		int64(e.Position.X) < -2147483648 || int64(e.Position.X) > 2147483647 ||
		int64(e.Position.Y) < -2147483648 || int64(e.Position.Y) > 2147483647 {
		return fmt.Errorf("scrcpy: invalid touch event")
	}
	var b [32]byte
	b[0] = 2
	b[1] = byte(e.Action)
	binary.BigEndian.PutUint64(b[2:10], e.PointerID)
	binary.BigEndian.PutUint32(b[10:14], uint32(int32(e.Position.X)))
	binary.BigEndian.PutUint32(b[14:18], uint32(int32(e.Position.Y)))
	binary.BigEndian.PutUint16(b[18:20], uint16(e.Size.X))
	binary.BigEndian.PutUint16(b[20:22], uint16(e.Size.Y))
	binary.BigEndian.PutUint16(b[22:24], e.Pressure)
	binary.BigEndian.PutUint32(b[24:28], e.ActionButton)
	binary.BigEndian.PutUint32(b[28:32], e.Buttons)
	return c.write(ctx, b[:])
}

// SendText sends upstream INJECT_TEXT (maximum 300 UTF-8 bytes). It does NOT
// promise arbitrary Unicode injection: Android's key-character map in scrcpy
// may reject some characters. Success means only the message was sent.
// No clipboard fallback is performed; oversized text is rejected, not truncated.
func (c *Control) SendText(ctx context.Context, text string) error {
	if len(text) == 0 || len(text) > 300 || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return fmt.Errorf("scrcpy: invalid text event (expected 1..300 UTF-8 bytes)")
	}
	b := make([]byte, 5+len(text))
	b[0] = 1
	binary.BigEndian.PutUint32(b[1:5], uint32(len(text)))
	copy(b[5:], text)
	return c.write(ctx, b)
}

func (c *Control) write(ctx context.Context, b []byte) error {
	select {
	case c.writeGate <- struct{}{}:
		defer func() { <-c.writeGate }()
	case <-ctx.Done():
		return ctx.Err()
	case <-c.closed:
		return io.ErrClosedPipe
	}
	return c.run(ctx, func() error {
		for len(b) > 0 {
			n, e := c.w.Write(b)
			if e != nil {
				return e
			}
			if n <= 0 || n > len(b) {
				return io.ErrShortWrite
			}
			b = b[n:]
		}
		return nil
	})
}
