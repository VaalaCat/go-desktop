package scrcpy

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"io"
	"unicode/utf8"

	"github.com/VaalaCat/go-desktop/media"
)

const (
	defaultPacketBytes        = 16 << 20
	maxPacketBytes            = 64 << 20
	maxDimension              = 16384
	defaultPixels             = 4096 * 4096
	flagSession        uint64 = 1 << 63
	flagConfig         uint64 = 1 << 62
	flagKey            uint64 = 1 << 61
	ptsMask                   = flagKey - 1
)

// VideoOptions describes an externally established video-first v5.2 socket.
// Requires video=true, audio=false, explicitly matched video_codec, send_device_meta=true,
// send_stream_meta=true, send_frame_meta=true. ForwardDummy is true only if
// tunnel_forward and send_dummy_byte are both true.
type VideoOptions struct {
	ServerVersion string
	ForwardDummy  bool
	// Codec selects the upstream video codec; zero preserves H264 compatibility.
	Codec media.Codec
	// MaxPacketBytes bounds both a wire media packet and the merged access unit.
	// Zero selects 16 MiB; maximum 64 MiB.
	MaxPacketBytes int
	// MaxPixels bounds dimensions advertised in each capture session.
	// Zero selects 16 Mi pixels; dimensions individually cannot exceed 16384.
	MaxPixels int
}

func (o VideoOptions) normalized() (VideoOptions, error) {
	if e := checkVersion(o.ServerVersion); e != nil {
		return o, e
	}
	if o.Codec == "" {
		o.Codec = media.H264
	}
	switch o.Codec {
	case media.H264, media.H265, media.AV1, media.VP8, media.VP9:
	default:
		return o, fmt.Errorf("scrcpy: unsupported video codec %q", o.Codec)
	}
	if o.MaxPacketBytes == 0 {
		o.MaxPacketBytes = defaultPacketBytes
	}
	if o.MaxPixels == 0 {
		o.MaxPixels = defaultPixels
	}
	if o.MaxPacketBytes < 1 || o.MaxPacketBytes > maxPacketBytes ||
		o.MaxPixels < 1 || o.MaxPixels > maxDimension*maxDimension {
		return o, fmt.Errorf("scrcpy: invalid video limits")
	}
	return o, nil
}

// Session identifies a capture generation. Size is the encoded size, not
// necessarily the physical device's native screen resolution.
type Session struct {
	Generation    uint64
	Size          image.Point
	ClientResized bool
}

type PacketKind uint8

const (
	SessionPacket PacketKind = iota + 1
	ConfigPacket
	FramePacket
)

// Packet owns its Data. A configuration packet carries codec setup data,
// not an independently displayable picture; PTS is only meaningful for FramePacket.
// PTS is in microseconds, and DTS is not transmitted.
type Packet struct {
	Kind     PacketKind
	Session  Session
	PTS      int64
	Keyframe bool
	Data     []byte
}

// Video reads the exact v5.2 packet boundaries. One caller may read at a time;
// Close is safe concurrently. Use OpenSamples instead for media.Reader.
type Video struct {
	*stream
	r       io.Reader
	opts    VideoOptions
	name    string
	session Session
}

// OpenVideo consumes the device name and codec ID; capture dimensions arrive
// in the first SessionPacket. With valid options the adapter takes exclusive
// ownership immediately (including if handshake fails). A nil or invalid-options
// stream is not consumed. Close must unblock any pending read.
func OpenVideo(ctx context.Context, r io.ReadCloser, opts VideoOptions) (*Video, error) {
	o, e := opts.normalized()
	if e != nil {
		return nil, e
	}
	if r == nil {
		return nil, fmt.Errorf("scrcpy: nil video stream")
	}
	v := &Video{stream: newStream(r), r: r, opts: o}
	if err := v.run(ctx, v.handshake); err != nil {
		_ = v.Close()
		return nil, err
	}
	return v, nil
}

func (v *Video) DeviceName() string { return v.name }
func (v *Video) Codec() media.Codec { return v.opts.Codec }

