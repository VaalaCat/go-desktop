package session

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"github.com/VaalaCat/go-desktop/codec/lossless"
	"image"
	"time"

	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
)

// AdaptiveVideoPolicy switches whole visual updates between exact lossless
// damage and video, with JPEG fallback when negotiated. Region optionally negotiates a separate video rectangle
// over an exact background. Text and scroll remain exact when detected, and
// idle repair restores exact pixels. Hardware policy is opt-in. Invalid or
// zero settings use conservative bounded defaults.
type AdaptiveVideoPolicy struct {
	EnterFraction, ExitFraction float64
	EnterFrames                 int
	IdleRepair                  time.Duration
	// Region enables separately negotiated mixed background + video ROI.
	Region *RegionVideoPolicy
	// NativeClassifier explicitly approves continuing already-active full-frame
	// H264 for a verified native acquisition. Dirty metadata alone cannot
	// distinguish videos from scroll/text. Nil retains the exact CPU policy.
	// The callback must know the content is video-safe (e.g. an explicitly
	// selected video-only source or GPU inspection), never infer from area
	// alone or perform a CPU readback. A false/error answer forces exact repair.
	NativeClassifier func(context.Context, NativeVideoCandidate) (bool, error)
}

// NativeVideoCandidate lends the exact native snapshot for synchronous
// classification; the callback must not close, modify or retain the lease.
// DirtyFraction is validated DXGI dirty-only coverage, not changed pixels.
type NativeVideoCandidate struct {
	Frame         frame.SurfaceFrame
	Size          image.Point
	DirtyFraction float64
}

func (p AdaptiveVideoPolicy) normalized() AdaptiveVideoPolicy {
	if !(p.EnterFraction > 0 && p.EnterFraction <= 1) {
		p.EnterFraction = .35
	}
	if !(p.ExitFraction > 0 && p.ExitFraction <= p.EnterFraction) {
		p.ExitFraction = p.EnterFraction / 2
	}
	if p.EnterFrames < 1 {
		p.EnterFrames = 3
	}
	p.EnterFrames = min(p.EnterFrames, 60)
	if p.IdleRepair <= 0 {
		p.IdleRepair = 250 * time.Millisecond
	}
	p.IdleRepair = max(10*time.Millisecond, min(p.IdleRepair, 5*time.Second))
	return p
}

// VisualMode is the kind of one complete, ordered visual update. A caller
// never treats a lossy decoded picture as the baseline of a lossless delta.
type VisualMode uint8

const (
	VisualNone VisualMode = iota
	VisualLossless
	VisualH264
	VisualRegion
	// VisualRaster carries independently coded image damage over the last displayed image.
	VisualRaster VisualMode = 4
	// VisualPreview changes only the independent JPEG overlay.
	VisualPreview VisualMode = 5
	// VisualVideo is the codec-independent name of the legacy numeric video mode.
	VisualVideo = VisualH264
)

// VisualUpdate must be drawn in return order, including multiple updates
// with the same sequence. A preview never advances the reliable sequence.
type VisualUpdate struct {
	Mode    VisualMode
	Frame   frame.Frame     // immutable exact background, VisualLossless or VisualRegion
	Video   VideoPacket     // Annex-B, VisualH264 or VisualRegion
	Region  image.Rectangle // overlay bounds for VisualRegion
	Raster  RasterUpdate    // compressed rectangles, VisualRaster
	Preview *PreviewUpdate  // optional overlay change, also on reliable updates
	// Reset signals a new presentation context. On lossless repair, display
	// the entire reconstructed Frame, even if it arrived as a wire delta.
	Reset bool
}

func (v VisualUpdate) Sequence() uint64 {
	if v.Mode == VisualH264 {
		return v.Video.Sequence
	}
	if v.Mode == VisualRaster || v.Mode == VisualPreview {
		return v.Raster.Sequence
	}
	return v.Frame.Sequence
}
func (v VisualUpdate) Size() image.Point {
	if v.Mode == VisualH264 {
		return v.Video.Size
	}
	if v.Mode == VisualRaster || v.Mode == VisualPreview {
		return v.Raster.Size
	}
	if v.Frame.Buffer != nil {
		return v.Frame.Buffer.Bounds().Size()
	}
	return image.Point{}
}

