package session

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/codec/video"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
	"image"
	"io"
	"sync"
	"sync/atomic"
	"time"
)

// ServerConfig keeps authorization separate from capability negotiation. The
// caller authenticates the transport, owns the desktop and chooses rights.
// NativeVideoOnly can serve a source which has no CPU snapshot interface.
type ServerConfig struct {
	// Optional independent host-owned file transfer and accessibility endpoints.
	Files                        *FileClipboard
	Semantic                     *SemanticEndpoint
	VirtualOutputs               desktop.VirtualOutputManager
	AllowVirtualOutputManagement bool

	TrustedStream                                      bool
	AllowInput, AllowClipboard, AllowDisplayManagement bool
	Displays                                           DisplayControl
	// AllowResize permits a peer to request a pixel size on a desktop.Resizer.
	AllowResize bool
	// DisableCursor opts out of independent cursor updates from a source adapter.
	DisableCursor   bool
	VideoEncoder    h264.SurfaceEncoderFactory
	NativeVideoOnly bool
	// VideoProvider is an optional protocol-neutral low-delay codec backend.
	// Legacy factories remain separately available to old peers.
	VideoProvider video.Provider
	VideoCodecs   []media.Codec
	VideoNative   bool // require native input for generic video
	// DisableNativePreference keeps hybrid generic encoders on CPU input.
	// By default, a coherent surface and negotiated provider capabilities
	// permit native input with CPU fallback. VideoNative is the strict mode.
	DisableNativePreference             bool
	VideoFPS                            float64
	VideoBitrate, VideoKeyframeInterval int
	// Pacing configures transport-aware picture cadence and lossy rate control.
	// AllowJPEG enables interactive defaults when Pacing is nil.
	Pacing *PacingPolicy
	// DisablePacing retains the unpaced pull path even with AllowJPEG.
	DisablePacing bool
	// Hybrid controls an explicitly selected adaptive codec path (or is
	// enabled automatically by AllowJPEG). CPUVideoEncoder accepts CPU snapshots when no native
	// surface path is selected; VideoEncoder takes matching native leases.
	Hybrid          *AdaptiveVideoPolicy
	CPUVideoEncoder h264.EncoderFactory
	// AllowJPEG permits lossy JPEG damage on hybrid connections.
	// MonitorSource optionally checks capture health even between picture requests.
	MonitorSource desktop.Source
	AllowJPEG     bool
	Preview       PreviewConfig
	// JPEGQuality is the initial/maximum negotiated lossy quality (1–100; zero defaults to 80).
	JPEGQuality int
	// NativeRegionEncoder optionally crops the coherent native acquisition.
	// Requires VideoEncoder and Hybrid.Region; never implies CPU fallback.
	NativeRegionEncoder h264.SurfaceRegionEncoderFactory
	// DisableFrameGradient disables RGB-gradient prediction; other exact codecs remain independently configurable.
	DisableFrameGradient bool
	DisableFrameCopy     bool
	DisableFrameFill     bool
	DisableFrameSparse   bool
	DisableSparseRuns    bool
	DisableFramePalette  bool
	DisableRankPalette   bool
	DisableRetainedExact bool
	DisableFrameAnchor   bool
	DisableTextAtlas     bool
	DisableResidualANS   bool
	DisableTemporalANS   bool
	DisableAnchorSpans   bool
	OnFrameStats         func(FrameEncodeStats)
	// ExactCache optionally shares full independently decodable exact packets.
	ExactCache            *ExactFrameCache
	MaxPixels, MaxPayload int
	HandshakeTimeout      time.Duration
}
type Server struct {
	Source desktop.Source
	Config ServerConfig
	busy   atomic.Bool
}

// NewServer enables the interactive policy whenever the caller allows
// temporary JPEG raster updates. An exact-only configuration remains exact.
func NewServer(source desktop.Source, config ServerConfig) *Server {
	return &Server{Source: source, Config: interactiveServerConfig(config)}
}

