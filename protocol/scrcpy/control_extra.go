package scrcpy

import (
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"io"
	"math"
	"strings"
	"unicode/utf8"
)

const (
	MaxClipboardSend    = (1 << 18) - 14
	MaxClipboardReceive = (1 << 18) - 5
)

// ScrollEvent specifies v5.2 signed scroll units in [-16,16]. Coordinates
// refer to the current encoded video dimensions, as with TouchEvent.
type ScrollEvent struct {
	Position, Size       image.Point
	Horizontal, Vertical float64
	Buttons              uint32
}

func validPosition(p, s image.Point) bool {
	return s.X > 0 && s.Y > 0 && s.X <= 65535 && s.Y <= 65535 && int64(p.X) >= math.MinInt32 && int64(p.X) <= math.MaxInt32 && int64(p.Y) >= math.MinInt32 && int64(p.Y) <= math.MaxInt32
}
func writePosition(b []byte, p, s image.Point) {
	binary.BigEndian.PutUint32(b[0:4], uint32(int32(p.X)))
	binary.BigEndian.PutUint32(b[4:8], uint32(int32(p.Y)))
	binary.BigEndian.PutUint16(b[8:10], uint16(s.X))
	binary.BigEndian.PutUint16(b[10:12], uint16(s.Y))
}
func scrollFixed(v float64) (uint16, bool) {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < -16 || v > 16 {
		return 0, false
	}
	n := int32(v * 2048)
	return uint16(int16(min(n, math.MaxInt16))), true
}
func (c *Control) SendScroll(ctx context.Context, e ScrollEvent) error {
	h, hOK := scrollFixed(e.Horizontal)
	v, vOK := scrollFixed(e.Vertical)
	if !hOK || !vOK || !validPosition(e.Position, e.Size) {
		return fmt.Errorf("scrcpy: invalid scroll event")
	}
	var b [21]byte
	b[0] = 3
	writePosition(b[1:13], e.Position, e.Size)
	binary.BigEndian.PutUint16(b[13:15], h)
	binary.BigEndian.PutUint16(b[15:17], v)
	binary.BigEndian.PutUint32(b[17:21], e.Buttons)
	return c.write(ctx, b[:])
}

// ControlOptions describes an already established duplex control socket.
// AllowClipboard and AllowUHID gate explicit operations, and FlexDisplay MUST
// correspond to the host's upstream flex-display/new-display configuration.
// Requesting resize on a physical scrcpy capture may terminate that server.
type ControlOptions struct {
	ServerVersion  string
	AllowClipboard bool
	AllowUHID      bool
	FlexDisplay    bool
}

// DuplexControl supports independent one-at-a-time incoming device messages
// and writes; each direction is context-aware and independently serialized.
// As with Control, any started I/O error or cancellation closes this socket.
type DuplexControl struct {
	*Control
	r        io.Reader
	opts     ControlOptions
	readGate chan struct{}
}

func OpenDuplexControl(rw io.ReadWriteCloser, o ControlOptions) (*DuplexControl, error) {
	if rw == nil {
		return nil, fmt.Errorf("scrcpy: nil duplex control stream")
	}
	c, e := OpenControl(rw, o.ServerVersion)
	if e != nil {
		return nil, e
	}
	return &DuplexControl{Control: c, r: rw, opts: o, readGate: make(chan struct{}, 1)}, nil
}

type ClipboardKey uint8

const (
	ClipboardNoKey ClipboardKey = iota
	ClipboardCopyKey
	ClipboardCutKey
)

// RequestClipboard optionally asks the device to send a copy/cut shortcut.
// The response is a DeviceClipboard message; no host clipboard is accessed.
func (c *DuplexControl) RequestClipboard(ctx context.Context, key ClipboardKey) error {
	if !c.opts.AllowClipboard || key > ClipboardCutKey {
		return fmt.Errorf("scrcpy: clipboard unavailable or invalid key")
	}
	return c.write(ctx, []byte{8, byte(key)})
}

// SetClipboard asks the device to set text. paste is strictly explicit;
// nonzero sequence requests an upstream acknowledgement, not paste success.
func (c *DuplexControl) SetClipboard(ctx context.Context, sequence uint64, text string, paste bool) error {
	if !c.opts.AllowClipboard || len(text) > MaxClipboardSend || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return fmt.Errorf("scrcpy: invalid or unauthorized clipboard")
	}
	b := make([]byte, 14+len(text))
	b[0] = 9
	binary.BigEndian.PutUint64(b[1:9], sequence)
	if paste {
		b[9] = 1
	}
	binary.BigEndian.PutUint32(b[10:14], uint32(len(text)))
	copy(b[14:], text)
	return c.write(ctx, b)
}

// RequestResize sends the upstream flex-display resize message. The host must
// wait for Video's next SessionPacket to learn the actual resulting size.
func (c *DuplexControl) RequestResize(ctx context.Context, size image.Point) error {
	if !c.opts.FlexDisplay || size.X < 1 || size.Y < 1 || size.X > maxDimension || size.Y > maxDimension || uint64(size.X)*uint64(size.Y) > defaultPixels {
		return fmt.Errorf("scrcpy: invalid or unavailable flex display resize")
	}
	var b [5]byte
	b[0] = 21
	binary.BigEndian.PutUint16(b[1:3], uint16(size.X))
	binary.BigEndian.PutUint16(b[3:5], uint16(size.Y))
	return c.write(ctx, b[:])
}