// NextVisual requests one negotiated hybrid visual update, or exact legacy
// frames when the remote peer only supports FeatureFrames. The host owns
// rendering/decoding and must consume every update in order. The client keeps
// up to two raw replies outstanding and decodes one per call.
func (c *Client) NextVisual(ctx context.Context) (VisualUpdate, error) {
	if !c.n.features.Has(FeatureHybridVisual) {
		f, err := c.NextFrame(ctx)
		if err != nil {
			return VisualUpdate{}, err
		}
		return VisualUpdate{Mode: VisualLossless, Frame: f, Reset: f.DamageBase == 0}, nil
	}
	c.visualMu.Lock()
	defer c.visualMu.Unlock()
	var p []byte
	var err error
	if c.preview == nil {
		p, err = c.nextPicture(ctx, FeatureHybridVisual, getVisual)
	} else {
		if err := c.fillPictures(ctx, FeatureHybridVisual, getVisual); err != nil {
			return VisualUpdate{}, err
		}
		reply := c.pictureReplies[0]
		var m message
	loop:
		for {
			// Process a ready reliable reply before late overlay changes.
			select {
			case m = <-reply:
				break loop
			default:
			}
			if p := c.preview.take(); p != nil {
				return VisualUpdate{Mode: VisualPreview, Raster: RasterUpdate{Sequence: c.visualSeq, Size: c.preview.geometry.size}, Preview: p}, nil
			}
			select {
			case m = <-reply:
				break loop
			case <-c.preview.changed:
			case <-ctx.Done():
				c.finish(ctx.Err())
				return VisualUpdate{}, ctx.Err()
			case <-c.done:
				return VisualUpdate{}, c.Err()
			}
		}
		p, err = c.consumePicture(m)
	}
	if err != nil {
		return VisualUpdate{}, err
	}
	var gen uint64
	if c.preview != nil {
		gen = binary.BigEndian.Uint64(p[8:])
		p = p[previewReliableHeader:]
	}
	v, err := c.applyVisual(p)
	if err != nil {
		c.finish(err)
		return VisualUpdate{}, err
	}
	c.visualSeq, c.visualMode = v.Sequence(), v.Mode
	if c.preview != nil {
		v.Preview = c.preview.confirm(previewGeometry{gen, v.Size()}, v.Sequence())
	}
	if v.Mode == VisualVideo || v.Mode == VisualRegion {
		c.visualClock.accept(v.Video)
	} else {
		c.visualClock = videoClock{}
	}
	if v.Mode != VisualRegion {
		c.visualRegion = image.Rectangle{}
	}
	return v, nil
}

func (c *Client) applyVisual(p []byte) (VisualUpdate, error) {
	if len(p) < 5 || p[1] != 0 || p[2] != 0 || p[3] != 0 {
		return VisualUpdate{}, ErrProtocol
	}
	mode := VisualMode(p[0])
	p = p[4:]
	switch mode {
	case VisualLossless:
		if len(p) < minFramePayload {
			return VisualUpdate{}, ErrProtocol
		}
		hdr, _, ok := readExactFrameHeader(p[:len(p)-frameChecksumSize])
		if !ok {
			return VisualUpdate{}, ErrProtocol
		}
		seq := hdr.sequence
		full := hdr.flags&frameFullFlag != 0
		if hdr.flags&frameRegionRepairFlag != 0 {
			if c.visualMode != VisualRegion || !c.n.features.Has(FeatureRegionVisual) {
				return VisualUpdate{}, ErrProtocol
			}
			f, e := c.decoder.apply(p, c.visualRegion)
			if e != nil {
				return VisualUpdate{}, e
			}
			return VisualUpdate{Mode: VisualLossless, Frame: f, Reset: true}, nil
		}
		lossy := c.visualMode == VisualH264 || c.visualMode == VisualRaster
		retained := lossy && c.n.features.Has(FeatureRetainedExact) && c.decoder.last.Buffer != nil
		if seq == 0 || seq < c.visualSeq || seq == c.visualSeq && !lossy && c.visualMode != VisualRegion || c.visualMode != VisualLossless && !full && !retained {
			return VisualUpdate{}, ErrFrameBaseline
		}
		if c.visualMode != VisualLossless && !retained {
			c.decoder.last = frame.Frame{}
		}
		f, err := c.decoder.Apply(p)
		if err != nil {
			return VisualUpdate{}, err
		}
		return VisualUpdate{Mode: mode, Frame: f, Reset: full || c.visualMode != VisualLossless}, nil
	case VisualRegion:
		return c.applyRegion(p)
	case VisualRaster:
		if !c.n.features.Has(FeatureVisualRaster) || c.visualMode != VisualLossless && c.visualMode != VisualRaster {
			return VisualUpdate{}, ErrProtocol
		}
		raster, err := parseRasterUpdate(p, c.n.pixels, c.n.limit-visualHeader)
		if err != nil {
			return VisualUpdate{}, err
		}
		if raster.Sequence <= c.visualSeq || raster.Size != c.decoder.last.Buffer.Bounds().Size() {
			return VisualUpdate{}, ErrProtocol
		}
		return VisualUpdate{Mode: mode, Raster: raster}, nil
	case VisualH264:
		if c.n.features.Has(FeatureVisualRaster) && negotiatedCodec(c.n.features) == "" {
			return VisualUpdate{}, ErrProtocol
		}
		prior := uint64(0)
		if c.visualMode == VisualH264 {
			prior = c.visualSeq
		}
		v, err := parseNegotiatedVideoPacket(p, c.n.pixels, prior, negotiatedCodec(c.n.features))
		if err != nil {
			return VisualUpdate{}, err
		}
		if v.Sequence <= c.visualSeq || c.visualMode != VisualH264 && !v.Reset || !c.visualClock.valid(v) {
			return VisualUpdate{}, ErrProtocol
		}
		if v.Reset && negotiatedCodec(c.n.features) == "" {
			if err = h264.ValidateStart(v.AnnexB); err != nil {
				return VisualUpdate{}, err
			}
		}
		if !c.n.features.Has(FeatureRetainedExact) || c.visualMode == VisualRegion {
			c.decoder.last = frame.Frame{}
		}
		return VisualUpdate{Mode: mode, Video: v, Reset: v.Reset}, nil
	default:
		return VisualUpdate{}, ErrProtocol
	}
}

