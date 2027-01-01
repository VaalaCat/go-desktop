package session

import (
	"context"
	"encoding/binary"
	"errors"
	"image"
	"time"

	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/visual"
)

// RegionVideoPolicy opts into one persistent, even-aligned moving video
// rectangle per visual credit. The remainder of the desktop is exact BGRA.
// CPU encoders explicitly crop just this region. Native GPU region cropping
// is deliberately not assumed from a full-surface-only encoder contract.
type RegionVideoPolicy struct {
	MinPixels    int
	MaxFraction  float64
	EnterFrames  int
	ExitFraction float64
	// MinSavings is required wire reduction versus exact delta when entering ROI.
	// Zero means 10%; a negative value explicitly disables the entry cost check.
	MinSavings float64
}

func (p RegionVideoPolicy) normalized() RegionVideoPolicy {
	if p.MinPixels <= 0 {
		p.MinPixels = 32 * 1024
	}
	if !(p.MaxFraction > 0 && p.MaxFraction < 1) {
		p.MaxFraction = .5
	}
	if p.EnterFrames <= 0 {
		p.EnterFrames = 3
	}
	p.EnterFrames = min(p.EnterFrames, 60)
	if !(p.ExitFraction > 0 && p.ExitFraction <= 1) {
		p.ExitFraction = .12
	}
	if p.MinSavings == 0 || p.MinSavings > 0.9 || p.MinSavings != p.MinSavings {
		p.MinSavings = .10
	}
	return p
}

// roiCandidate clusters adjacent refined dirty rectangles, selecting the
// largest dense, bounded cluster. Small unrelated text/markers do not inflate
// the video's bounding box. Alignment reduces churn; it is not a semantic
// video detector. All remaining dirty pixels are exact outside the rectangle.
func roiCandidate(dirty []image.Rectangle, bounds image.Rectangle, p RegionVideoPolicy) image.Rectangle {
	if len(dirty) == 0 || len(dirty) > maxFrameRects {
		return image.Rectangle{}
	}
	type cluster struct {
		rect image.Rectangle
		area int64
	}
	cs := make([]cluster, 0, len(dirty))
	for _, r := range dirty {
		if r.Empty() || !r.In(bounds) {
			return image.Rectangle{}
		}
		c := cluster{r, int64(r.Dx()) * int64(r.Dy())}
		for i := 0; i < len(cs); {
			if c.rect.Inset(-8).Overlaps(cs[i].rect) {
				c.rect = c.rect.Union(cs[i].rect)
				c.area += cs[i].area
				cs[i] = cs[len(cs)-1]
				cs = cs[:len(cs)-1]
				i = 0
			} else {
				i++
			}
		}
		cs = append(cs, c)
	}
	var best image.Rectangle
	var bestArea int64
	for _, c := range cs {
		// Snap outward to 32-pixel grid then clamp to even display bounds.
		r := image.Rect(c.rect.Min.X/32*32, c.rect.Min.Y/32*32,
			min((c.rect.Max.X+31)/32*32, bounds.Max.X&^1),
			min((c.rect.Max.Y+31)/32*32, bounds.Max.Y&^1))
		if !c.rect.In(r) {
			continue
		}
		a := int64(r.Dx()) * int64(r.Dy())
		if a < int64(p.MinPixels) || float64(a) > p.MaxFraction*float64(int64(bounds.Dx())*int64(bounds.Dy())) || c.area*2 < a {
			continue
		}
		if c.area > bestArea || c.area == bestArea && (r.Min.Y < best.Min.Y || r.Min.Y == best.Min.Y && r.Min.X < best.Min.X) {
			best, bestArea = r, c.area
		}
	}
	return best
}

// videoContentEligible identifies continuous content for fast video entry.
// Uniform bars/backdrops may accompany continuous content.
// Use the same classifier as raster/RDP/VNC; solid is byte-proven.
func videoContentEligible(src frame.PixelReader, r image.Rectangle) bool {
	continuous := false
	for _, p := range visual.Partition(src, r, 128) {
		if p.Content == visual.Continuous {
			continuous = true
		} else if _, solid := frame.SolidBGRA(src, p.Rect); !solid {
			return false
		}
	}
	return continuous
}

