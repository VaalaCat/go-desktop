//go:build linux && !android

// go-desktop bridge: borrow an already initialized VA display and encode an
// externally imported or processed VA surface. Only compressed output is mapped.
package vaapi

import (
	"context"
	"fmt"
	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/vaengine/codec"
	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/vaengine/vaapi/sys"
	"github.com/VaalaCat/go-desktop/media"
	"image"
	"io"
	"math"
	"sync"
)

type NativeEncoder struct{ e *encoder }

func NewNativeH264(displayID uintptr, width, height int, fps float64, bitrate, gop int) (*NativeEncoder, error) {
	return NewNativeVideoEncoder(displayID, media.H264, width, height, fps, bitrate, gop, 90000)
}
func engineCodec(c media.Codec) (codec.Codec, error) {
	switch c {
	case media.H264:
		return codec.H264, nil
	case media.H265:
		return codec.HEVC, nil
	case media.AV1:
		return codec.AV1, nil
	default:
		return "", codec.ErrUnsupported
	}
}
func NewNativeVideoEncoder(displayID uintptr, format media.Codec, width, height int, fps float64, bitrate, gop int, timescale int32) (*NativeEncoder, error) {
	native, e := engineCodec(format)
	if e != nil {
		return nil, e
	}
	if timescale <= 0 {
		return nil, codec.ErrInvalidData
	}
	if displayID == 0 || width < 2 || height < 2 || width%2 != 0 || height%2 != 0 || fps < 1 || fps > 120 || math.IsNaN(fps) || bitrate <= 0 || gop <= 0 {
		return nil, fmt.Errorf("vaapi: invalid native encoder config")
	}
	if err := sys.Load(); err != nil {
		return nil, err
	}
	d := &display{dpy: displayID, fd: -1, borrowed: true, vendor: sys.QueryVendorString(displayID)}
	if err := d.queryProfiles(); err != nil {
		return nil, err
	}
	profile := codec.ProfileMain
	if native == codec.H264 {
		profile = codec.ProfileBaseline
	}
	cfg := codec.EncoderConfig{Codec: native, Width: width, Height: height, InputFormat: codec.NV12, Profile: profile, LowLatency: true, FrameRate: fps, Bitrate: bitrate, KeyframeInterval: gop, RateControl: codec.VBR, BT709: true, TimeScale: timescale}
	enc, err := newEncoderInput(cfg, d, true)
	if err != nil {
		return nil, err
	}
	return &NativeEncoder{enc}, nil
}

type NativePacket struct {
	Data     []byte
	PTS, DTS int64
	Keyframe bool
}

func (n *NativeEncoder) InputSize() image.Point { return image.Pt(n.e.alignedW, n.e.alignedH) }
func (n *NativeEncoder) Encode(ctx context.Context, surface uint32, pts int64, reset bool) ([]byte, error) {
	p, e := n.EncodePacket(ctx, surface, pts, reset)
	return p.Data, e
}
func (n *NativeEncoder) EncodePacket(ctx context.Context, surface uint32, pts int64, reset bool) (NativePacket, error) {
	if n == nil || n.e == nil {
		return NativePacket{}, codec.ErrClosed
	}
	e := n.e
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return NativePacket{}, codec.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return NativePacket{}, err
	}
	if surface == math.MaxUint32 {
		return NativePacket{}, codec.ErrInvalidData
	}
	if err := e.encodeSurface(surface, pts, reset); err != nil {
		return NativePacket{}, err
	}
	if len(e.pending) != 1 {
		return NativePacket{}, fmt.Errorf("vaapi: unexpected native encode packet backlog")
	}
	packet := e.pending[0]
	e.pending = e.pending[:0]
	if len(packet.Data) == 0 || len(packet.Data) > 16<<20 {
		return NativePacket{}, fmt.Errorf("vaapi: invalid native access unit")
	}
	return NativePacket{Data: packet.Data, PTS: packet.PTS, DTS: packet.DTS, Keyframe: packet.Keyframe}, nil
}
func (n *NativeEncoder) Close() error {
	if n == nil || n.e == nil {
		return nil
	}
	return n.e.Close()
}

type NativeDecoder struct{ d *decoder }
type nativeOutput struct {
	s             *surface
	width, height int
	pts           int64
}
type NativePicture struct {
	ID                          uint32
	Width, Height, CropX, CropY int
	PTS                         int64
	Release                     func()
}