type hybridState struct {
	preview           *previewBacklog
	planner           lossless.DeltaPlanner
	mode              VisualMode
	codec             media.Codec
	generic           genericEncoder
	legacyRate        legacyRateBinding
	seq               uint64
	previous          frame.PixelFrame // latest exact capture for policy decisions
	exactBase         frame.PixelFrame // last full exact image acknowledged by client, never video pixels
	dense             int
	jpegFrames        int       // consecutive large exact candidates or small JPEG changes
	latencyJPEG       bool      // entered JPEG due to explicit congestion budget, rather than normal threshold
	jpegProbeAfter    time.Time // bounded retry delay after a poor latency-driven candidate
	lastVideo         time.Time // latest video, ROI or JPEG publication
	retryAfter        time.Time
	cpu               h264.Encoder
	native            h264.SurfaceEncoder
	videoSize         image.Point
	region, candidate image.Rectangle
	regionFrames      int
	nativeEvidence    frame.D3D11CaptureEvidence
	nativeTime        time.Time
	nativeSkipped     bool // previous is the last exact CPU sample, not last video
}

func (h *hybridState) closeVideo() {
	h.generic.close()
	h.legacyRate.closed()
	if h.cpu != nil {
		_ = h.cpu.Close()
		h.cpu = nil
	}
	if h.native != nil {
		_ = h.native.Close()
		h.native = nil
	}
	h.videoSize = image.Point{}
	h.nativeEvidence = frame.D3D11CaptureEvidence{}
	h.nativeTime = time.Time{}
}
func (h *hybridState) close() { h.closeVideo() }

const visualHeader = 4

func wrapVisual(mode VisualMode, b []byte, limit int) ([]byte, error) {
	if len(b) == 0 || len(b) > limit-visualHeader {
		return nil, ErrProtocol
	}
	p := make([]byte, visualHeader+len(b))
	p[0] = byte(mode)
	copy(p[visualHeader:], b)
	return p, nil
}
func visualRectArea(rects []image.Rectangle) int64 {
	var area int64
	for _, r := range rects {
		area += int64(r.Dx()) * int64(r.Dy())
	}
	return area
}