// A dense bounding box alone can include text because scrolling and typing
// also produce damage. Narrow the candidate to continuous image structure;
// preserve unrelated structured tiles during fast entry.
func contentROICandidate(src frame.PixelReader, dirty []image.Rectangle, bounds image.Rectangle, p RegionVideoPolicy) image.Rectangle {
	candidate := roiCandidate(dirty, bounds, p)
	if candidate.Empty() {
		return candidate
	}
	if videoContentEligible(src, candidate) {
		return candidate
	}
	var best image.Rectangle
	var bestArea int64
	for _, part := range visual.Partition(src, candidate, 128) {
		r := part.Rect
		if part.Content != visual.Continuous || r.Dx()%2 != 0 || r.Dy()%2 != 0 || r.Dx()*r.Dy() < p.MinPixels {
			continue
		}
		coverage := dirtyInRegion(dirty, r)
		if coverage*2 < int64(r.Dx())*int64(r.Dy()) {
			continue
		}
		if coverage > bestArea {
			best, bestArea = r, coverage
		}
	}
	return best
}

func dirtyInRegion(dirty []image.Rectangle, r image.Rectangle) int64 {
	var n int64
	for _, d := range dirty {
		q := d.Intersect(r)
		n += int64(q.Dx()) * int64(q.Dy())
	}
	return n
}

// outsideRegion is a disjoint partition of each disjoint dirty rectangle.
// No copy command may reference the concealed old ROI. The receiver baseline
// is its original exact ROI plus the current exact outside pixels; it is never
// replaced by decoded lossy pixels. This avoids materializing a masked desktop.
func outsideRegion(dirty []image.Rectangle, roi image.Rectangle, limit int) ([]image.Rectangle, bool) {
	out := make([]image.Rectangle, 0, min(len(dirty)*2, limit))
	for _, r := range dirty {
		q := r.Intersect(roi)
		if q.Empty() {
			out = append(out, r)
		} else {
			for _, v := range []image.Rectangle{
				image.Rect(r.Min.X, r.Min.Y, r.Max.X, q.Min.Y),
				image.Rect(r.Min.X, q.Max.Y, r.Max.X, r.Max.Y),
				image.Rect(r.Min.X, q.Min.Y, q.Min.X, q.Max.Y),
				image.Rect(q.Max.X, q.Min.Y, r.Max.X, q.Max.Y),
			} {
				if !v.Empty() {
					out = append(out, v)
				}
			}
		}
		if len(out) > limit {
			return nil, false
		}
	}
	return out, true
}