func interactiveServerConfig(c ServerConfig) ServerConfig {
	if c.AllowJPEG && !c.NativeVideoOnly {
		if c.Hybrid == nil {
			c.Hybrid = &AdaptiveVideoPolicy{}
		}
		if c.Pacing == nil && !c.DisablePacing {
			c.Pacing = &PacingPolicy{}
		}
	}
	return c
}
func (s *Server) features() Features {
	f := Features(0)
	if !s.Config.NativeVideoOnly {
		f |= FeatureFrames
		if !s.Config.DisableFrameGradient {
			f |= FeatureFrameGradient
		}
		if !s.Config.DisableFrameCopy {
			f |= FeatureFrameCopy
		}
		if !s.Config.DisableFrameFill {
			f |= FeatureFrameFill
		}
		if !s.Config.DisableFrameSparse {
			f |= FeatureFrameSparse
			if !s.Config.DisableSparseRuns {
				f |= FeatureSparseRuns
			}
		}
		if !s.Config.DisableFramePalette {
			f |= FeatureFramePalette
		}
		if !s.Config.DisableRankPalette {
			f |= FeatureRankPalette
		}
		if !s.Config.DisableFrameAnchor {
			f |= FeatureFrameAnchor
			if !s.Config.DisableAnchorSpans {
				f |= FeatureAnchorSpans
			}
		}
		if f.Has(FeatureFrameGradient) && !s.Config.DisableResidualANS {
			f |= FeatureResidualANS
		}
		if !s.Config.DisableTemporalANS {
			f |= FeatureTemporalANS
		}
		if !s.Config.DisableTextAtlas {
			f |= FeatureTextAtlas
		}
	}
	if s.Config.AllowInput {
		f |= digitizerFeatures(s.Source)
		if _, ok := s.Source.(desktop.InputSink); ok {
			f |= FeatureInput | scrollFeatures(desktop.ScrollCapabilities(s.Source))
		}
		if _, ok := s.Source.(desktop.PhysicalKeySink); ok {
			f |= FeaturePhysicalKeys
		}
		if _, ok := s.Source.(desktop.TextSink); ok {
			f |= FeatureTypeText
		}
	}
	if s.Config.AllowClipboard {
		_, r := s.Source.(desktop.ClipboardSource)
		_, w := s.Source.(desktop.ClipboardSink)
		if r && w {
			f |= FeatureClipboard
		}
	}
	if _, ok := s.Source.(desktop.CursorSource); ok && !s.Config.DisableCursor {
		f |= FeatureCursor
	}
	if s.Config.AllowResize {
		if _, ok := s.Source.(desktop.Resizer); ok {
			f |= FeatureResize
		}
	}
	if _, ok := s.Source.(desktop.OutputSizer); ok && !s.Config.NativeVideoOnly {
		f |= FeatureOutputSize
	}
	if _, ok := s.Source.(desktop.ColorDepthSetter); ok && !s.Config.NativeVideoOnly && !s.Config.VideoNative {
		f |= FeatureColorDepth
	}
	if s.Config.Displays != nil {
		f |= FeatureDisplays
		if s.Config.AllowDisplayManagement {
			f |= FeatureDisplayManagement
		}
	}
	if s.Config.VideoEncoder != nil {
		if _, ok := s.Source.(frame.SurfaceSource); ok {
			f |= FeatureNativeVideo
		}
	}
	_, paired := s.Source.(desktop.VisualSource)
	if s.Config.Hybrid != nil && !s.Config.NativeVideoOnly && (s.Config.CPUVideoEncoder != nil || s.Config.VideoEncoder != nil && (paired || f.Has(FeatureNativeVideo))) {
		f |= FeatureHybridVisual
		if !s.Config.DisableRetainedExact {
			f |= FeatureRetainedExact
		}
		if s.Config.Hybrid.Region != nil && (s.Config.CPUVideoEncoder != nil || s.Config.NativeRegionEncoder != nil) {
			f |= FeatureRegionVisual
		}
	}
	if s.Config.Hybrid != nil && !s.Config.NativeVideoOnly && s.Config.AllowJPEG {
		f |= FeatureVisualRaster
	}
	if s.Config.Files != nil && s.Config.Files.Enabled() {
		f |= FeatureFileClipboard
	}
	if s.Config.Semantic != nil {
		f |= s.Config.Semantic.Features() & (FeatureSemantic | FeatureSemanticActions)
	}
	if s.Config.VirtualOutputs != nil {
		f |= FeatureVirtualOutputs
		if s.Config.AllowVirtualOutputManagement {
			f |= FeatureVirtualOutputManagement
		}
	}

	return f
}

// ServeConn is one authorized peer session. It does not close the caller's
// capture source; the caller owns it or its attached engine view. No listen.
func (s *Server) ServeConn(parent context.Context, conn io.ReadWriteCloser) error {
	return s.ServeLanes(parent, Lanes{Control: conn})
}