// prepareHybridVideo encodes only an exact same-acquisition native surface.
// desktop.ReadVisual has already selected a coherent paired acquisition
// (or verified legacy freshness channel and capture timestamp). Never
// resample a newer texture to represent a different exact frame.
func (s *Server) prepareHybridVideo(ctx context.Context, h *hybridState, f frame.PixelFrame, paired frame.SurfaceFrame, limit int) ([]byte, error) {
	var size image.Point
	if f.Buffer != nil {
		size = f.Buffer.Bounds().Size()
	} else {
		// The native-only continuation path intentionally has no CPU pixels.
		if paired.Surface == nil || (s.Config.VideoEncoder == nil && h.codec == "") {
			return nil, frame.ErrSurfaceUnavailable
		}
		desc, e := paired.Surface.Desc()
		if e != nil {
			return nil, e
		}
		size = desc.Size
	}
	if h.codec != "" {
		reset := h.mode != VisualH264 || h.videoSize != size || h.generic.enc == nil
		if reset {
			h.closeVideo()
			h.videoSize = size
		}
		var pixels *frame.Buffer
		var surface *frame.Surface
		if s.Config.VideoNative {
			if paired.Surface == nil || paired.Sequence != f.Sequence || f.Time.IsZero() || !paired.Time.Equal(f.Time) {
				return nil, frame.ErrSurfaceUnavailable
			}
			desc, e := paired.Surface.Desc()
			if e != nil || desc.Size != size {
				return nil, frame.ErrSurfaceUnavailable
			}
			surface = paired.Surface
		} else {
			if f.Buffer == nil {
				return nil, ErrUnsupported
			}
			pixels = f.Materialize().Buffer
		}
		p, e := h.generic.encode(ctx, s.Config, h.codec, size, f.Sequence, f.Time, pixels, surface, image.Rectangle{}, reset, limit-visualHeader, visualHeader)
		if e != nil {
			return nil, e
		}
		p[0] = byte(VisualVideo)
		return p, nil
	}
	reset := h.mode != VisualH264 || h.videoSize != size || h.cpu == nil && h.native == nil
	if reset {
		h.closeVideo()
		h.videoSize = size
	}
	var data []byte
	var err error
	if s.Config.VideoEncoder != nil {
		v := paired
		if v.Surface == nil || f.Time.IsZero() || v.Sequence != f.Sequence || !v.Time.Equal(f.Time) {
			return nil, frame.ErrSurfaceUnavailable
		}
		desc, er := v.Surface.Desc()
		if er != nil || desc.Size != size || !v.Time.Equal(f.Time) {
			return nil, frame.ErrSurfaceUnavailable
		}
		if h.native == nil {
			h.native, err = s.Config.VideoEncoder(ctx, size)
			if err != nil || h.native == nil {
				return nil, errors.Join(err, frame.ErrSurfaceUnavailable)
			}
		}
		data, err = h.legacyRate.encode(ctx, h.generic.rate, s.Config.VideoBitrate, h.native, func() ([]byte, error) { return h.native.EncodeSurface(ctx, v, reset) })
	} else {
		if s.Config.CPUVideoEncoder == nil || f.Buffer == nil {
			return nil, ErrUnsupported
		}
		if h.cpu == nil {
			h.cpu, err = s.Config.CPUVideoEncoder(ctx, size)
			if err != nil || h.cpu == nil {
				return nil, errors.Join(err, frame.ErrSurfaceUnavailable)
			}
		}
		data, err = h.legacyRate.encode(ctx, h.generic.rate, s.Config.VideoBitrate, h.cpu, func() ([]byte, error) { return h.cpu.Encode(ctx, f.Materialize(), reset) })
	}
	if err != nil {
		return nil, err
	}
	if len(data) == 0 || len(data) > min(limit-visualHeader-20, MaxVideoBytes) {
		return nil, ErrProtocol
	}
	if reset {
		if err = h264.ValidateStart(data); err != nil {
			return nil, err
		}
	}
	out := make([]byte, visualHeader+20+len(data))
	out[0] = byte(VisualH264)
	b := out[visualHeader:]
	binary.BigEndian.PutUint32(b, uint32(size.X))
	binary.BigEndian.PutUint32(b[4:], uint32(size.Y))
	binary.BigEndian.PutUint64(b[8:], f.Sequence)
	if reset {
		b[16] = 1
	}
	copy(b[20:], data)
	return out, nil
}
func waitVisual(ctx context.Context, ch <-chan struct{}, delay time.Duration) error {
	return waitVisualChange(ctx, ch, nil, delay)
}

func waitVisualChange(ctx context.Context, ch, preview <-chan struct{}, delay time.Duration) error {
	if delay <= 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ch:
			return nil
		}
	}
	t := time.NewTimer(delay)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-ch:
		return nil
	case <-t.C:
		return nil
	case <-preview:
		return nil
	}
}

// readCaptureEvidence accesses immutable handle metadata only. No pixel mapping.
func readCaptureEvidence(ctx context.Context, surface *frame.Surface) frame.D3D11CaptureEvidence {
	var evidence frame.D3D11CaptureEvidence
	_ = surface.Use(ctx, func(desc frame.SurfaceDesc, handle any) error {
		if desc.Kind == frame.SurfaceD3D11Texture && desc.Format == frame.SurfaceBGRA {
			if texture, ok := handle.(frame.D3D11TextureHandle); ok && texture.Subresource == 0 {
				evidence = texture.Capture
			}
		}
		return nil
	})
	return evidence
}