const regionHeader = 12 // roi x/y/w/h uint16, background length uint32
func (s *Server) prepareRegion(ctx context.Context, h *hybridState, enc FrameEncoder, f frame.PixelFrame, paired frame.SurfaceFrame, dirty []image.Rectangle, roi image.Rectangle, limit int) ([]byte, error) {
	if (h.codec == "" && s.Config.CPUVideoEncoder == nil && s.Config.NativeRegionEncoder == nil) || h.mode != VisualLossless && h.mode != VisualRegion {
		return nil, ErrUnsupported
	}
	outside, ok := outsideRegion(dirty, roi, maxFrameRects)
	if !ok {
		return nil, ErrFramePayload
	}
	native := h.codec == "" && s.Config.NativeRegionEncoder != nil || h.codec != "" && s.Config.VideoNative
	reset := h.mode != VisualRegion || h.region != roi || (h.codec == "" && h.cpu == nil && h.native == nil) || (h.codec != "" && h.generic.enc == nil)
	if h.mode == VisualRegion && h.region != roi {
		return nil, ErrProtocol
	}
	if e := h264.ValidateRegionGeometry(f.Buffer.Bounds().Size(), roi); e != nil {
		return nil, e
	}
	if reset {
		h.closeVideo()
		var e error
		if h.codec != "" {
			// generic encoder opens on first input
		} else if native {
			h.native, e = s.Config.NativeRegionEncoder(ctx, f.Buffer.Bounds().Size(), roi)
			if e != nil || h.native == nil {
				return nil, errors.Join(e, frame.ErrSurfaceUnavailable)
			}
		} else {
			h.cpu, e = s.Config.CPUVideoEncoder(ctx, roi.Size())
			if e != nil || h.cpu == nil {
				return nil, errors.Join(e, frame.ErrSurfaceUnavailable)
			}
		}
		h.videoSize = roi.Size()
	}
	var au []byte
	var packet []byte
	var e error
	if h.codec != "" {
		packet, e = s.encodeGenericHybrid(ctx, h, f, paired, roi.Size(), roi, reset, limit-visualHeader-regionHeader, 0)
	} else if native {
		// Native crop receives only the coherent full surface selected by
		// ReadVisual. Never resample a different acquisition or CPU upload.
		if paired.Surface == nil || f.Time.IsZero() || paired.Sequence != f.Sequence || !paired.Time.Equal(f.Time) {
			return nil, frame.ErrSurfaceUnavailable
		}
		desc, err := paired.Surface.Desc()
		if err != nil || desc.Size != f.Buffer.Bounds().Size() {
			return nil, frame.ErrSurfaceUnavailable
		}
		au, e = h.legacyRate.encode(ctx, h.generic.rate, s.Config.VideoBitrate, h.native, func() ([]byte, error) { return h.native.EncodeSurface(ctx, paired, reset) })
	} else {
		pixels, err := frame.New(roi.Dx(), roi.Dy(), 0)
		if err != nil {
			return nil, err
		}
		for y := 0; y < roi.Dy(); y++ {
			copy(pixels.Row(y, 0, roi.Dx()), f.Buffer.Row(roi.Min.Y+y, roi.Min.X, roi.Dx()))
		}
		au, e = h.legacyRate.encode(ctx, h.generic.rate, s.Config.VideoBitrate, h.cpu, func() ([]byte, error) {
			return h.cpu.Encode(ctx, frame.Frame{Buffer: pixels, Sequence: f.Sequence, Time: f.Time}, reset)
		})
	}
	if e != nil {
		return nil, e
	}
	if h.codec == "" && (len(au) == 0 || len(au) > MaxVideoBytes) {
		return nil, ErrProtocol
	}
	if reset && h.codec == "" {
		if e = h264.ValidateStart(au); e != nil {
			return nil, e
		}
	}
	// Full-repair is handled independently on exit. Disable copy here:
	// the client holds old exact ROI pixels, not the latest source ROI.
	enc.EnableCopy = false
	// This is a partial exact substrate with old ROI pixels. Do not
	// emit or retire the complete full-frame anchor on this path.
	enc.anchor = frame.PixelFrame{}
	enc.anchorSpans = nil
	packetLen := len(packet)
	if h.codec == "" {
		packetLen = 20 + len(au)
	}
	enc.MaxPayload = limit - visualHeader - regionHeader - packetLen
	if enc.MaxPayload < minFramePayload {
		return nil, ErrFramePayload
	}
	f.DamageBase, f.Damage = h.seq, outside
	f.DamageTrail = nil
	exact, e := enc.Encode(f, h.seq)
	if e != nil {
		return nil, e
	}
	if exact[1]&frameFullFlag != 0 {
		return nil, ErrFrameBaseline
	}
	body := make([]byte, visualHeader+regionHeader+len(exact)+packetLen)
	body[0] = byte(VisualRegion)
	p := body[visualHeader:]
	binary.BigEndian.PutUint16(p[0:], uint16(roi.Min.X))
	binary.BigEndian.PutUint16(p[2:], uint16(roi.Min.Y))
	binary.BigEndian.PutUint16(p[4:], uint16(roi.Dx()))
	binary.BigEndian.PutUint16(p[6:], uint16(roi.Dy()))
	binary.BigEndian.PutUint32(p[8:], uint32(len(exact)))
	copy(p[regionHeader:], exact)
	v := p[regionHeader+len(exact):]
	if h.codec != "" {
		copy(v, packet)
	} else {
		binary.BigEndian.PutUint32(v, uint32(roi.Dx()))
		binary.BigEndian.PutUint32(v[4:], uint32(roi.Dy()))
		binary.BigEndian.PutUint64(v[8:], f.Sequence)
		if reset {
			v[16] = 1
		}
		copy(v[20:], au)
	}
	return body, nil
}

