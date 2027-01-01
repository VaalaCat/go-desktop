// Package session is the optional protocol-neutral go-desktop peer adapter.
// It is independent of RFB/RDP, and owns transport framing, not a listener,
// GUI, identity, SSH launcher or authentication. Only use it on explicitly
// authenticated/authorized host-owned streams. Wire v1 is the initial public protocol version.
package session

import (
	"encoding/binary"
	"errors"
	"fmt"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"io"
	"sync"
	"time"
)

const (
	Version         = 1
	MaxControlBytes = 64 << 10
	MaxPayloadBytes = DefaultMaxFramePayload
	MaxVideoBytes   = 16 << 20
)

// Features is the locally supported low 64 bits of the 256-bit Hello mask.
type Features uint64

const (
	FeatureFrames Features = 1 << iota
	FeatureInput
	FeaturePhysicalKeys
	FeatureTypeText
	FeatureClipboard
	FeatureCursor
	FeatureDisplays
	FeatureDisplayManagement
	FeatureNativeVideo
	// FeatureFrameGradient negotiates lossless opaque RGB gradient rectangles.
	FeatureFrameGradient
	// FeatureFrameCopy negotiates exact copy rectangles from the acknowledged immutable frame.
	FeatureFrameCopy
	// FeatureFrameFill negotiates exact single-BGRA-color rectangles.
	FeatureFrameFill
	// FeatureHybridVisual negotiates ordered lossless/video updates with a single visual credit.
	FeatureHybridVisual
	// FeatureRegionVisual adds one simultaneous exact background and H264 ROI.
	FeatureRegionVisual
	// FeatureFrameSparse negotiates exact same-position masked deltas.
	FeatureFrameSparse
	// FeatureFramePalette negotiates self-contained BGRA palette rects.
	FeatureFramePalette
	// FeatureRetainedExact retains one exact desktop substrate across full
	// video packets. Exit can delta from that acknowledged exact sequence.
	FeatureRetainedExact
	// FeatureRankPalette enables bounded frequency-ranked exact BGRA tiles.
	FeatureRankPalette
	// FeatureFrameAnchor retains one bounded, acknowledged full exact image
	// for independently verified cross-frame copy rectangles.
	FeatureFrameAnchor
	// FeatureTextAtlas negotiates independent exact text-strip dictionaries.
	FeatureTextAtlas
	// FeatureResidualANS negotiates bounded channel-predicted gradient coding.
	FeatureResidualANS
	FeatureCodecH264
	FeatureCodecH265
	FeatureCodecAV1
	FeatureCodecVP8
	FeatureCodecVP9
	FeatureFileClipboard
	FeatureSemantic
	FeatureSemanticActions
	FeatureVirtualOutputs
	FeatureVirtualOutputManagement
	// FeatureVisualRaster reserves support for mixed PNG/JPEG raster updates.
	FeatureVisualRaster Features = 1 << 31
	// FeatureResize reserves support for explicit desktop resize requests.
	FeatureResize Features = 1 << 32
	// FeatureTemporalANS negotiates same-position temporal/spatial residual rectangles.
	FeatureTemporalANS Features = 1 << 33
	// FeatureAnchorSpans negotiates bounded exact reference-span rectangles.
	FeatureAnchorSpans Features = 1 << 34
	// FeatureSparseRuns negotiates exact sparse gap/run deltas.
	FeatureSparseRuns Features = 1 << 35
	// FeaturePictureLane negotiates independently ordered picture responses.
	FeaturePictureLane Features = 1 << 36
	// Released Web clients require bit 37 to keep their reliable stream open.
	// The server acknowledges the old framing but sends no legacy preview tiles.
	featureLegacyPreview Features = 1 << 37
	// FeatureExtendedPictureCredit permits a bounded larger credit window for reliable pictures.
	FeatureExtendedPictureCredit Features = 1 << 38
	FeatureOutputSize            Features = 1 << 39
	FeaturePictureLatency        Features = 1 << 40
	FeatureColorDepth            Features = 1 << 41
	FeatureVisualFeedback        Features = 1 << 42
	// FeatureRepairChunks permits a supersedable exact repair transaction.
	FeatureRepairChunks   Features = 1 << 43
	FeatureScrollPixels   Features = 1 << 44
	FeatureScrollWheel120 Features = 1 << 45
	// FeaturePreviewLane permits independently coded, typed adaptive-grid previews.
	FeaturePreviewLane Features = 1 << 46
	FeatureVisualPause Features = 1 << 47
	// Independently negotiated native digitizer capabilities.
	FeatureTouch Features = 1 << 48
	FeaturePen   Features = 1 << 49
	// FeatureRasterAfterVideo permits raster updates over a displayed full video frame.
	FeatureRasterAfterVideo Features = 1 << 50
	allFeatures                      = FeatureFrames | FeatureInput | FeaturePhysicalKeys | FeatureTypeText | FeatureClipboard | FeatureCursor | FeatureDisplays | FeatureDisplayManagement | FeatureNativeVideo | FeatureFrameGradient | FeatureFrameCopy | FeatureFrameFill | FeatureHybridVisual | FeatureRegionVisual | FeatureFrameSparse | FeatureFramePalette | FeatureRetainedExact | FeatureRankPalette | FeatureFrameAnchor | FeatureTextAtlas | FeatureResidualANS | codecFeatures | FeatureFileClipboard | FeatureSemantic | FeatureSemanticActions | FeatureVirtualOutputs | FeatureVirtualOutputManagement | FeatureVisualRaster | FeatureResize | FeatureTemporalANS | FeatureTouch | FeaturePen | FeatureAnchorSpans | FeatureSparseRuns | FeaturePictureLane | FeaturePreviewLane | FeatureExtendedPictureCredit | FeatureOutputSize | FeaturePictureLatency | FeatureColorDepth | FeatureVisualFeedback | FeatureRepairChunks | FeatureScrollPixels | FeatureScrollWheel120 | FeatureVisualPause | FeatureRasterAfterVideo | featureLegacyPreview
)