// tryNativeContinuation is opt-in and deliberately cannot enter video mode.
// It accepts only adjacent raw DXGI acquisitions from the same capture session,
// while a negotiated full-screen native encoder is already active. Everything
// else asks the ordinary exact capture/repair path to restore the baseline.
func (s *Server) tryNativeContinuation(ctx context.Context, h *hybridState, p AdaptiveVideoPolicy, n negotiation) (body []byte, retry, exact bool, err error) {
	source, ok := s.Source.(desktop.SnapshotSource)
	if !ok || !source.SnapshotModesCoherent() || (h.native == nil && h.generic.enc == nil) || h.videoSize.X <= 0 || h.videoSize.Y <= 0 {
		return nil, false, true, nil
	}
	snap, ch, e := desktop.ReadSnapshot(ctx, s.Source, frame.SnapshotNative)
	if e != nil {
		if ctx.Err() != nil {
			return nil, false, false, ctx.Err()
		}
		return nil, false, true, nil
	}
	defer snap.Close()
	if ctx.Err() != nil {
		return nil, false, false, ctx.Err()
	}
	if (h.preview != nil && snap.Generation != h.previous.Generation) || snap.Surface == nil || snap.Time.IsZero() || snap.Pixels != nil || snap.Size != h.videoSize || snap.Sequence < h.seq {
		return nil, false, true, nil
	}
	desc, de := snap.Surface.Desc()
	if de != nil || desc.Size != snap.Size || desc.Kind != frame.SurfaceD3D11Texture || desc.Format != frame.SurfaceBGRA {
		return nil, false, true, nil
	}
	evidence := readCaptureEvidence(ctx, snap.Surface)
	prior := h.nativeEvidence
	sameCapture := evidence.CaptureID != 0 && evidence.CaptureID == prior.CaptureID
	if snap.Sequence == h.seq {
		if !sameCapture || evidence.Sequence != prior.Sequence || !snap.Time.Equal(h.nativeTime) {
			return nil, false, true, nil
		}
		delay := time.Until(h.lastVideo.Add(p.IdleRepair))
		if delay <= 0 {
			return nil, false, true, nil
		}
		// Waiting for another acquisition must not pin a texture slot.
		snap.Close()
		if e = waitVisual(ctx, ch, delay); e != nil {
			return nil, false, false, e
		}
		return nil, true, false, nil
	}
	total := uint64(snap.Size.X) * uint64(snap.Size.Y)
	if !sameCapture || h.nativeTime.IsZero() || !snap.Time.After(h.nativeTime) || prior.Sequence == 0 || evidence.Sequence <= prior.Sequence || evidence.Sequence-prior.Sequence != 1 || snap.Sequence-h.seq != 1 || !evidence.DirtyOnly || evidence.DirtyPixels == 0 || evidence.DirtyPixels > total || total > uint64(n.pixels) || total == 0 {
		return nil, false, true, nil
	}
	fraction := float64(evidence.DirtyPixels) / float64(total)
	if fraction < p.ExitFraction || time.Now().Before(h.retryAfter) {
		return nil, false, true, nil
	}
	candidate := NativeVideoCandidate{Frame: snap.BorrowSurfaceFrame(), Size: snap.Size, DirtyFraction: fraction}
	confirmed, e := p.NativeClassifier(ctx, candidate)
	if ctx.Err() != nil {
		return nil, false, false, ctx.Err()
	}
	if e != nil || !confirmed {
		return nil, false, true, nil
	}
	if !source.SnapshotModesCoherent() {
		return nil, false, true, nil
	}
	// No CPU PixelReader, Materialize, paired acquisition or pixel comparison.
	data, e := s.prepareHybridVideo(ctx, h, snap.PixelFrame(), candidate.Frame, n.limit)
	if ctx.Err() != nil {
		return nil, false, false, ctx.Err()
	}
	if e != nil {
		h.closeVideo()
		h.retryAfter = time.Now().Add(2 * time.Second)
		return nil, false, true, nil
	}
	h.seq, h.lastVideo = snap.Sequence, time.Now()
	h.nativeEvidence = evidence
	h.nativeTime = snap.Time
	h.nativeSkipped = true
	return data, false, false, nil
}