// ResetVideo requests an encoder reset; it does not fabricate a keyframe.
func (c *Control) ResetVideo(ctx context.Context) error { return c.write(ctx, []byte{17}) }

type UHIDDevice struct {
	ID, VendorID, ProductID uint16
	Name                    string
	Descriptor              []byte
}

func (c *DuplexControl) CreateUHID(ctx context.Context, d UHIDDevice) error {
	if !c.opts.AllowUHID || len(d.Name) > 255 || !utf8.ValidString(d.Name) || strings.ContainsRune(d.Name, 0) || len(d.Descriptor) == 0 || len(d.Descriptor) > 65535 {
		return fmt.Errorf("scrcpy: invalid or unauthorized UHID create")
	}
	b := make([]byte, 10+len(d.Name)+len(d.Descriptor))
	b[0] = 12
	binary.BigEndian.PutUint16(b[1:3], d.ID)
	binary.BigEndian.PutUint16(b[3:5], d.VendorID)
	binary.BigEndian.PutUint16(b[5:7], d.ProductID)
	b[7] = byte(len(d.Name))
	copy(b[8:], d.Name)
	n := 8 + len(d.Name)
	binary.BigEndian.PutUint16(b[n:n+2], uint16(len(d.Descriptor)))
	copy(b[n+2:], d.Descriptor)
	return c.write(ctx, b)
}
func (c *DuplexControl) SendUHID(ctx context.Context, id uint16, report []byte) error {
	if !c.opts.AllowUHID || len(report) == 0 || len(report) > 65535 {
		return fmt.Errorf("scrcpy: invalid or unauthorized UHID report")
	}
	b := make([]byte, 5+len(report))
	b[0] = 13
	binary.BigEndian.PutUint16(b[1:3], id)
	binary.BigEndian.PutUint16(b[3:5], uint16(len(report)))
	copy(b[5:], report)
	return c.write(ctx, b)
}
func (c *DuplexControl) DestroyUHID(ctx context.Context, id uint16) error {
	if !c.opts.AllowUHID {
		return fmt.Errorf("scrcpy: UHID unauthorized")
	}
	var b [3]byte
	b[0] = 14
	binary.BigEndian.PutUint16(b[1:], id)
	return c.write(ctx, b[:])
}

type DeviceMessageKind uint8

const (
	DeviceClipboard DeviceMessageKind = iota + 1
	DeviceClipboardAck
	DeviceUHIDOutput
)

// DeviceMessage owns its data. No automatic copy, echo or retry is performed.
type DeviceMessage struct {
	Kind     DeviceMessageKind
	Text     string
	Sequence uint64
	ID       uint16
	Data     []byte
}

func (c *DuplexControl) ReadDeviceMessage(ctx context.Context) (msg DeviceMessage, err error) {
	select {
	case c.readGate <- struct{}{}:
		defer func() { <-c.readGate }()
	case <-ctx.Done():
		return msg, ctx.Err()
	case <-c.closed:
		return msg, io.ErrClosedPipe
	}
	err = c.run(ctx, func() error {
		var h [8]byte
		if _, e := io.ReadFull(c.r, h[:1]); e != nil {
			return e
		}
		switch h[0] {
		case 0:
			if !c.opts.AllowClipboard {
				return fmt.Errorf("%w: unsolicited clipboard", ErrProtocol)
			}
			if _, e := io.ReadFull(c.r, h[:4]); e != nil {
				return e
			}
			n := binary.BigEndian.Uint32(h[:4])
			if n > MaxClipboardReceive {
				return fmt.Errorf("%w: clipboard length", ErrProtocol)
			}
			b := make([]byte, int(n))
			if _, e := io.ReadFull(c.r, b); e != nil {
				return e
			}
			if !utf8.Valid(b) || strings.ContainsRune(string(b), 0) {
				return fmt.Errorf("%w: clipboard text", ErrProtocol)
			}
			msg = DeviceMessage{Kind: DeviceClipboard, Text: string(b)}
		case 1:
			if !c.opts.AllowClipboard {
				return fmt.Errorf("%w: unsolicited clipboard ack", ErrProtocol)
			}
			if _, e := io.ReadFull(c.r, h[:]); e != nil {
				return e
			}
			msg = DeviceMessage{Kind: DeviceClipboardAck, Sequence: binary.BigEndian.Uint64(h[:])}
		case 2:
			if !c.opts.AllowUHID {
				return fmt.Errorf("%w: unsolicited UHID output", ErrProtocol)
			}
			if _, e := io.ReadFull(c.r, h[:4]); e != nil {
				return e
			}
			n := binary.BigEndian.Uint16(h[2:4])
			b := make([]byte, int(n))
			if _, e := io.ReadFull(c.r, b); e != nil {
				return e
			}
			msg = DeviceMessage{Kind: DeviceUHIDOutput, ID: binary.BigEndian.Uint16(h[:2]), Data: b}
		default:
			return fmt.Errorf("%w: unknown device message", ErrProtocol)
		}
		return nil
	})
	if err != nil {
		return DeviceMessage{}, err
	}
	return msg, nil
}