// Verify that the embedded exact delta only updates uncovered pixels and
// contains no copy operation. FrameDecoder separately validates CRC, bounds,
// area, lengths, sequence, and codecs before applying it.
func validateRegionDelta(b []byte, roi image.Rectangle) bool {
	if len(b) < minFramePayload {
		return false
	}
	h, rest, ok := readExactFrameHeader(b[:len(b)-frameChecksumSize])
	if !ok || h.flags&frameFullFlag != 0 || h.count > maxFrameRects {
		return false
	}
	b = rest
	for i := 0; i < h.count; i++ {
		r, mode, n, next, ok := readExactRectHeader(b)
		if !ok || mode == frameCopy || mode == frameSparse || mode == frameSparseRuns || mode == frameMotionMask || mode == frameMotionSelectors || r.Overlaps(roi) || n > uint64(len(next)) {
			return false
		}
		b = next[int(n):]
	}

	return len(b) == 0
}
func (c *Client) applyRegion(p []byte) (VisualUpdate, error) {
	if !c.n.features.Has(FeatureRegionVisual) || c.visualMode != VisualLossless && c.visualMode != VisualRegion || len(p) < regionHeader+minFramePayload+21 {
		return VisualUpdate{}, protocolError("viewer.region_transition previous=%d seq=%d length=%d", c.visualMode, c.visualSeq, len(p))
	}
	x, y := int(binary.BigEndian.Uint16(p)), int(binary.BigEndian.Uint16(p[2:]))
	w, h := int(binary.BigEndian.Uint16(p[4:])), int(binary.BigEndian.Uint16(p[6:]))
	roi := image.Rect(x, y, x+w, y+h)
	if roi.Empty() || w%2 != 0 || h%2 != 0 || c.decoder.last.Buffer == nil || !roi.In(c.decoder.last.Buffer.Bounds()) || roi == c.decoder.last.Buffer.Bounds() {
		return VisualUpdate{}, protocolError("viewer.region_geometry x=%d y=%d width=%d height=%d", x, y, w, h)
	}
	k := uint64(binary.BigEndian.Uint32(p[8:]))
	p = p[regionHeader:]
	if k < uint64(minFramePayload) || k > uint64(len(p)-21) {
		return VisualUpdate{}, protocolError("viewer.region_background_length background=%d length=%d", k, len(p))
	}
	b, v := p[:int(k)], p[int(k):]
	hdr, _, ok := readExactFrameHeader(b[:len(b)-frameChecksumSize])
	if !ok || !validateRegionDelta(b, roi) {
		return VisualUpdate{}, protocolError("viewer.region_background length=%d", len(b))
	}
	prior := uint64(0)
	if c.visualMode == VisualRegion {
		if c.visualRegion != roi {
			return VisualUpdate{}, protocolError("viewer.region_changed seq=%d", c.visualSeq)
		}
		prior = c.visualSeq
	}
	video, e := parseNegotiatedVideoPacket(v, c.n.pixels, prior, negotiatedCodec(c.n.features))
	if errors.Is(e, ErrProtocol) {
		return VisualUpdate{}, protocolError("viewer.region_video_payload length=%d seq=%d", len(v), prior)
	}
	if e != nil {
		return VisualUpdate{}, e
	}
	if video.Sequence <= c.visualSeq || video.Size != roi.Size() || video.Sequence != hdr.sequence || c.visualMode != VisualRegion && !video.Reset || !c.visualClock.valid(video) {
		return VisualUpdate{}, protocolError("viewer.region_video previous_seq=%d seq=%d background_seq=%d", c.visualSeq, video.Sequence, hdr.sequence)
	}
	if video.Reset && negotiatedCodec(c.n.features) == "" {
		if e = h264.ValidateStart(video.AnnexB); e != nil {
			return VisualUpdate{}, e
		}
	}
	f, e := c.decoder.Apply(b)
	if e != nil {
		return VisualUpdate{}, e
	}
	c.visualRegion = roi
	return VisualUpdate{Mode: VisualRegion, Frame: f, Video: video, Region: roi, Reset: video.Reset}, nil
}

func (h *hybridState) resetRegionCandidate() { h.candidate = image.Rectangle{}; h.regionFrames = 0 }
func (h *hybridState) observeRegion(candidate image.Rectangle, p RegionVideoPolicy) bool {
	if candidate.Empty() {
		h.resetRegionCandidate()
		return false
	}
	if candidate != h.candidate {
		h.candidate = candidate
		h.regionFrames = 1
	} else {
		h.regionFrames++
	}
	return h.regionFrames >= p.EnterFrames
}

// observeVideoMotion tracks a stable area and returns its covering rectangle after sustained motion.
func (h *hybridState) observeVideoMotion(now, started time.Time, candidate image.Rectangle, maxArea float64) image.Rectangle {
	if candidate.Empty() {
		h.motionFrames = 0
		return image.Rectangle{}
	}
	cover := h.motionRegion.Union(candidate)
	overlap := h.motionCandidate.Intersect(candidate)
	// Do not count time between picture requests as quiet capture time.
	quietSince := h.lastMotion
	if quietSince.Before(started) {
		quietSince = started
	}
	if h.motionFrames == 0 || now.Sub(quietSince) > 500*time.Millisecond ||
		2*overlap.Dx()*overlap.Dy() <= max(h.motionCandidate.Dx()*h.motionCandidate.Dy(), candidate.Dx()*candidate.Dy()) ||
		float64(cover.Dx())*float64(cover.Dy()) > maxArea {
		h.motionSince, h.motionFrames, cover = now, 0, candidate
	}
	h.motionCandidate, h.motionRegion, h.lastMotion = candidate, cover, now
	h.motionFrames++
	if h.motionFrames >= 4 && now.Sub(h.motionSince) >= time.Second {
		return cover
	}
	return image.Rectangle{}
}

func (h *hybridState) setRegion(f frame.PixelFrame, r image.Rectangle) {
	h.mode, h.seq, h.previous, h.lastVideo, h.region = VisualRegion, f.Sequence, f, time.Now(), r
}