func (s *Server) nextVisual(ctx context.Context, h *hybridState, encoder *FrameEncoder, n negotiation) ([]byte, error) {
	if !n.features.Has(FeatureHybridVisual) || s.Config.Hybrid == nil {
		return nil, ErrUnsupported
	}
	h.codec = negotiatedCodec(n.features)
	jpegNegotiated := n.features.Has(FeatureVisualRaster)
	legacyVideo := !jpegNegotiated && h.codec == "" && (s.Config.VideoEncoder != nil || s.Config.CPUVideoEncoder != nil)
	videoAvailable := h.codec != "" || legacyVideo
	nativeVideo := h.codec != "" && s.Config.VideoNative || legacyVideo && s.Config.VideoEncoder != nil
	// Trial exact encodes and lossy pictures do not advance the retained
	// anchor. Only a committed exact reply updates the shared encoder.
	enc := *encoder
	enc.MaxPayload = n.limit - visualHeader
	p := s.Config.Hybrid.normalized()
	var paired frame.SurfaceFrame
	defer func() { paired.Close() }()
	for {
		paired.Close()
		paired = frame.SurfaceFrame{}
		forceExact := h.nativeSkipped
		if h.preview.congestion() == nil && p.NativeClassifier != nil && p.Region == nil && h.mode == VisualH264 && nativeVideo {
			body, retry, exact, e := s.tryNativeContinuation(ctx, h, p, n)
			if e != nil {
				return nil, e
			}
			if body != nil {
				return body, nil
			}
			if retry {
				continue
			}
			forceExact = forceExact || exact
		}
		var f frame.PixelFrame
		var ch <-chan struct{}
		var err error
		if nativeVideo && (!jpegNegotiated || !time.Now().Before(h.retryAfter)) {
			var snapshot frame.Snapshot
			snapshot, ch, err = desktop.ReadSnapshot(ctx, s.Source, frame.SnapshotPaired)
			if err == nil {
				f = snapshot.PixelFrame()
				paired = snapshot.TakeSurfaceFrame()
			} else if h.codec != "" && ctx.Err() == nil {
				// Read CPU pixels if the native acquisition disappears mid-session.
				f, ch, err = h.preview.readPixels(ctx, s.Source)
				forceExact = forceExact || h.mode != VisualRaster
			}
			// paired owns the transferred lease; every path releases it.

		} else {
			f, ch, err = h.preview.readPixels(ctx, s.Source)
		}
		if err != nil {
			return nil, err
		}
		if f.Buffer == nil || f.Sequence == 0 || f.Sequence < h.seq {
			return nil, ErrFrameStale
		}
		if err = f.Buffer.Validate(n.pixels); err != nil {
			return nil, err
		}
		bounds := f.Buffer.Bounds()
		if bounds.Min != (image.Point{}) || bounds.Empty() || bounds.Dx() > 65535 || bounds.Dy() > 65535 {
			return nil, ErrProtocol
		}
		now := time.Now()
		sameGeometry := h.previous.Buffer != nil && h.previous.Generation == f.Generation && h.previous.Buffer.Bounds() == bounds
		idleExact := false
		if !sameGeometry {
			h.planner.Reset()
		} else if progress := h.preview.congestion(); progress != nil && !f.Time.IsZero() {
			idleIn := f.Time.Add(previewIdleRelease).Sub(now)
			if idleIn > 0 {
				paired.Close()
				paired = frame.SurfaceFrame{}
				if err := waitPreviewCongestion(ctx, ch, progress, idleIn); err != nil {
					return nil, err
				}
				continue
			}
			// Release a sharp picture without discarding the valid delta base.
			idleExact = true
		}
		idleRepair := p.IdleRepair
		if h.mode == VisualRaster {
			idleRepair = 250 * time.Millisecond
		}
		lossy := h.mode == VisualH264 || h.mode == VisualRegion || h.mode == VisualRaster
		repairAfter := h.lastVideo.Add(idleRepair)
		repair := lossy && f.Sequence == h.seq && sameGeometry && (forceExact || idleExact || !now.Before(repairAfter))
		if f.Sequence == h.seq && !sameGeometry {
			return nil, ErrFrameBaseline
		}
		var dirty []image.Rectangle
		var copies []frame.CopyRegion
		var repairs []image.Rectangle
		var planned bool
		if sameGeometry && f.Sequence != h.seq && !forceExact {
			hints, known := f.DamageSince(h.previous.Sequence)
			if !known {
				hints = nil
			}
			delta := h.planner.Plan(h.previous.Buffer, f.Buffer, hints, maxFrameRects, enc.EnableCopy, enc.EnableSparse)
			dirty, copies, repairs, planned = delta.Damage, delta.Copies, delta.Repairs, delta.Prepared
			if dirty == nil {
				dirty = []image.Rectangle{bounds}
			}
			f.DamageBase, f.Damage = h.previous.Sequence, dirty
		}
		var jpegChanges int
		var previewChanged <-chan struct{}
		if h.mode == VisualRaster && sameGeometry && !forceExact {
			jpegChanges = jpegChangedPixels(h.previous.Buffer, f.Buffer, dirty)
			if jpegChanges == 0 {
				var newer bool
				newer, previewChanged = h.preview.hasNewerPreview(h.seq)
				if !newer {
					// Identical pixels don't advance a JPEG unless they must clear a sent preview.
					f = h.previous
					repair = idleExact || !now.Before(repairAfter)
				}
			}
		}
		if f.Sequence == h.seq && !repair {
			paired.Close()
			paired = frame.SurfaceFrame{}
			if lossy {
				if err = waitVisualChange(ctx, ch, previewChanged, max(time.Nanosecond, time.Until(repairAfter))); err != nil {
					return nil, err
				}
			} else {
				if err = waitVisual(ctx, ch, 0); err != nil {
					return nil, err
				}
			}
			continue
		}
		area := visualRectArea(dirty)
		fraction := float64(area) / float64(max(1, int64(bounds.Dx())*int64(bounds.Dy())))
		if !forceExact && !planned && sameGeometry && !repair && enc.EnableCopy && area >= 8192 && fraction >= p.ExitFraction {
			copies, repairs = frame.PlanVerticalCopies(h.previous.Buffer, f.Buffer, dirty, maxFrameRects)
			planned = true
		}

		var copyArea int64
		for _, m := range copies {
			copyArea += int64(m.Destination.Dx()) * int64(m.Destination.Dy())
		}
		scroll := copyArea >= area/2 && copyArea > 0
		var exactTrial []byte
		restoreForROI := false
		if n.features.Has(FeatureRegionVisual) && p.Region != nil && sameGeometry && !forceExact && !idleExact && !repair && !scroll && !now.Before(h.retryAfter) {
			rp := p.Region.normalized()
			var roi image.Rectangle
			switch h.mode {
			case VisualLossless, VisualRaster:
				candidate := roiCandidate(dirty, bounds, rp)
				if h.observeRegion(candidate, rp) {
					roi = candidate
				}
			case VisualRegion:
				if float64(dirtyInRegion(dirty, h.region)) >= rp.ExitFraction*float64(int64(h.region.Dx())*int64(h.region.Dy())) {
					roi = h.region
				}
			}
			restoreForROI = h.mode == VisualRaster && !roi.Empty()
			if !roi.Empty() && !restoreForROI {
				// Probe the exact alternative only on entering a video ROI.
				// The active codec does not pay a redundant full comparison.
				if h.mode == VisualLossless && rp.MinSavings >= 0 {
					if planned {
						exactTrial, _ = enc.encodePrepared(f, h.previous, copies, repairs)
					} else {
						exactTrial, _ = enc.EncodeAgainst(f, h.previous)
					}
				}
				body, e := s.prepareRegion(ctx, h, enc, f, paired, dirty, roi, n.limit)
				if e == nil && (len(exactTrial) == 0 || float64(len(body)) <= (1-rp.MinSavings)*float64(len(exactTrial)+visualHeader)) {
					h.setRegion(f, roi)
					h.jpegFrames = 0
					h.exactBase = frame.PixelFrame{}
					return body, nil
				}
				h.closeVideo()
				h.resetRegionCandidate()
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				// A poor compression candidate or driver failure does not
				// repeatedly pay two encoding passes on subsequent frames.
				h.retryAfter = time.Now().Add(2 * time.Second)
			}
		} else {
			h.resetRegionCandidate()
		}
		active := h.mode == VisualH264
		backingOff := now.Before(h.retryAfter)
		wantVideo := false
		switch {
		case !videoAvailable || restoreForROI || forceExact || idleExact || !sameGeometry || repair || scroll || area == 0 || h.mode == VisualRegion || backingOff && h.mode != VisualRaster:
			h.dense = 0
		case active && fraction >= p.ExitFraction:
			wantVideo = true
		case fraction >= p.EnterFraction:
			h.dense = min(h.dense+1, p.EnterFrames)
			wantVideo = h.dense == p.EnterFrames
		default:
			h.dense = 0
		}
		if wantVideo && !backingOff {
			body, e := s.prepareHybridVideo(ctx, h, f, paired, n.limit)
			if e == nil {
				h.mode, h.seq, h.previous, h.lastVideo = VisualH264, f.Sequence, f, time.Now()
				h.jpegFrames = 0
				h.nativeSkipped = false
				h.nativeEvidence = frame.D3D11CaptureEvidence{}
				if p.NativeClassifier != nil && p.Region == nil && paired.Surface != nil {
					h.nativeEvidence = readCaptureEvidence(ctx, paired.Surface)
					h.nativeTime = f.Time
				}
				return body, nil
			}
			h.closeVideo()
			h.dense = 0
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// Back off after the driver or capture error; keep sending visuals.
			h.retryAfter = time.Now().Add(2 * time.Second)
		}
		h.closeVideo()
		if active || h.mode == VisualRegion || !sameGeometry {
			h.resetRegionCandidate()
			h.dense = 0
		}
		budgetRecovered := h.latencyJPEG && h.generic.rate.jpegEntryBudget() == normalJPEGEntryBytes
		if h.mode == VisualRaster && sameGeometry && !repair && !forceExact && !idleExact && !restoreForROI && !budgetRecovered {
			if jpegChanges < jpegExitPixels {
				h.jpegFrames++
			} else {
				h.jpegFrames = 0
			}
			if h.jpegFrames < 3 {
				if out, e := prepareRasterQuality(f, h.previous.Buffer, dirty, n.limit, h.generic.rate.jpegQuality(s.Config.JPEGQuality)); e == nil && len(out) != 0 {
					h.seq, h.previous, h.lastVideo = f.Sequence, f, time.Now()
					return out, nil
				}
			}
		}
		var payload []byte
		if h.mode == VisualRegion && sameGeometry {
			outside, ok := outsideRegion(dirty, h.region, maxFrameRects-1)
			if ok {
				f.DamageBase, f.Damage = h.seq, append(outside, h.region)
				f.DamageTrail = nil
				payload, err = enc.encodeRegionRepair(f, h.seq)
			} else {
				payload, err = s.Config.ExactCache.encode(ctx, nil, enc, f)
			}
		} else if sameGeometry && (h.mode == VisualH264 || h.mode == VisualRaster) && n.features.Has(FeatureRetainedExact) && h.exactBase.Buffer != nil && h.exactBase.Buffer.Bounds() == bounds && h.exactBase.Sequence < f.Sequence {
			// Both peers retained the exact desktop substrate from before
			// the lossy run. Refine against that known sequence, not the
			// last source sample or the lossy displayed pixels.
			hints, known := f.DamageSince(h.exactBase.Sequence)
			if !known {
				hints = nil
			}
			delta := lossless.PlanDelta(h.exactBase.Buffer, f.Buffer, hints, maxFrameRects, enc.EnableCopy, enc.EnableSparse)
			f.DamageBase, f.Damage = h.exactBase.Sequence, delta.Damage
			f.DamageTrail = nil
			if delta.Prepared {
				payload, err = enc.encodePrepared(f, h.exactBase, delta.Copies, delta.Repairs)
			} else {
				payload, err = enc.EncodeAgainst(f, h.exactBase)
			}
		} else if len(exactTrial) > 0 {
			payload = exactTrial
		} else if h.mode == VisualLossless && sameGeometry && h.seq != 0 {
			// If the policy already computed the verified move, reuse it;
			// don't scan the same 4K damage a second time.
			if planned {
				payload, err = enc.encodePrepared(f, h.previous, copies, repairs)
			} else {
				payload, err = enc.EncodeAgainst(f, h.previous)
			}
		} else {
			payload, err = s.Config.ExactCache.encode(ctx, nil, enc, f)
		}
		if err != nil {
			return nil, fmt.Errorf("session: exact visual repair: %w", err)
		}
		jpegAllowed := n.features.Has(FeatureVisualRaster) && (!videoAvailable || now.Before(h.retryAfter))
		if jpegAllowed && h.mode != VisualRaster && sameGeometry && !repair && !forceExact && !idleExact {
			budget := h.generic.rate.jpegEntryBudget()
			normalEntry := h.observeJPEGEntry(len(payload))
			// Two completed, substantive writes already established pressure.
			// Avoid waiting for three more late frames; probe the next expensive
			// update. Cheap scroll/copy updates stay exact; a verified move
			// with a disproportionately costly repair may still be probed.
			latencyEntry := budget < normalJPEGEntryBytes && len(payload) > budget && (!scroll || len(payload) > 4*budget) && !now.Before(h.jpegProbeAfter)
			if normalEntry || latencyEntry {
				if out, e := prepareRasterQuality(f, h.previous.Buffer, dirty, n.limit, h.generic.rate.jpegQuality(s.Config.JPEGQuality)); e == nil && len(out) != 0 && (normalEntry || len(out)*8 <= (len(payload)+visualHeader)*7) {
					h.latencyJPEG = !normalEntry
					h.jpegFrames = 0
					h.mode, h.seq, h.previous, h.lastVideo = VisualRaster, f.Sequence, f, time.Now()
					return out, nil
				}
				if latencyEntry {
					// Don't encode a second time on every frame when the source
					// is already efficiently represented by the exact codec.
					h.jpegProbeAfter = now.Add(250 * time.Millisecond)
				}
			}
		} else {
			h.jpegFrames = 0
		}
		out, err := wrapVisual(VisualLossless, payload, n.limit)
		if err != nil {
			return nil, err
		}
		if n.features.Has(FeatureFrameAnchor) {
			encoder.commitAnchor(f, payload)
		}
		h.mode, h.seq, h.previous = VisualLossless, f.Sequence, f
		h.latencyJPEG = false
		h.nativeSkipped = false
		if n.features.Has(FeatureRetainedExact) {
			h.exactBase = f
		}
		h.region = image.Rectangle{}
		return out, nil
	}
}

// observeJPEGEntry requires three consecutive exact pictures above the normal threshold.
func (h *hybridState) observeJPEGEntry(exactBytes int) bool {
	if exactBytes <= normalJPEGEntryBytes {
		h.jpegFrames = 0
		return false
	}
	h.jpegFrames++
	if h.jpegFrames != 3 {
		return false
	}
	h.jpegFrames = 0
	return true
}