func (f Features) Has(k Features) bool { return f&k == k }

var (
	ErrUntrusted   = errors.New("session: explicitly trusted authenticated stream required")
	ErrUnsupported = errors.New("session: feature not negotiated")
	ErrClosed      = errors.New("session: closed")
	ErrProtocol    = errors.New("session: invalid wire message")
)

// protocolError identifies a fatal protocol check without including payload bytes.
func protocolError(check string, details ...any) error {
	return fmt.Errorf("%w: %s", ErrProtocol, fmt.Sprintf(check, details...))
}

type kind uint8

const (
	hello              kind = 1
	answer             kind = 2
	failure            kind = 3
	clipboardChanged   kind = 4
	cursorChanged      kind = 5
	bindPicture        kind = 6
	ackVisual          kind = 7
	visualFeedback     kind = 8
	getFrame           kind = 16
	getVideo           kind = 17
	input              kind = 18
	physicalKey        kind = 19
	typeText           kind = 20
	getClipboard       kind = 21
	setClipboard       kind = 22
	getCursor          kind = 23
	listDisplays       kind = 24
	displayModes       kind = 25
	setDisplayMode     kind = 26
	switchDisplay      kind = 27
	getVisual          kind = 28
	getFileOffer       kind = 29
	readFileChunk      kind = 30
	putFileOffer       kind = 31
	putFileChunk       kind = 32
	finishFileOffer    kind = 33
	getSemantic        kind = 34
	performSemantic    kind = 35
	abortFileOffer     kind = 36
	listVirtualOutputs kind = 37
	setVirtualOutput   kind = 38
	resizeDesktop      kind = 39
	setOutputSize      kind = 40
	setPictureLatency  kind = 41
	setColorDepth      kind = 42
	setVisualPaused    kind = 43
	getDigitizer       kind = 64
	touch              kind = 65
	pen                kind = 66
)

type message struct {
	k                      kind
	id                     uint32
	body                   []byte
	receivedAt, dequeuedAt time.Time // local client metadata, not serialized
}
type stream struct {
	io.ReadWriteCloser
	mu    sync.Mutex
	limit int
}