func (v *Video) handshake() error {
	if v.opts.ForwardDummy {
		var b [1]byte
		if _, e := io.ReadFull(v.r, b[:]); e != nil {
			return e
		}
		if b[0] != 0 {
			return fmt.Errorf("%w: nonzero forward dummy", ErrProtocol)
		}
	}
	var name [64]byte
	if _, e := io.ReadFull(v.r, name[:]); e != nil {
		return e
	}
	n := bytes.IndexByte(name[:], 0)
	if n < 0 || !utf8.Valid(name[:n]) {
		return fmt.Errorf("%w: invalid device name", ErrProtocol)
	}
	for _, b := range name[n:] {
		if b != 0 {
			return fmt.Errorf("%w: device-name padding", ErrProtocol)
		}
	}
	v.name = string(name[:n])
	var codec [4]byte
	if _, e := io.ReadFull(v.r, codec[:]); e != nil {
		return e
	}
	switch binary.BigEndian.Uint32(codec[:]) {
	case 0:
		return ErrDisabled
	case 1:
		return ErrServerConfig
	}
	want := string(v.opts.Codec)
	if len(want) == 3 {
		want = "\x00" + want
	}
	if string(codec[:]) != want {
		return fmt.Errorf("%w: codec ID %x", ErrProtocol, codec)
	}
	return nil
}

// NextPacket reads one packet; a clean boundary EOF closes the socket.
// Errors after any wire I/O are terminal. A not-yet-started context cancellation
// leaves an open stream untouched.
func (v *Video) NextPacket(ctx context.Context) (p Packet, err error) {
	err = v.run(ctx, func() error {
		var e error
		p, e = v.readPacket()
		return e
	})
	if err != nil {
		return Packet{}, err
	}
	return p, nil
}

func (v *Video) readPacket() (Packet, error) {
	var header [12]byte
	if _, e := io.ReadFull(v.r, header[:]); e != nil {
		return Packet{}, e
	}
	flags := binary.BigEndian.Uint64(header[:8])
	if flags&flagSession != 0 {
		tag := binary.BigEndian.Uint32(header[:4])
		w, h := binary.BigEndian.Uint32(header[4:8]), binary.BigEndian.Uint32(header[8:])
		if tag&^1 != 0x80000000 || w < 1 || h < 1 || w > maxDimension || h > maxDimension ||
			uint64(w)*uint64(h) > uint64(v.opts.MaxPixels) || v.session.Generation == ^uint64(0) {
			return Packet{}, fmt.Errorf("%w: invalid capture session", ErrProtocol)
		}
		v.session = Session{Generation: v.session.Generation + 1, Size: image.Pt(int(w), int(h)), ClientResized: tag&1 != 0}
		return Packet{Kind: SessionPacket, Session: v.session}, nil
	}
	if v.session.Generation == 0 {
		return Packet{}, fmt.Errorf("%w: missing capture session", ErrProtocol)
	}
	n := binary.BigEndian.Uint32(header[8:])
	if n == 0 || n > uint32(v.opts.MaxPacketBytes) {
		return Packet{}, fmt.Errorf("%w: packet length %d", ErrProtocol, n)
	}
	kind := FramePacket
	if flags&flagConfig != 0 {
		if flags != flagConfig {
			return Packet{}, fmt.Errorf("%w: invalid config flags", ErrProtocol)
		}
		kind = ConfigPacket
	}
	b := make([]byte, int(n))
	if _, e := io.ReadFull(v.r, b); e != nil {
		if e == io.EOF {
			e = io.ErrUnexpectedEOF
		}
		return Packet{}, e
	}
	// H26x requires Annex-B, not AVCC/HVCC. Other codecs preserve their
	// access-unit bytes; codec validation is the selected decoder's responsibility.
	if (v.opts.Codec == media.H264 || v.opts.Codec == media.H265) && !annexB(b) {
		return Packet{}, fmt.Errorf("%w: expected Annex-B %s data", ErrProtocol, v.opts.Codec)
	}
	return Packet{Kind: kind, Session: v.session, PTS: int64(flags & ptsMask), Keyframe: flags&flagKey != 0, Data: b}, nil
}

func annexB(b []byte) bool {
	// Allow leading zero bytes as specified for Annex-B byte streams.
	i := 0
	for i < len(b) && b[i] == 0 {
		i++
	}
	return i >= 2 && i+1 < len(b) && b[i] == 1
}