func NewNativeH264Decoder(displayID uintptr) (*NativeDecoder, error) {
	return NewNativeVideoDecoder(displayID, media.H264, 90000)
}
func NewNativeVideoDecoder(displayID uintptr, format media.Codec, timescale int32) (*NativeDecoder, error) {
	native, e := engineCodec(format)
	if e != nil {
		return nil, e
	}
	if timescale <= 0 {
		return nil, codec.ErrInvalidData
	}
	if displayID == 0 {
		return nil, codec.ErrInvalidData
	}
	if err := sys.Load(); err != nil {
		return nil, err
	}
	d := &display{dpy: displayID, fd: -1, borrowed: true, vendor: sys.QueryVendorString(displayID)}
	if err := d.queryProfiles(); err != nil {
		return nil, err
	}
	supported := false
	for _, p := range decodeCandidates(native) {
		supported = supported || d.decodeProfiles[p]
	}
	if !supported {
		return nil, codec.ErrUnsupported
	}
	cfg := codec.DecoderConfig{Codec: native, OutputFormat: codec.NV12, TimeScale: timescale, DisplayOrder: false}
	dec := newDecoder(cfg, d)
	dec.nativeOutput = true
	return &NativeDecoder{dec}, nil
}
func (n *NativeDecoder) Send(ctx context.Context, au []byte, pts int64) error {
	if n == nil || n.d == nil {
		return codec.ErrClosed
	}
	if len(au) == 0 || len(au) > 16<<20 {
		return codec.ErrInvalidData
	}
	return n.d.Send(ctx, codec.Packet{Data: au, PTS: pts, DTS: pts})
}
func (n *NativeDecoder) ReceiveNative(ctx context.Context) (NativePicture, error) {
	if n == nil || n.d == nil {
		return NativePicture{}, codec.ErrClosed
	}
	d := n.d
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return NativePicture{}, codec.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return NativePicture{}, err
	}
	if len(d.nativePending) > 0 {
		out := d.nativePending[0]
		s := out.s
		if st := sys.SyncSurface(d.dpy.dpy, s.id); st != sys.StatusSuccess {
			return NativePicture{}, vaError("vaSyncSurface", st)
		}
		copy(d.nativePending, d.nativePending[1:])
		d.nativePending[len(d.nativePending)-1] = nativeOutput{}
		d.nativePending = d.nativePending[:len(d.nativePending)-1]
		d.nativeLeases++
		var once sync.Once
		return NativePicture{ID: s.id, Width: out.width, Height: out.height, PTS: out.pts, Release: func() { once.Do(func() { d.mu.Lock(); s.nativeRefs--; d.nativeLeases--; d.mu.Unlock() }) }}, nil
	}
	if len(d.pending) == 0 {
		if d.flushed {
			return NativePicture{}, io.EOF
		}
		return NativePicture{}, codec.ErrAgain
	}
	s := d.pending[0]
	if st := sys.SyncSurface(d.dpy.dpy, s.id); st != sys.StatusSuccess {
		return NativePicture{}, vaError("vaSyncSurface", st)
	}
	copy(d.pending, d.pending[1:])
	d.pending[len(d.pending)-1] = nil
	d.pending = d.pending[:len(d.pending)-1]
	s.pendingOutput = false
	s.nativeRefs++
	d.nativeLeases++
	var once sync.Once
	return NativePicture{ID: s.id, Width: s.width, Height: s.height, CropX: s.cropX, CropY: s.cropY, PTS: s.pts, Release: func() { once.Do(func() { d.mu.Lock(); s.nativeRefs--; d.nativeLeases--; d.mu.Unlock() }) }}, nil
}
func (n *NativeDecoder) Close() error {
	if n == nil || n.d == nil {
		return nil
	}
	return n.d.Close()
}

func (n *NativeDecoder) Flush(ctx context.Context) error {
	if n == nil || n.d == nil {
		return codec.ErrClosed
	}
	return n.d.Flush(ctx)
}

// NativeCapability reports driver profiles on this exact initialized display.
// Export/import of a particular surface modifier still requires validation.
type NativeCapability struct {
	Codec          media.Codec
	Decode, Encode bool
	MaxSize        image.Point
}

func ProbeNativeVideo(displayID uintptr) ([]NativeCapability, error) {
	if displayID == 0 {
		return nil, codec.ErrInvalidData
	}
	if err := sys.Load(); err != nil {
		return nil, err
	}
	d := &display{dpy: displayID, fd: -1, borrowed: true, vendor: sys.QueryVendorString(displayID)}
	if err := d.queryProfiles(); err != nil {
		return nil, err
	}
	var out []NativeCapability
	for _, format := range []media.Codec{media.H264, media.H265, media.AV1} {
		c, _ := engineCodec(format)
		var cap NativeCapability
		cap.Codec = format
		for _, p := range decodeCandidates(c) {
			if d.decodeProfiles[p] {
				w, h := d.maxPictureSize(p, sys.EntrypointVLD)
				cap.Decode = true
				cap.MaxSize = image.Pt(w, h)
				break
			}
		}
		profile := codec.ProfileMain
		if c == codec.H264 {
			profile = codec.ProfileBaseline
		}
		for _, p := range encodeProfiles(c, profile) {
			if ep, ok := d.encodeEntrypoint(p); ok {
				w, h := d.maxPictureSize(p, ep)
				cap.Encode = true
				if cap.MaxSize.X == 0 {
					cap.MaxSize.X = w
				} else if w > 0 {
					cap.MaxSize.X = min(cap.MaxSize.X, w)
				}
				if cap.MaxSize.Y == 0 {
					cap.MaxSize.Y = h
				} else if h > 0 {
					cap.MaxSize.Y = min(cap.MaxSize.Y, h)
				}
				break
			}
		}
		if cap.Decode || cap.Encode {
			out = append(out, cap)
		}
	}
	return out, nil
}
