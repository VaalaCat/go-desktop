// Package rfb implements the portable RFB/VNC client and server.
// P0 supports true-color Raw updates, CopyRect decoding, DesktopSize,
// key/pointer messages, and explicit opt-in None security for test/trusted streams.
// It owns no platform, socket listener, renderer, or GUI.
package rfb

import (
	"time"

	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/errcode"
)

const (
	EncodingRaw               int32 = 0
	EncodingZRLE              int32 = 16
	EncodingOpenH264          int32 = 50
	EncodingTight             int32 = 7
	EncodingJPEGQuality0      int32 = -32
	EncodingJPEGQuality9      int32 = -23
	EncodingCopyRect          int32 = 1
	EncodingDesktopSize       int32 = -223
	EncodingLastRect          int32 = -224
	EncodingContinuousUpdates int32 = -313
)

type Limits struct{ MaxPixels, MaxRectangles, MaxText, MaxEncodings int }

func (l Limits) normalized() Limits {
	if l.MaxPixels <= 0 {
		l.MaxPixels = frame.DefaultMaxPixels
	}
	if l.MaxRectangles <= 0 || l.MaxRectangles > 65535 {
		l.MaxRectangles = 4096
	}
	if l.MaxText <= 0 {
		l.MaxText = 1 << 20
	}
	if l.MaxEncodings <= 0 || l.MaxEncodings > 65535 {
		l.MaxEncodings = 1024
	}
	return l
}

type ServerConfig struct {
	// AllowTypeText explicitly enables the private go-desktop UTF-8 text
	// request/response extension. A writable native TextSink is required.
	AllowTypeText bool
	// TypeTextTimeout bounds a native text operation (default 10 seconds).
	TypeTextTimeout time.Duration
	// AllowResize independently authorizes a negotiated native live resize.
	// A source must implement desktop.Resizer; no capture restart is implied.
	AllowResize bool
	// AllowClipboard explicitly enables remote read/write of clipboard text
	// independently from physical-input ReadOnly. Standard CutText is Latin-1.
	AllowClipboard bool
	// DisableExtendedClipboard forces classic CutText even when enabled.
	DisableExtendedClipboard bool
	Name                     string
	AllowNone                bool
	// VNCPassword selects legacy VNCAuth (RFB security type 2) exclusively.
	// 1..8 non-NUL bytes, no truncation; use an authenticated encrypted
	// outer transport for remote connections. Never advertises None when set.
	VNCPassword  string
	ReadOnly     bool
	DisableZRLE  bool
	DisableTight bool
	// AllowJPEG permits standard Tight JPEG only when the viewer offers a
	// quality level. Default remains exact, including idle repair.
	AllowJPEG bool
	// JPEGQuality caps the viewer-negotiated Tight JPEG quality (1–100; zero uses viewer preference).
	JPEGQuality              int
	DisableCopyRect          bool
	DisableContinuousUpdates bool
	// Non-nil explicitly permits lossy video for viewers that advertise it.
	H264Encoder h264.EncoderFactory
	// H264SurfaceEncoder selects native full-frame OpenH264. The Source must
	// additionally implement frame.SurfaceSource to encode native frames.
	// With nil AdaptiveVideo, this is strict native-only: no CPU framebuffer
	// or fallback, and incompatible viewers fail closed. With AdaptiveVideo,
	// CPU snapshots drive damage selection and exact lossless repair. Native
	// encoding then requires the same capture timestamp and freshness channel
	// as the CPU snapshot; if unavailable, only lossless updates are sent.
	// Incompatible with H264Encoder.
	H264SurfaceEncoder h264.SurfaceEncoderFactory
	// AdaptiveVideo is opt-in hybrid video/lossless policy; nil preserves prior explicit always-video behavior.
	AdaptiveVideo    *AdaptiveVideoPolicy
	TileSize         int
	MaxViewers       int
	HandshakeTimeout time.Duration
	WriteTimeout     time.Duration
	Limits           Limits
}
type ClientConfig struct {
	// EnablePhysicalKeys requests standard QEMU Extended Key Events.
	EnablePhysicalKeys bool
	// EnableTypeText requests a private go-desktop text extension; no private
	// text messages are sent until the server acknowledges it.
	EnableTypeText bool
	// EnableExtendedDesktopSize negotiates layout discovery and explicit
	// SetDesktopSize. Legacy DesktopSize remains advertised for fallback.
	EnableExtendedDesktopSize bool
	// EnableClipboard makes inbound ServerCutText observable.
	EnableClipboard bool
	// LegacyClipboardUTF8Fallback accepts valid UTF-8 in classic ServerCutText.
	// Invalid UTF-8 still decodes as ISO-8859-1. Outbound CutText is unchanged.
	LegacyClipboardUTF8Fallback bool
	// DisableExtendedClipboard forces classic CutText even when enabled.
	DisableExtendedClipboard bool
	// EnableCursor negotiates independent pointer shape and position;
	// renderers must consume Client.Cursor instead of burning it into pixels.
	EnableCursor bool
	// EnableLastRect allows a CPU framebuffer server to terminate an update
	// before its advertised rectangle count. The configured rectangle limit still applies.
	EnableLastRect bool
	// ObserveEncoding is an optional CPU framebuffer diagnostic hook for parsed rectangle headers,
	// including pseudo-encodings. It runs on the reader and must not block or re-enter it.
	ObserveEncoding func(int32)
	// ObserveImageEncoding reports successfully decoded image rectangles, with Tight JPEG
	// distinguished from lossless Tight. The reader calls it synchronously.
	ObserveImageEncoding func(string)
	// MetadataWake receives a coalescible signal for cursor or clipboard changes.
	// The receiver must leave the channel open while it is attached.
	MetadataWake chan<- struct{}
	// ContinuousUpdates opts into server-driven updates after explicit support response.
	ContinuousUpdates bool
	AllowNone         bool
	// VNCPassword requires VNCAuth type 2 without downgrade to None.
	VNCPassword string
	// TruncateVNCPassword uses only the first eight bytes for legacy VNCAuth.
	TruncateVNCPassword bool
	Limits              Limits
	PixelFormat         *PixelFormat
	DisableResize       bool
	DisableCopyRect     bool
	DisableZRLE         bool
	DisableTight        bool
	PreferTight         bool
	// JPEGQuality offers standard Tight JPEG quality (1–100; zero disables).
	// It is quantized to the protocol’s ten levels; the server may stay exact.
	JPEGQuality int
	H264Decoder h264.DecoderFactory
	// H264SurfaceDecoder explicitly selects native-only full-frame
	// OpenH264 decoding. Use ReadSurfaceUpdate/RunSurface, not ReadUpdate/Run.
	// The client never allocates a CPU framebuffer or accepts CPU encoding
	// fallback in this mode. Incompatible with H264Decoder.
	H264SurfaceDecoder h264.SurfaceDecoderFactory
}

// ErrNativeVideoRequired identifies strict native-video incompatibility.
// Reconnect using the ordinary lossless or CPU H264 configuration if needed.
var ErrNativeVideoRequired = errcode.New("native-video-required", "rfb: native full-frame OpenH264 required")

var ErrSecurity = errcode.New("security-negotiation", "rfb: no compatible security configuration; supply VNCAuth credentials or explicitly allow None only on trusted streams")

// ErrAuthentication reports a rejected VNCAuth challenge without exposing credentials.
var ErrAuthentication = errcode.New("auth-failed", "rfb: authentication failed")