// ServeLanes optionally separates reliable picture responses from control.
func (s *Server) ServeLanes(parent context.Context, streams Lanes) (result error) {
	lanes := &ownedLanes{Lanes: streams}
	conn := lanes.Control
	defer lanes.close()
	if conn == nil {
		return ErrProtocol
	}
	if !s.busy.CompareAndSwap(false, true) {
		return fmt.Errorf("session: one active connection per server")
	}
	defer s.busy.Store(false)
	if !s.Config.TrustedStream {
		return ErrUntrusted
	}
	if s.Source == nil {
		return ErrProtocol
	}
	s.Config = interactiveServerConfig(s.Config)
	if e := validateCodecList(s.Config.VideoCodecs); e != nil {
		return e
	}
	if s.Config.Hybrid != nil && (s.Config.NativeVideoOnly || s.Config.CPUVideoEncoder != nil && s.Config.VideoEncoder != nil) {
		return fmt.Errorf("session: hybrid requires an exact pixel source and at most one legacy encoder")
	}
	if s.Config.NativeRegionEncoder != nil && (s.Config.VideoEncoder == nil || s.Config.Hybrid == nil || s.Config.Hybrid.Region == nil || s.Config.NativeVideoOnly || s.Config.CPUVideoEncoder != nil) {
		return fmt.Errorf("session: native ROI requires native hybrid encoder and region policy")
	}
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(ctx, lanes.close)
	defer stop()
	defer cancel()
	sw := &stream{ReadWriteCloser: conn, limit: MaxControlBytes}
	// A failed outbound write ends the downstream transport, not an input
	// operation currently executing against a caller-owned source. Let the
	// ordered receiver finish that operation and perform its normal reset
	// before canceling workers. Parent cancellation still aborts everything.
	stopPeer := lanes.close
	t := s.Config.HandshakeTimeout
	if t <= 0 {
		t = 10 * time.Second
	}
	timer := time.AfterFunc(t, lanes.close)
	defer timer.Stop()
	m, e := sw.read(true)
	if e != nil {
		timer.Stop()
		return e
	}
	if m.k != hello || m.id != 0 {
		timer.Stop()
		return protocolError("host.hello_kind kind=%d id=%d", m.k, m.id)
	}
	client, e := parseHello(m.body)
	if e != nil {
		timer.Stop()
		return protocolError("host.hello_payload length=%d", len(m.body))
	}
	legacy := s.features()
	if source, ok := s.Source.(desktop.AuthenticatedTarget); ok {
		meta, e := source.CurrentTarget(ctx)
		if e != nil {
			return e
		}
		if !source.AllowInput() || !(meta.Input.Pointer || meta.Input.Keys) {
			legacy &^= FeatureInput | FeatureScrollPixels | FeatureScrollWheel120
		}
		if !meta.Input.Pointer {
			legacy &^= FeatureScrollPixels | FeatureScrollWheel120
		}
		if !source.AllowInput() || !meta.Input.PhysicalKeys {
			legacy &^= FeaturePhysicalKeys
		}
		if !source.AllowInput() || !meta.Input.Text {
			legacy &^= FeatureTypeText
		}
	}
	n := normalized(legacy, s.Config.MaxPixels, s.Config.MaxPayload)
	n.features &= client.features
	if !n.features.Has(FeatureInput) {
		n.features &^= FeatureScrollPixels | FeatureScrollWheel120
	}
	if !n.features.Has(FeatureVirtualOutputs) {
		n.features &^= FeatureVirtualOutputManagement
	}
	if !n.features.Has(FeatureSemantic) {
		n.features &^= FeatureSemanticActions
	}
	var preferNative, preferNativeRegion bool
	if s.Config.VideoProvider != nil && client.features&codecFeatures != 0 && client.features&(FeatureHybridVisual|FeatureNativeVideo) != 0 {
		offer, probeErr := s.probeEncoders(ctx)
		if probeErr != nil && ctx.Err() != nil {
			timer.Stop()
			return ctx.Err()
		}
		if selected := selectCodec(offer.codecs&client.features, s.videoPreferences()); selected != 0 {
			_, surface := s.Source.(frame.SurfaceSource)
			_, paired := s.Source.(desktop.VisualSource)
			_, snapshot := s.Source.(desktop.SnapshotSource)
			nativeAllowed := !s.Config.VideoNative || surface || paired || snapshot
			// Keep the normal CPU-compatible codec offer. Native preference
			// needs no new wire codec and is safe when the surface disappears.
			auto := !s.Config.VideoNative && !s.Config.DisableNativePreference && (surface || paired || snapshot)
			preferNative = auto && offer.native.Has(selected)
			preferNativeRegion = preferNative && offer.nativeRegions.Has(selected)
			if nativeAllowed {
				n.features &^= FeatureNativeVideo | FeatureHybridVisual | FeatureRegionVisual | FeatureRetainedExact
				if client.features.Has(FeatureNativeVideo) && (!s.Config.VideoNative || surface) {
					n.features |= FeatureNativeVideo
				}
				if s.Config.Hybrid != nil && !s.Config.NativeVideoOnly && client.features.Has(FeatureHybridVisual) {
					n.features |= FeatureHybridVisual
					if !s.Config.DisableRetainedExact && client.features.Has(FeatureRetainedExact) {
						n.features |= FeatureRetainedExact
					}
					if offer.regions&selected != 0 && s.Config.Hybrid.Region != nil && client.features.Has(FeatureRegionVisual) {
						n.features |= FeatureRegionVisual
					}
				}
				if n.features&(FeatureNativeVideo|FeatureHybridVisual) != 0 {
					n.features |= selected
				}
			}
		}
	}
	if s.Config.NativeVideoOnly && !n.features.Has(FeatureNativeVideo) {
		timer.Stop()
		return ErrUnsupported
	}
	if n.features.Has(FeatureVisualRaster) && client.features.Has(FeatureHybridVisual) {
		n.features |= FeatureHybridVisual
		if !s.Config.DisableRetainedExact && client.features.Has(FeatureRetainedExact) {
			n.features |= FeatureRetainedExact
		}
		if n.features&codecFeatures == 0 {
			n.features &^= FeatureRegionVisual
		} else {
			n.features |= client.features & FeatureRasterAfterVideo
		}
	} else {
		n.features &^= FeatureVisualRaster
	}
	if s.Config.Pacing != nil && !s.Config.DisablePacing && n.features.Has(FeatureVisualRaster) && client.features.Has(FeaturePictureLatency) {
		n.features |= FeaturePictureLatency
	}
	if n.features.Has(FeatureHybridVisual) && client.features.Has(FeatureVisualFeedback) {
		n.features |= FeatureVisualFeedback
	}
	if n.features.Has(FeatureHybridVisual) && client.features.Has(FeatureRepairChunks) {
		n.features |= FeatureRepairChunks
	}
	if !n.features.Has(FeatureHybridVisual) {
		n.features &^= FeatureRegionVisual | FeatureRetainedExact | FeatureVisualFeedback | FeatureRepairChunks
	}
	// Hybrid clients may offer the older exact capability for fallback. Once
	// hybrid is accepted, only the unified visual credit is used.
	if !n.features.Has(FeatureFrameSparse) {
		n.features &^= FeatureSparseRuns
	}
	if n.features.Has(FeatureHybridVisual) {
		n.features &^= FeatureFrames | FeatureNativeVideo
		n.features |= client.features & FeatureVisualPause
		if !n.features.Has(FeatureRetainedExact) {
			n.features &^= FeatureFrameAnchor | FeatureAnchorSpans
		}
	}
	if !n.features.Has(FeatureFrameAnchor) {
		n.features &^= FeatureAnchorSpans
	}
	// Geometry is carried by exact or hybrid visual sequences; a pure native
	// video-only source has no digitizer geometry ledger yet.
	if n.features&(FeatureFrames|FeatureHybridVisual) == 0 {
		n.features &^= FeatureTouch | FeaturePen
	}
	if lanes.Picture != nil && client.features.Has(FeaturePictureLane) && n.features&(FeatureFrames|FeatureHybridVisual|FeatureNativeVideo) != 0 {
		n.features |= FeaturePictureLane
	}
	if n.features.Has(FeatureHybridVisual | FeatureVisualRaster | FeatureRetainedExact) {
		if client.features.Has(FeaturePreviewLane) {
			if lanes.Preview != nil {
				n.features |= FeaturePreviewLane
			}
		} else {
			n.features |= client.features & featureLegacyPreview
		}
	}
	n.pixels = min(n.pixels, client.pixels)
	n.limit = min(n.limit, client.limit)
	if n.features&(FeatureFrames|FeatureHybridVisual|FeatureNativeVideo) != 0 && client.features.Has(FeatureExtendedPictureCredit) {
		n.features |= FeatureExtendedPictureCredit
	}
	window := pictureCreditLimit(n)

	if n.features == 0 {
		timer.Stop()
		return ErrUnsupported
	}
	// Bind host-owned extensions to a single peer even if the caller
	// accidentally shares an endpoint between independent Server objects.
	// Registered before worker teardown so successful bindings reset *after*
	// all in-flight extension work has returned.
	var filesBound, semanticBound bool
	defer func() {
		if semanticBound {
			s.Config.Semantic.ResetPeer()
		}
		if filesBound {
			s.Config.Files.ResetPeer()
		}
	}()
	if n.features.Has(FeatureFileClipboard) {
		if e = s.Config.Files.BindPeer(); e != nil {
			timer.Stop()
			return e
		}
		filesBound = true
	}
	if n.features.Has(FeatureSemantic) {
		if e = s.Config.Semantic.BindPeer(); e != nil {
			timer.Stop()
			return e
		}
		semanticBound = true
	}
	if e = sw.send(hello, 0, n.marshal()); e != nil {
		timer.Stop()
		return e
	}
	pictureSW := sw
	var previewToken [laneNonceBytes]byte
	var pictureBind *stream
	if n.features.Has(FeaturePictureLane) {
		pictureBind = &stream{ReadWriteCloser: lanes.Picture, limit: MaxControlBytes}
		pictureSW = pictureBind
	} else {
		lanes.closePicture()
	}
	if pictureBind != nil || n.features&(FeaturePreviewLane|featureLegacyPreview) != 0 {
		if previewToken, e = bindServerPicture(sw, pictureBind); e != nil {
			return e
		}
	}
	if pictureBind != nil {
		pictureBind.limit = n.limit
	}
	if !n.features.Has(FeaturePreviewLane) {
		lanes.closePreview()
	}
	timer.Stop()
	sw.limit = n.limit
	// A separate single frame worker permits native controls while a frame
	// request awaits damage. Writes are framed and serialized; a byte-stream
	// cannot remove head-of-line blocking of a large in-flight payload.
	work := make(chan message, window)
	var pictureRequests atomic.Int32
	var digitizerGeometry geometryLedger
	var pictureLatency atomic.Int64
	visuals := newVisualPause(ctx)
	var feedback *feedbackTracker
	if n.features.Has(FeatureVisualFeedback) {
		feedback = &feedbackTracker{}
	}
	var wg sync.WaitGroup
	var preview *previewBacklog
	if n.features.Has(FeaturePreviewLane) {
		threshold := s.Config.Preview.BacklogBytes
		if threshold <= 0 {
			threshold = 32 << 10
		}
		preview = &previewBacklog{lane: lanes.Preview, threshold: threshold, changed: make(chan struct{}),
			nativeSnapshots: (s.Config.VideoNative || preferNative) && negotiatedCodec(n.features) != ""}
		wg.Go(func() { s.sendPreviews(visuals, previewToken, preview) })
	}
	// Legacy peers need reliable picture serials and ACKs, not retained pixels.
	reliablePreview := preview
	if n.features.Has(featureLegacyPreview) {
		reliablePreview = &previewBacklog{changed: make(chan struct{})}
	}
	var monitorErr error
	if monitor := s.Config.MonitorSource; monitor != nil {
		wg.Go(func() {
			for {
				visualCtx, _, err := visuals.wait()
				if err != nil {
					return
				}
				_, changed, err := desktop.ReadPixels(visualCtx, monitor)
				if err != nil {
					if visualCtx.Err() != nil {
						continue
					}
					monitorErr = err
					stopPeer()
					return
				}
				select {
				case <-changed:
				case <-visualCtx.Done():
				}
			}
		})
	}
	if pictureSW != sw {
		// After the binding exchange the peer never sends on the picture
		// lane. Detect loss or unexpected input even when the desktop is idle.
		wg.Add(1)
		go func() {
			defer wg.Done()
			var unexpected [1]byte
			_, _ = io.ReadFull(pictureSW, unexpected[:])
			stopPeer()
		}()
	}
	// Framing cannot interrupt a picture already being written on a byte
	// stream. The receive loop must nevertheless continue to execute ordered
	// control operations while its small replies wait for the outbound lock.
	// One bounded reply queue matches the client's total pending-call window.
	// Large clipboard/display responses are synchronously backpressured.
	resultMessage := func(id uint32, b []byte, err error) message {
		if err == nil && len(b) > n.limit {
			err = fmt.Errorf("session: response exceeds negotiated message limit")
		}
		if err != nil {
			body := failureBody(err)
			if len(body) > n.limit {
				body = failureBody(fmt.Errorf("session: remote operation failed"))
			}
			return message{k: failure, id: id, body: body}
		}
		return message{k: answer, id: id, body: b}
	}
	sendResult := func(id uint32, b []byte, err error) error {
		r := resultMessage(id, b, err)
		return sw.send(r.k, r.id, r.body)
	}
	controlReplies := make(chan message, maxPendingCalls)
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case r := <-controlReplies:
				if err := sw.send(r.k, r.id, r.body); err != nil {
					stopPeer()
					return
				}
			}
		}
	}()
	queueResult := func(id uint32, b []byte, err error) error {
		r := resultMessage(id, b, err)
		// Bound both the count and retained bytes. A normal peer cannot fill
		// this queue beyond its own credit window. Do not drop input replies.
		if len(r.body) > 4<<10 {
			return sw.send(r.k, r.id, r.body)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case controlReplies <- r:
			return nil
		default:
			return protocolError("host.control_reply_window id=%d", id)
		}
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		enc := FrameEncoder{MaxPixels: n.pixels, MaxPayload: n.limit, EnableGradient: n.features.Has(FeatureFrameGradient), OnStats: s.Config.OnFrameStats, EnableCopy: n.features.Has(FeatureFrameCopy), EnableFill: n.features.Has(FeatureFrameFill), EnableSparse: n.features.Has(FeatureFrameSparse), EnableSparseRuns: n.features.Has(FeatureSparseRuns), EnablePalette: n.features.Has(FeatureFramePalette), EnableRankPalette: n.features.Has(FeatureRankPalette), EnableTextAtlas: n.features.Has(FeatureTextAtlas), EnableResidualANS: n.features.Has(FeatureResidualANS), EnableTemporalANS: n.features.Has(FeatureTemporalANS), EnableAnchorSpans: n.features.Has(FeatureAnchorSpans)}
		var baseline frame.PixelFrame
		// Only the single exact-picture worker owns this scratch; every
		// picture write completes synchronously before the next encode.
		var exactScratch []byte
		rate := newRateController(s.Config)
		if rate != nil {
			rate.feedback = feedback
			if n.features.Has(FeatureHybridVisual|FeatureVisualRaster|FeatureOutputSize) && !s.Config.NativeVideoOnly {
				rate.resolutionSink, _ = s.Source.(desktop.AdaptiveOutputSizer)
			}
		}
		if rate != nil && n.features.Has(FeaturePictureLatency) {
			rate.latencyOverride = &pictureLatency
		}
		ve := videoState{generic: genericEncoder{rate: rate}}
		defer ve.close()
		hybrid := hybridState{generic: genericEncoder{rate: rate}, preview: preview, preferNative: preferNative, preferNativeRegion: preferNativeRegion}
		visualNegotiation := n
		if reliablePreview != nil {
			visualNegotiation.limit -= previewReliableHeader
		}
		if n.features.Has(FeatureVisualPause) {
			visualNegotiation.limit -= 4
		}
		defer hybrid.close()
		var lastEpoch uint32
		var repairFeedback repairDelivery
		for {
			select {
			case <-ctx.Done():
				return
			case m := <-work:
			retryVisual:
				visualCtx, epoch, waitErr := visuals.wait()
				if waitErr != nil {
					return
				}
				if rate != nil {
					rate.beginPicture(time.Now())
				}
				if err := rate.wait(visualCtx); err != nil {
					goto retryVisual
				}
				var workStart time.Time
				if rate != nil {
					workStart = time.Now()
				}
				var body []byte
				var err error
				switch m.k {
				case getFrame:
					body, err = s.nextFrameInto(visualCtx, &enc, &baseline, n, exactScratch)
				case getVideo:
					body, err = s.nextVideo(visualCtx, &ve, n)
				case getVisual:
					hybrid.resumeRefresh = epoch != lastEpoch
					if err = rate.applyResolution(visualCtx); err == nil {
						body, err = s.nextVisual(visualCtx, &hybrid, &enc, visualNegotiation)
					}
				}
				if err != nil && visualCtx.Err() != nil {
					goto retryVisual
				}
				// An encode may have completed while pause was arriving. Keep its
				// result and its original epoch until resume; dropping it would
				// invalidate the encoder/decoder reference frame.
				if visualCtx.Err() != nil {
					if _, _, waitErr := visuals.wait(); waitErr != nil {
						return
					}
				}
				payload := body
				if err == nil && m.k == getVisual {
					if body[0] != visualRepairChunk {
						lastEpoch = epoch
					}
					// Combine the negotiated headers without copying the picture twice.
					headerSize := n.limit - visualNegotiation.limit
					if headerSize != 0 {
						packet := make([]byte, 0, headerSize+len(body))
						if reliablePreview != nil {
							var base frame.PixelFrame
							if preview != nil {
								base = hybrid.previous
							}
							id, ok := reliablePreview.sent(len(body)+headerSize+12, base, hybrid.seq)
							if !ok {
								stopPeer()
								return
							}
							packet = binary.BigEndian.AppendUint64(packet, id)
							packet = binary.BigEndian.AppendUint64(packet, hybrid.previous.Generation)
						}
						if n.features.Has(FeatureVisualPause) {
							packet = binary.BigEndian.AppendUint32(packet, epoch)
						}
						body = append(packet, body...)
					}
				}
				if err == nil && n.features&(FeatureTouch|FeaturePen) != 0 {
					switch m.k {
					case getFrame:
						digitizerGeometry.record(baseline.Sequence, baseline)
					case getVisual:
						digitizerGeometry.record(hybrid.seq, hybrid.previous)
					}
				}
				// Credit covers encoding and queued work. The worker finishes
				// sending this reply before using its baseline for another.
				pictureRequests.Add(-1)
				var sentAt time.Time
				if rate != nil {
					sentAt = time.Now()
				}

				r := resultMessage(m.id, body, err)
				if feedback != nil && m.k == getVisual && r.k == answer && payload[0] != byte(VisualUnchanged) {
					repairFeedback.sent(feedback, m.id, len(r.body), payload, time.Now())
				}
				if er := pictureSW.send(r.k, r.id, r.body); er != nil {
					stopPeer()
					return
				}
				if rate != nil && err == nil && len(body) <= n.limit && (m.k != getVisual || payload[0] != byte(VisualUnchanged)) {
					if m.k == getVisual && len(payload) > 0 && payload[0] == visualRepairChunk {
						// A transfer fragment is not a produced display frame.
						// Cadence/consumer adaptation must not slow a single
						// exact repair to one fragment per video interval.
						rate.observeRepairChunk(sentAt, time.Now(), len(body), int(pictureRequests.Load()), hybrid.repair != nil && hybrid.repair.startupProbe)
					} else {
						rate.observe(workStart, sentAt, time.Now(), len(body), int(pictureRequests.Load()), lossyPicture(m.k, payload))
					}
				}
				if m.k == getFrame && err == nil {
					// Bound retained per-peer memory: exceptional huge
					// keyframes are not kept as permanent scratch.
					if cap(body) <= maxExactScratch {
						exactScratch = body[:0]
					} else {
						exactScratch = nil
					}
				}
			}
		}
	}()

	// A file read/receiver or semantic traversal may block on the host. Each
	// lane has one outstanding request, independent of visual and input credit.
	type controlLane struct {
		jobs chan message
		busy atomic.Bool
	}
	startLane := func(fn func(context.Context, negotiation, message) ([]byte, error)) *controlLane {
		lane := &controlLane{jobs: make(chan message, 1)}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case m := <-lane.jobs:
					body, err := fn(ctx, n, m)
					lane.busy.Store(false)
					if er := sendResult(m.id, body, err); er != nil {
						stopPeer()
						return
					}
				}
			}
		}()
		return lane
	}
	var fileLane, semanticLane *controlLane
	if n.features.Has(FeatureFileClipboard) {
		fileLane = startLane(s.fileControl)
	}
	if n.features.Has(FeatureSemantic) {
		semanticLane = startLane(s.semanticControl)
	}
	if n.features.Has(FeatureClipboard) {
		wg.Add(1)
		go func() { defer wg.Done(); s.watchClipboard(ctx, sw, stopPeer) }()
	}
	if n.features.Has(FeatureCursor) {
		wg.Add(1)
		go func() { defer wg.Done(); s.watchCursor(ctx, sw, stopPeer) }()
	}
	defer func() {
		cancel()
		lanes.close()
		wg.Wait()
		if monitorErr != nil {
			result = monitorErr
		}
		if x, ok := s.Source.(desktop.InputResetter); ok && s.Config.AllowInput {
			r, c := context.WithTimeout(context.Background(), 500*time.Millisecond)
			defer c()
			_ = x.ResetInput(r)
		}
	}()
	for {
		m, e = sw.read(true)
		if e != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(e, io.EOF) {
				return nil
			}
			return e
		}
		if m.k == visualFeedback {
			report, valid := parseFeedback(m.body)
			if feedback == nil || m.id != 0 || !valid || !feedback.accept(report, time.Now()) {
				return protocolError("host.visual_feedback id=%d length=%d", m.id, len(m.body))
			}
			continue
		}
		if m.k == ackVisual {
			if reliablePreview == nil || m.id != 0 || len(m.body) != 8 {
				return protocolError("host.visual_ack_header id=%d length=%d", m.id, len(m.body))
			}
			if err := reliablePreview.acknowledge(binary.BigEndian.Uint64(m.body)); err != nil {
				return err
			}
			continue
		}
		if m.id == 0 || m.k < getFrame || m.k > setVisualPaused && m.k != getDigitizer && m.k != touch && m.k != pen {
			return protocolError("host.request_kind kind=%d id=%d", m.k, m.id)
		}
		if isPictureRequest(m.k) {
			if len(m.body) != 0 {
				if pictureSW != sw {
					return protocolError("host.picture_request_length kind=%d id=%d length=%d", m.k, m.id, len(m.body))
				}
				if e = queueResult(m.id, nil, ErrProtocol); e != nil {
					return e
				}
				continue
			}
			if pictureRequests.Add(1) > int32(window) {
				pictureRequests.Add(-1)
				if pictureSW != sw {
					return protocolError("host.picture_request_window id=%d window=%d", m.id, window)
				}
				if e = queueResult(m.id, nil, fmt.Errorf("session: picture request window full")); e != nil {
					return e
				}
				continue
			}
			select {
			case work <- m:
			case <-ctx.Done():
				return ctx.Err()
			}
			continue
		}
		var lane *controlLane
		extension := true
		switch m.k {
		case getFileOffer, readFileChunk, putFileOffer, putFileChunk, finishFileOffer, abortFileOffer:
			lane = fileLane
		case getSemantic, performSemantic:
			lane = semanticLane
		default:
			extension = false
		}
		if extension {
			if lane == nil {
				if e = queueResult(m.id, nil, ErrUnsupported); e != nil {
					return e
				}
			} else if !lane.busy.CompareAndSwap(false, true) {
				err := fmt.Errorf("session: extension request already pending")
				if lane == fileLane {
					err = ErrFileBusy
				}
				if e = queueResult(m.id, nil, err); e != nil {
					return e
				}
			} else {
				select {
				case lane.jobs <- m:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			continue
		}
		var b []byte
		var err error
		if m.k == getDigitizer || m.k == touch || m.k == pen {
			b, err = s.digitizerControl(ctx, n, m, &digitizerGeometry)
		} else if m.k == setVisualPaused {
			switch {
			case !n.features.Has(FeatureVisualPause):
				err = ErrUnsupported
			case len(m.body) != 1 || m.body[0] > 1:
				err = ErrProtocol
			default:
				b = binary.BigEndian.AppendUint32(nil, visuals.setPaused(m.body[0] == 1))
			}
		} else if m.k == setPictureLatency {
			switch {
			case !n.features.Has(FeaturePictureLatency):
				err = ErrUnsupported
			case len(m.body) != 8:
				err = ErrProtocol
			default:
				target := time.Duration(binary.BigEndian.Uint64(m.body))
				if !validPictureLatency(target) {
					err = ErrProtocol
				} else {
					pictureLatency.Store(int64(target) + 1) // zero means no peer override
				}
			}
		} else {
			b, err = s.control(ctx, n, m)
		}
		if e = queueResult(m.id, b, err); e != nil {
			return e
		}
	}
}
func (s *Server) nextFrame(ctx context.Context, enc *FrameEncoder, baseline *frame.PixelFrame, n negotiation) ([]byte, error) {
	return s.nextFrameInto(ctx, enc, baseline, n, nil)
}
func (s *Server) nextFrameInto(ctx context.Context, enc *FrameEncoder, baseline *frame.PixelFrame, n negotiation, dst []byte) ([]byte, error) {
	if !n.features.Has(FeatureFrames) {
		return nil, ErrUnsupported
	}
	prior := baseline.Sequence
	for {
		f, ch, e := desktop.ReadPixels(ctx, s.Source)
		if e != nil {
			return nil, e
		}
		if prior == 0 || f.Sequence != prior {
			if f.Sequence == 0 {
				return nil, fmt.Errorf("session: source does not provide sequence")
			}
			if f.Sequence < prior {
				return nil, ErrFrameStale
			}
			// Refine damage against the last sent immutable frame.
			var body []byte
			var err error
			// A new source generation or geometry needs a full exact frame
			// and a new anchor, even if old damage hints are available.
			workEnc := *enc
			anchorNegotiated := n.features.Has(FeatureFrameAnchor)
			if prior != 0 && (baseline.Generation != f.Generation || f.Buffer == nil || baseline.Buffer.Bounds() != f.Buffer.Bounds()) {
				prior = 0
				workEnc.anchor = frame.PixelFrame{}
				workEnc.anchorSpans = nil
				workEnc.anchorTried = false
				workEnc.planner.Reset()
			}
			var copies []frame.CopyRegion
			var repairs []image.Rectangle
			var planned bool
			if prior != 0 && f.Buffer.Validate(n.pixels) == nil {
				hints, known := f.DamageSince(prior)
				if !known {
					hints = nil
				}
				delta := workEnc.planner.PlanWithMotionHints(baseline.Buffer, f.Buffer, hints, maxFrameRects, enc.EnableCopy, enc.EnableSparse, f.Motion.Since(prior))
				copies, repairs, planned = delta.Copies, delta.Repairs, delta.Prepared
				if delta.Damage != nil {
					f.DamageBase, f.Damage = prior, delta.Damage
				}
			}
			if prior != 0 {
				if planned {
					body, err = workEnc.encodePreparedInto(dst, f, *baseline, copies, repairs)
				} else {
					body, err = workEnc.EncodeAgainstInto(dst, f, *baseline)
				}
			} else {
				body, err = s.Config.ExactCache.encode(ctx, dst, workEnc, f)
			}

			if err == nil {
				if anchorNegotiated {
					workEnc.commitAnchor(f, body)
					enc.anchor = workEnc.anchor
					enc.anchorSpans = workEnc.anchorSpans
					enc.anchorTried = workEnc.anchorTried
				}
				enc.planner = workEnc.planner
				*baseline = f
			}
			return body, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ch:
		}
	}
}