func writeAll(w io.Writer, b []byte) error {
	for len(b) > 0 {
		n, e := w.Write(b)
		if n < 0 || n > len(b) {
			return io.ErrShortWrite
		}
		b = b[n:]
		if e != nil {
			return e
		}
		if n == 0 {
			return io.ErrShortWrite
		}
	}
	return nil
}
func (s *stream) send(k kind, id uint32, b []byte) error {
	if len(b) > s.limit {
		return fmt.Errorf("%w: message size %d", ErrProtocol, len(b))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var h [12]byte
	h[0] = byte(k)
	binary.BigEndian.PutUint32(h[4:], id)
	binary.BigEndian.PutUint32(h[8:], uint32(len(b)))
	if len(b) <= 4<<10 {
		var packet [12 + 4<<10]byte
		copy(packet[:12], h[:])
		copy(packet[12:], b)
		return writeAll(s, packet[:12+len(b)])
	}
	if e := writeAll(s, h[:]); e != nil {
		return e
	}
	return writeAll(s, b)
}
func (s *stream) read(server bool) (message, error) {
	var h [12]byte
	if _, e := io.ReadFull(s, h[:]); e != nil {
		return message{}, e
	}
	side := "viewer"
	if server {
		side = "host"
	}
	if h[1] != 0 || h[2] != 0 || h[3] != 0 {
		return message{}, protocolError("%s.wire_header kind=%d", side, h[0])
	}
	k := kind(h[0])
	id := binary.BigEndian.Uint32(h[4:])
	n := uint64(binary.BigEndian.Uint32(h[8:]))
	limit := uint64(s.limit)
	if server {
		limit = min(limit, MaxControlBytes)
		if k == setClipboard {
			limit = min(uint64(s.limit), desktop.MaxClipboardBytes+12)
		} else if k == putFileChunk {
			limit = min(uint64(s.limit), uint64(MaxFileChunk+FileChunkHeader))
		}
	} else if k == failure || k == clipboardChanged || k == cursorChanged || k == hello {
		limit = min(limit, MaxControlBytes)
	}
	if n > limit {
		return message{}, protocolError("%s.wire_length kind=%d id=%d length=%d limit=%d", side, k, id, n, limit)
	}
	b := make([]byte, int(n))
	_, e := io.ReadFull(s, b)
	return message{k: k, id: id, body: b}, e
}

type negotiation struct {
	features      Features
	pixels, limit int
}

func normalized(features Features, pixels, limit int) negotiation {
	if pixels <= 0 || pixels > frame.DefaultMaxPixels {
		pixels = frame.DefaultMaxPixels
	}
	if limit <= 0 || limit > MaxPayloadBytes {
		limit = MaxPayloadBytes
	}
	return negotiation{features & allFeatures, pixels, limit}
}
func (n negotiation) marshal() []byte {
	b := make([]byte, 48)
	copy(b, "GDS1")
	binary.BigEndian.PutUint32(b[4:8], Version)
	// The high 192 bits at b[8:32] are zero.
	binary.BigEndian.PutUint64(b[32:40], uint64(n.features))
	binary.BigEndian.PutUint32(b[40:44], uint32(n.pixels))
	binary.BigEndian.PutUint32(b[44:48], uint32(n.limit))
	return b
}
func parseHello(b []byte) (negotiation, error) {
	if len(b) != 48 || string(b[:4]) != "GDS1" || binary.BigEndian.Uint32(b[4:8]) != Version {
		return negotiation{}, ErrProtocol
	}
	features := Features(binary.BigEndian.Uint64(b[32:40]))
	pixels := binary.BigEndian.Uint32(b[40:44])
	limit := binary.BigEndian.Uint32(b[44:48])
	if pixels == 0 || pixels > frame.DefaultMaxPixels || limit < 1024 || limit > MaxPayloadBytes {
		return negotiation{}, ErrProtocol
	}
	return negotiation{features & allFeatures, int(pixels), int(limit)}, nil
}