// Cap the reusable packet arena per exact-picture peer. Larger replies
// remain supported, but exceptional allocations become collectible.
const maxExactScratch = 8 << 20

type videoState struct {
	encoder    h264.SurfaceEncoder
	generic    genericEncoder
	legacyRate legacyRateBinding
	size       image.Point
	last       uint64
}

func (v *videoState) close() {
	v.generic.close()
	v.legacyRate.closed()
	if v.encoder != nil {
		v.encoder.Close()
		v.encoder = nil
	}
}
func (s *Server) nextVideo(ctx context.Context, v *videoState, n negotiation) ([]byte, error) {
	if !n.features.Has(FeatureNativeVideo) {
		return nil, ErrUnsupported
	}
	prior := v.last
	if c := negotiatedCodec(n.features); c != "" {
		return s.nextGenericVideo(ctx, v, n, prior, c)
	}
	source, ok := s.Source.(frame.SurfaceSource)
	if !ok {
		return nil, ErrUnsupported
	}
	for {
		f, ch, e := source.SnapshotSurface(ctx)
		if e != nil {
			return nil, e
		}
		if f.Surface == nil {
			return nil, frame.ErrSurfaceUnavailable
		}
		if prior != 0 && f.Sequence == prior {
			f.Close()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-ch:
				continue
			}
		}
		desc, e := f.Surface.Desc()
		if e != nil {
			f.Close()
			return nil, e
		}
		if desc.Size.X <= 0 || desc.Size.Y <= 0 || int64(desc.Size.X)*int64(desc.Size.Y) > int64(n.pixels) || f.Sequence == 0 {
			f.Close()
			return nil, ErrProtocol
		}
		reset := prior == 0 || f.Sequence < prior || v.size != desc.Size || v.encoder == nil
		if reset {
			v.close()
			v.encoder, e = s.Config.VideoEncoder(ctx, desc.Size)
			if e == nil && v.encoder == nil {
				e = frame.ErrSurfaceUnavailable
			}
			if e != nil {
				f.Close()
				return nil, e
			}
			v.size = desc.Size
		}
		data, e := v.legacyRate.encode(ctx, v.generic.rate, s.Config.VideoBitrate, v.encoder, func() ([]byte, error) { return v.encoder.EncodeSurface(ctx, f, reset) })
		f.Close()
		if e != nil {
			v.close()
			return nil, e
		}
		if len(data) == 0 || len(data) > min(n.limit-20, MaxVideoBytes) {
			v.close()
			return nil, ErrProtocol
		}
		if reset {
			if e = h264.ValidateStart(data); e != nil {
				v.close()
				return nil, e
			}
		}
		v.last = f.Sequence
		out := make([]byte, 20+len(data))
		binary.BigEndian.PutUint32(out, uint32(desc.Size.X))
		binary.BigEndian.PutUint32(out[4:], uint32(desc.Size.Y))
		binary.BigEndian.PutUint64(out[8:], f.Sequence)
		if reset {
			out[16] = 1
		}
		copy(out[20:], data)
		return out, nil
	}
}
func (s *Server) control(ctx context.Context, n negotiation, m message) ([]byte, error) {
	f := n.features
	switch m.k {
	case input:
		if !f.Has(FeatureInput) {
			return nil, ErrUnsupported
		}
		var ev desktop.Event
		if e := parseJSON(m.body, &ev); e != nil {
			return nil, e
		}
		if ev.Kind == desktop.Scroll {
			if err := ev.ValidateScroll(); err != nil {
				return nil, ErrProtocol
			}
			if !scrollUnits(f).Has(ev.ScrollUnit) || !desktop.ScrollCapabilities(s.Source).Has(ev.ScrollUnit) {
				return nil, ErrUnsupported
			}
		} else if ev.Kind != desktop.Key && ev.Kind != desktop.Pointer {
			return nil, ErrProtocol
		}
		return nil, s.Source.(desktop.InputSink).Input(ctx, ev)
	case physicalKey:
		if !f.Has(FeaturePhysicalKeys) {
			return nil, ErrUnsupported
		}
		var ev PhysicalKey
		if e := parseJSON(m.body, &ev); e != nil {
			return nil, e
		}
		return nil, s.Source.(desktop.PhysicalKeySink).KeyPhysical(ctx, ev.Usage, ev.Down)
	case typeText:
		if !f.Has(FeatureTypeText) {
			return nil, ErrUnsupported
		}
		if !validText(m.body) {
			return nil, ErrProtocol
		}
		return nil, s.Source.(desktop.TextSink).TypeText(ctx, string(m.body))
	case getClipboard:
		if !f.Has(FeatureClipboard) {
			return nil, ErrUnsupported
		}
		if len(m.body) != 0 {
			return nil, ErrProtocol
		}
		v, _, e := s.Source.(desktop.ClipboardSource).ClipboardSnapshot(ctx)
		if e != nil {
			return nil, e
		}
		return clipboardBody(v)
	case setClipboard:
		if !f.Has(FeatureClipboard) {
			return nil, ErrUnsupported
		}
		v, e := parseClipboard(m.body)
		if e != nil {
			return nil, e
		}
		return nil, s.Source.(desktop.ClipboardSink).SetClipboard(ctx, v.Content)
	case getCursor:
		if !f.Has(FeatureCursor) {
			return nil, ErrUnsupported
		}
		if len(m.body) != 0 {
			return nil, ErrProtocol
		}
		v, _, e := s.Source.(desktop.CursorSource).CursorSnapshot(ctx)
		if e != nil {
			return nil, e
		}
		return cursorBody(v)
	case listVirtualOutputs:
		if !f.Has(FeatureVirtualOutputs) {
			return nil, ErrUnsupported
		}
		if len(m.body) != 0 {
			return nil, ErrProtocol
		}
		v, e := s.Config.VirtualOutputs.VirtualOutputs(ctx)
		if e != nil {
			return nil, e
		}
		return jsonBody(v)
	case setVirtualOutput:
		if !f.Has(FeatureVirtualOutputManagement) {
			return nil, ErrUnsupported
		}
		var q virtualOutputRequest
		if e := parseJSON(m.body, &q); e != nil {
			return nil, e
		}
		if q.ID == "" || len(q.ID) > 1024 || q.Enabled == nil {
			return nil, ErrProtocol
		}
		return nil, s.Config.VirtualOutputs.SetVirtualOutputEnabled(ctx, q.ID, *q.Enabled)

	case resizeDesktop:
		if !f.Has(FeatureResize) {
			return nil, ErrUnsupported
		}
		if len(m.body) != 4 {
			return nil, ErrProtocol
		}
		w, h := binary.BigEndian.Uint16(m.body[:2]), binary.BigEndian.Uint16(m.body[2:])
		if w == 0 || h == 0 || uint64(w)*uint64(h) > uint64(n.pixels) {
			return nil, ErrProtocol
		}
		return nil, s.Source.(desktop.Resizer).Resize(ctx, image.Pt(int(w), int(h)))
	case setColorDepth:
		if !f.Has(FeatureColorDepth) {
			return nil, ErrUnsupported
		}
		if len(m.body) != 1 || !frame.ColorDepth(m.body[0]).Valid() {
			return nil, ErrProtocol
		}
		return nil, s.Source.(desktop.ColorDepthSetter).SetColorDepth(ctx, frame.ColorDepth(m.body[0]))
	case setOutputSize:
		if !f.Has(FeatureOutputSize) {
			return nil, ErrUnsupported
		}
		if len(m.body) != 5 || m.body[0] < 1 || m.body[0] > 100 {
			return nil, ErrProtocol
		}
		w, h := binary.BigEndian.Uint16(m.body[1:3]), binary.BigEndian.Uint16(m.body[3:])
		return nil, s.Source.(desktop.OutputSizer).SetOutputSize(ctx, int(m.body[0]), image.Pt(int(w), int(h)))
	case listDisplays:
		if !f.Has(FeatureDisplays) {
			return nil, ErrUnsupported
		}
		if len(m.body) != 0 {
			return nil, ErrProtocol
		}
		d, e := s.Config.Displays.ListDisplays(ctx)
		if e != nil {
			return nil, e
		}
		return jsonBody(d)
	case displayModes:
		if !f.Has(FeatureDisplays) {
			return nil, ErrUnsupported
		}
		var id string
		if e := parseJSON(m.body, &id); e != nil {
			return nil, e
		}
		d, e := s.Config.Displays.DisplayModes(ctx, id)
		if e != nil {
			return nil, e
		}
		return jsonBody(d)
	case setDisplayMode:
		if !f.Has(FeatureDisplayManagement) {
			return nil, ErrUnsupported
		}
		var q modeRequest
		if e := parseJSON(m.body, &q); e != nil {
			return nil, e
		}
		if q.DisplayID == "" || q.ModeID == "" {
			return nil, ErrProtocol
		}
		modes, e := s.Config.Displays.DisplayModes(ctx, q.DisplayID)
		if e != nil {
			return nil, e
		}
		for _, m := range modes {
			if m.ID == q.ModeID {
				return nil, s.Config.Displays.SetDisplayMode(ctx, q.DisplayID, q.ModeID)
			}
		}
		return nil, desktop.ErrDisplayModeUnavailable
	case switchDisplay:
		if !f.Has(FeatureDisplayManagement) {
			return nil, ErrUnsupported
		}
		var id string
		if e := parseJSON(m.body, &id); e != nil {
			return nil, e
		}
		ds, e := s.Config.Displays.ListDisplays(ctx)
		if e != nil {
			return nil, e
		}
		for _, d := range ds {
			if id != "" && d.ID == id {
				return nil, s.Config.Displays.Switch(ctx, desktop.Spec{DisplayID: id})
			}
		}
		return nil, desktop.ErrDisplayModeUnavailable
	default:
		return nil, ErrProtocol
	}
}
func (s *Server) watchClipboard(ctx context.Context, sw *stream, cancel context.CancelFunc) {
	src := s.Source.(desktop.ClipboardSource)
	var seq uint64
	for {
		v, ch, e := src.ClipboardSnapshot(ctx)
		if e != nil {
			return
		}
		if v.Sequence != seq {
			seq = v.Sequence
			var b [8]byte
			binary.BigEndian.PutUint64(b[:], seq)
			if sw.send(clipboardChanged, 0, b[:]) != nil {
				cancel()
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ch:
		}
	}
}
func (s *Server) watchCursor(ctx context.Context, sw *stream, cancel context.CancelFunc) {
	src := s.Source.(desktop.CursorSource)
	for {
		_, ch, e := src.CursorSnapshot(ctx)
		if e != nil {
			if ch == nil {
				return
			}
		} else if sw.send(cursorChanged, 0, nil) != nil {
			cancel()
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ch:
		}
	}
}
