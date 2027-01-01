package session

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
	"image"
	"io"
	"sync"
	"sync/atomic"
	"time"
)

type ClientConfig struct {
	TrustedStream bool
	// InputErrorHandler optionally receives asynchronous input refusals in
	// wire order instead of InputErrors. It runs on the protocol read loop;
	// it must return promptly and must not wait on a protocol response.
	// A nil handler retains the bounded, fail-on-overflow error channel.
	InputErrorHandler func(error)
	// VideoCodecs explicitly opts into new codec packets; zero preserves legacy.
	VideoCodecs []media.Codec
	// DisableFrameGradient opts out of negotiated opaque RGB prediction.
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
	// BorrowFrameBuffers opts into synchronous, read-only frame lifetimes: clone before retention across the next NextFrame/NextVisual call.
	BorrowFrameBuffers bool
	// PictureWindow requests up to eight reliable picture credits for high RTT.
	// Zero keeps two.
	PictureWindow int
	// PictureBytesTarget opts into a 2–PictureWindow refill limit based on the
	// last four picture payloads. Zero uses the fixed negotiated window.
	PictureBytesTarget int

	Requested             Features
	MaxPixels, MaxPayload int
	HandshakeTimeout      time.Duration
}

const maxPendingCalls = 32
const pictureWindow = 2
const maxPictureWindow = 8

func pictureCreditLimit(n negotiation) int {
	if !n.features.Has(FeatureExtendedPictureCredit) {
		return pictureWindow
	}
	return maxPictureWindow
}

type pendingCall struct {
	reply   chan message
	picture bool
	visual  bool
}

type Client struct {
	pictureSW               *stream
	feedback                *clientFeedback
	visualDelivery          message // held under visualMu; only identity/time stored
	preview                 *previewReceiver
	previewReplyID          atomic.Uint64
	previewACKReady         chan struct{}
	previewACKMu            sync.Mutex
	previewACKSent          uint64
	closeLanes              func()
	sw                      *stream
	n                       negotiation
	ctx                     context.Context
	cancel                  context.CancelFunc
	stop                    func() bool
	done                    chan struct{}
	once                    sync.Once
	mu                      sync.Mutex
	pending                 map[uint32]pendingCall
	pendingSlots            chan struct{}
	inputErrors             chan error
	inputErrorHandler       func(error)
	id                      uint32
	err                     error
	visualMu                sync.Mutex
	decoder                 FrameDecoder
	pictureReplies          []chan message
	pictureCredit           atomic.Int32
	pictureBytesTarget      int
	pictureSizes            [4]int
	pictureSamples          uint64
	pictureKind             kind
	videoSeq                uint64
	visualMode              VisualMode
	visualSeq               uint64
	visualSize              image.Point
	videoClock, visualClock videoClock
	visualRegion            image.Rectangle
	repair                  repairReceiver
	clipboardUpdates        chan uint64
	cursorUpdates           chan struct{}
}

func Connect(parent context.Context, conn io.ReadWriteCloser, cfg ClientConfig) (*Client, error) {
	return ConnectLanes(parent, Lanes{Control: conn}, cfg)
}

// ConnectLanes uses optional host-supplied reliable picture separation.
func ConnectLanes(parent context.Context, lanes Lanes, cfg ClientConfig) (*Client, error) {
	owned := &ownedLanes{Lanes: lanes}
	conn := owned.Control
	if conn == nil {
		owned.close()
		return nil, ErrProtocol
	}
	if !cfg.TrustedStream {
		owned.close()
		return nil, ErrUntrusted
	}
	if e := validateCodecList(cfg.VideoCodecs); e != nil {
		owned.close()
		return nil, e
	}
	n := normalized(cfg.Requested&^(FeaturePictureLane|FeaturePreviewLane|featureLegacyPreview|FeatureExtendedPictureCredit), cfg.MaxPixels, cfg.MaxPayload)
	if n.features.Has(FeatureVirtualOutputManagement) {
		n.features |= FeatureVirtualOutputs
	}
	if n.features.Has(FeatureSemanticActions) {
		n.features |= FeatureSemantic
	}
	if n.features.Has(FeatureRegionVisual) {
		n.features |= FeatureHybridVisual
	}
	if n.features == 0 {
		n.features = FeatureFrames
	}
	if n.features&(FeatureFrames|FeatureHybridVisual|FeatureNativeVideo) != 0 {
		if lanes.Picture != nil {
			n.features |= FeaturePictureLane
		}
		if cfg.PictureWindow > pictureWindow {
			n.features |= FeatureExtendedPictureCredit
		}
	}
	if n.features.Has(FeatureInput) {
		n.features |= FeatureScrollPixels | FeatureScrollWheel120
	} else {
		n.features &^= FeatureScrollPixels | FeatureScrollWheel120
	}
	if n.features.Has(FeatureHybridVisual) {
		n.features |= FeatureVisualFeedback | FeatureRepairChunks
	} else {
		n.features &^= FeatureVisualRaster | FeaturePictureLatency | FeatureVisualFeedback | FeatureRepairChunks
	}
	if !n.features.Has(FeatureVisualRaster) {
		n.features &^= FeaturePictureLatency
	}
	n.features &^= codecFeatures
	if n.features&(FeatureHybridVisual|FeatureNativeVideo) != 0 {
		n.features |= codecOffer(cfg.VideoCodecs)
	}
	if !n.features.Has(FeatureVisualRaster) || n.features&codecFeatures == 0 {
		n.features &^= FeatureRasterAfterVideo
	}
	if (n.features.Has(FeatureFrames) || n.features.Has(FeatureHybridVisual)) && !cfg.DisableFrameGradient {
		n.features |= FeatureFrameGradient
	} else {
		n.features &^= FeatureFrameGradient
	}
	if (n.features.Has(FeatureFrames) || n.features.Has(FeatureHybridVisual)) && !cfg.DisableFrameCopy {
		n.features |= FeatureFrameCopy
	} else {
		n.features &^= FeatureFrameCopy
	}
	if (n.features.Has(FeatureFrames) || n.features.Has(FeatureHybridVisual)) && !cfg.DisableFrameFill {
		n.features |= FeatureFrameFill
	} else {
		n.features &^= FeatureFrameFill
	}

	if (n.features.Has(FeatureFrames) || n.features.Has(FeatureHybridVisual)) && !cfg.DisableFrameSparse {
		n.features |= FeatureFrameSparse
		if !cfg.DisableSparseRuns {
			n.features |= FeatureSparseRuns
		} else {
			n.features &^= FeatureSparseRuns
		}
	} else {
		n.features &^= FeatureFrameSparse | FeatureSparseRuns
	}
	if (n.features.Has(FeatureFrames) || n.features.Has(FeatureHybridVisual)) && !cfg.DisableFramePalette {
		n.features |= FeatureFramePalette
	} else {
		n.features &^= FeatureFramePalette
	}
	if (n.features.Has(FeatureFrames) || n.features.Has(FeatureHybridVisual)) && !cfg.DisableRankPalette {
		n.features |= FeatureRankPalette
	} else {
		n.features &^= FeatureRankPalette
	}
	if (n.features.Has(FeatureFrames) || n.features.Has(FeatureHybridVisual)) && !cfg.DisableTextAtlas {
		n.features |= FeatureTextAtlas
	} else {
		n.features &^= FeatureTextAtlas
	}
	if n.features.Has(FeatureFrameGradient) && !cfg.DisableResidualANS {
		n.features |= FeatureResidualANS
	} else {
		n.features &^= FeatureResidualANS
	}
	if (n.features.Has(FeatureFrames) || n.features.Has(FeatureHybridVisual)) && !cfg.DisableTemporalANS {
		n.features |= FeatureTemporalANS
	} else {
		n.features &^= FeatureTemporalANS
	}
	if (n.features.Has(FeatureFrames) || n.features.Has(FeatureHybridVisual) && !cfg.DisableRetainedExact) && !cfg.DisableFrameAnchor {
		n.features |= FeatureFrameAnchor
		if !cfg.DisableAnchorSpans {
			n.features |= FeatureAnchorSpans
		} else {
			n.features &^= FeatureAnchorSpans
		}
	} else {
		n.features &^= FeatureFrameAnchor | FeatureAnchorSpans
	}
	if n.features.Has(FeatureHybridVisual) && !cfg.DisableRetainedExact {
		n.features |= FeatureRetainedExact
	} else {
		n.features &^= FeatureRetainedExact
	}
	if lanes.Preview != nil && n.features.Has(FeatureHybridVisual|FeatureVisualRaster|FeatureRetainedExact) {
		n.features |= FeaturePreviewLane
	}
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(ctx, owned.close)
	sw := &stream{ReadWriteCloser: conn, limit: MaxControlBytes}
	t := cfg.HandshakeTimeout
	if t <= 0 {
		t = 10 * time.Second
	}
	timer := time.AfterFunc(t, owned.close)
	ok := false
	defer func() {
		timer.Stop()
		if !ok {
			cancel()
			stop()
			owned.close()
		}
	}()
	if e := sw.send(hello, 0, n.marshal()); e != nil {
		return nil, e
	}
	m, e := sw.read(false)
	if e != nil {
		return nil, e
	}
	if m.k != hello || m.id != 0 {
		return nil, ErrProtocol
	}
	other, e := parseHello(m.body)
	if e != nil {
		return nil, e
	}
	if other.features&codecFeatures != 0 && (negotiatedCodec(other.features) == "" || other.features&(FeatureNativeVideo|FeatureHybridVisual) == 0) {
		return nil, ErrProtocol
	}
	if other.features.Has(FeatureVisualRaster) && (!other.features.Has(FeatureHybridVisual) || other.features.Has(FeatureRegionVisual) && other.features&codecFeatures == 0) {
		return nil, ErrProtocol
	}
	if other.features.Has(FeaturePictureLatency) && !other.features.Has(FeatureVisualRaster) {
		return nil, ErrProtocol
	}
	if other.features.Has(FeatureRasterAfterVideo) && (!other.features.Has(FeatureVisualRaster) || negotiatedCodec(other.features) == "") {
		return nil, ErrProtocol
	}
	if other.features.Has(FeatureVirtualOutputManagement) && !other.features.Has(FeatureVirtualOutputs) {
		return nil, ErrProtocol
	}
	if other.features.Has(FeatureSemanticActions) && !other.features.Has(FeatureSemantic) {
		return nil, ErrProtocol
	}
	if other.features.Has(FeatureSparseRuns) && !other.features.Has(FeatureFrameSparse) || other.features.Has(FeatureFrameAnchor) && !(other.features.Has(FeatureFrames) || other.features.Has(FeatureHybridVisual) && other.features.Has(FeatureRetainedExact)) || other.features.Has(FeatureAnchorSpans) && !other.features.Has(FeatureFrameAnchor) || other.features&(FeatureRegionVisual|FeatureRetainedExact) != 0 && !other.features.Has(FeatureHybridVisual) || (other.features.Has(FeatureHybridVisual) && other.features&(FeatureFrames|FeatureNativeVideo) != 0) || other.features&^n.features != 0 || other.pixels > n.pixels || other.limit > n.limit || other.features == 0 {
		return nil, ErrProtocol
	}
	if other.features&(FeatureScrollPixels|FeatureScrollWheel120) != 0 && !other.features.Has(FeatureInput) {
		return nil, ErrProtocol
	}
	if other.features&(FeatureVisualFeedback|FeatureRepairChunks) != 0 && !other.features.Has(FeatureHybridVisual) {
		return nil, ErrProtocol
	}
	if other.features.Has(FeaturePictureLane) && other.features&(FeatureFrames|FeatureHybridVisual|FeatureNativeVideo) == 0 {
		return nil, ErrProtocol
	}
	if other.features.Has(FeatureExtendedPictureCredit) && (other.features&(FeatureFrames|FeatureHybridVisual|FeatureNativeVideo) == 0) {
		return nil, ErrProtocol
	}
	var pictureSW *stream
	var token [laneNonceBytes]byte
	if other.features.Has(FeaturePreviewLane) && !other.features.Has(FeatureHybridVisual|FeatureVisualRaster|FeatureRetainedExact) {
		return nil, ErrProtocol
	}
	if other.features.Has(FeaturePictureLane) {
		pictureSW = &stream{ReadWriteCloser: lanes.Picture, limit: MaxControlBytes}
	} else {
		owned.closePicture()
	}
	if pictureSW != nil || other.features.Has(FeaturePreviewLane) {
		if token, e = bindClientPicture(sw, pictureSW); e != nil {
			return nil, e
		}
	}
	if pictureSW != nil {
		pictureSW.limit = other.limit
	}
	var preview *previewReceiver
	if other.features.Has(FeaturePreviewLane) {
		preview = newPreviewReceiver()
	} else {
		owned.closePreview()
	}
	sw.limit = other.limit
	timer.Stop()
	c := &Client{preview: preview, pictureSW: pictureSW, closeLanes: owned.close, sw: sw, n: other, ctx: ctx, cancel: cancel, stop: stop, done: make(chan struct{}), pending: make(map[uint32]pendingCall), pendingSlots: make(chan struct{}, maxPendingCalls), inputErrors: make(chan error, maxPendingCalls), inputErrorHandler: cfg.InputErrorHandler, decoder: FrameDecoder{MaxPixels: other.pixels, MaxPayload: other.limit, EnableGradient: other.features.Has(FeatureFrameGradient), EnableCopy: other.features.Has(FeatureFrameCopy), EnableFill: other.features.Has(FeatureFrameFill), EnableSparse: other.features.Has(FeatureFrameSparse), EnableSparseRuns: other.features.Has(FeatureSparseRuns), EnablePalette: other.features.Has(FeatureFramePalette), EnableRankPalette: other.features.Has(FeatureRankPalette), EnableAnchor: other.features.Has(FeatureFrameAnchor), EnableTextAtlas: other.features.Has(FeatureTextAtlas), EnableResidualANS: other.features.Has(FeatureResidualANS), EnableTemporalANS: other.features.Has(FeatureTemporalANS), EnableAnchorSpans: other.features.Has(FeatureAnchorSpans), borrowed: cfg.BorrowFrameBuffers}, clipboardUpdates: make(chan uint64, 1), cursorUpdates: make(chan struct{}, 1)}
	window := pictureWindow
	if other.features.Has(FeatureExtendedPictureCredit) {
		window = min(cfg.PictureWindow, pictureCreditLimit(other))
	}
	c.pictureReplies = make([]chan message, window)
	c.pictureCredit.Store(int32(window))
	if window > pictureWindow && cfg.PictureBytesTarget > 0 {
		c.pictureBytesTarget = cfg.PictureBytesTarget
		c.pictureCredit.Store(pictureWindow)
	}
	if c.preview != nil {
		c.previewACKReady = make(chan struct{}, 1)
	}
	if other.features.Has(FeatureVisualFeedback) {
		c.feedback = newClientFeedback()
	}
	if c.preview != nil || c.feedback != nil {
		go c.visualSignalsLoop()
	}
	ok = true
	go c.readLoop(c.sw, false)
	if c.pictureSW != nil {
		go c.readLoop(c.pictureSW, true)
	}
	if c.preview != nil {
		go c.preview.read(ctx, lanes.Preview, token)
	}
	return c, nil
}
func (c *Client) Features() Features { return c.n.features }

// PictureWindow returns the negotiated local reliable visual credit limit.
func (c *Client) PictureWindow() int { return len(c.pictureReplies) }

// PictureCredit is the effective refill limit. In a hybrid session the SDK
// can temporarily trim a stale receive queue below the host-configured ceiling.
func (c *Client) PictureCredit() int { return c.feedback.limit(int(c.pictureCredit.Load())) }

// SetPictureCredit changes the host ceiling; automatic receiver feedback can
// temporarily reduce the effective credit. Already-issued predictive or exact
// replies are always drained in order.
func (c *Client) SetPictureCredit(n int) error {
	if n < 1 || n > c.PictureWindow() {
		return fmt.Errorf("session: picture credit out of negotiated range")
	}
	c.pictureCredit.Store(int32(n))
	return nil
}
func (c *Client) readLoop(sw *stream, picture bool) {
	if !picture {
		defer close(c.inputErrors)
	}
	defer c.finish(ErrClosed)
	for {
		m, e := sw.read(false)
		if e != nil {
			c.finish(e)
			return
		}
		if !picture && m.k == clipboardChanged && m.id == 0 && len(m.body) == 8 && c.n.features.Has(FeatureClipboard) {
			v := binary.BigEndian.Uint64(m.body)
			select {
			case <-c.clipboardUpdates:
			default:
			}
			select {
			case c.clipboardUpdates <- v:
			default:
			}
			continue
		}
		if !picture && m.k == cursorChanged && m.id == 0 && len(m.body) == 0 && c.n.features.Has(FeatureCursor) {
			select {
			case c.cursorUpdates <- struct{}{}:
			default:
			}
			continue
		}
		if (m.k != answer && m.k != failure) || m.id == 0 {
			c.finish(protocolError("viewer.reply_kind kind=%d id=%d", m.k, m.id))
			return
		}
		c.mu.Lock()
		pending, ok := c.pending[m.id]
		if ok && pending.picture == picture {
			delete(c.pending, m.id)
		}
		c.mu.Unlock()
		if !ok || pending.picture != picture {
			c.finish(protocolError("viewer.reply_pending id=%d kind=%d", m.id, m.k))
			return
		}
		if pending.reply != nil {
			if pending.visual && m.k == answer {
				m.receivedAt = time.Now()
			}
			if c.preview != nil && pending.visual && m.k == answer {
				if len(m.body) <= previewReliableHeader {
					c.finish(protocolError("viewer.preview_reply_length id=%d length=%d", m.id, len(m.body)))
					return
				}
				received, expected := binary.BigEndian.Uint64(m.body), c.previewReplyID.Load()+1
				if received != expected {
					c.finish(protocolError("viewer.preview_reply_id expected=%d received=%d", expected, received))
					return
				}
				c.previewReplyID.Store(received)
				select {
				case c.previewACKReady <- struct{}{}:
				default:
				}
			}
			pending.reply <- m
		} else if m.k == failure {
			err := c.parseFailure(m.body)
			if errors.Is(err, ErrProtocol) {
				return
			}
			if c.inputErrorHandler != nil {
				c.inputErrorHandler(err)
			} else {
				select {
				case c.inputErrors <- err:
				default:
					c.finish(fmt.Errorf("session: input errors not consumed: %w", err))
					return
				}
			}
		} else if len(m.body) != 0 {
			c.finish(protocolError("viewer.input_reply_length id=%d length=%d", m.id, len(m.body)))
			return
		}
		<-c.pendingSlots
	}
}

// The visual signal loop owns asynchronous acknowledgements and feedback.
// Sharing one writer avoids competing feedback producers and prioritizes
// receipt ACKs that release reliable/preview progress.
func (c *Client) visualSignalsLoop() {
	var feedbackWake <-chan struct{}
	if c.feedback != nil {
		feedbackWake = c.feedback.wake
	}
	var sent [3]uint32
	for {
		select {
		case <-c.done:
			return
		case <-c.previewACKReady:
		case <-feedbackWake:
		}
		if c.preview != nil {
			if err := c.flushVisualACKs(); err != nil {
				c.finish(err)
				return
			}
		}
		if c.feedback != nil {
			if err := c.flushFeedback(&sent); err != nil {
				c.finish(err)
				return
			}
		}
	}
}

func (c *Client) flushVisualACKs() error {
	c.previewACKMu.Lock()
	defer c.previewACKMu.Unlock()
	var body [8]byte
	for through := c.previewReplyID.Load(); c.previewACKSent < through; c.previewACKSent++ {
		binary.BigEndian.PutUint64(body[:], c.previewACKSent+1)
		if err := c.sw.send(ackVisual, 0, body[:]); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) finish(e error) {
	c.once.Do(func() {
		c.mu.Lock()
		c.err = e
		c.mu.Unlock()
		c.cancel()
		c.stop()
		c.closeLanes()
		close(c.done)
	})
}
func (c *Client) Close() error { c.finish(ErrClosed); return nil }

// beginCall reserves shared credit, registers the reply and writes the request.
// A nil reply channel marks input whose remote failure is reported separately.
func (c *Client) beginCall(ctx context.Context, f Features, k kind, payload []byte, reply chan message) error {
	if !c.n.features.Has(f) {
		return ErrUnsupported
	}
	if len(payload) > c.n.limit {
		return fmt.Errorf("session: request exceeds negotiated message limit")
	}
	select {
	case c.pendingSlots <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	case <-c.done:
		return c.Err()
	}
	c.mu.Lock()
	if c.err != nil {
		err := c.err
		c.mu.Unlock()
		<-c.pendingSlots
		return err
	}
	if err := ctx.Err(); err != nil {
		c.mu.Unlock()
		<-c.pendingSlots
		return err
	}
	c.id++
	if c.id == 0 {
		c.mu.Unlock()
		<-c.pendingSlots
		err := protocolError("viewer.request_id_overflow")
		c.finish(err)
		return err
	}
	id := c.id
	c.pending[id] = pendingCall{reply: reply, picture: c.pictureSW != nil && isPictureRequest(k), visual: k == getVisual}
	c.mu.Unlock()
	stop := context.AfterFunc(ctx, func() { c.finish(ctx.Err()) })
	defer stop()
	// Refill cannot overtake ACKs for the replies it replaces.
	if k == getVisual && c.preview != nil {
		if err := c.flushVisualACKs(); err != nil {
			c.finish(err)
			return err
		}
	}
	if err := c.sw.send(k, id, payload); err != nil {
		c.finish(err)
		return err
	}
	return nil
}

func (c *Client) parseFailure(body []byte) error {
	var err remoteFailure
	if json.Unmarshal(body, &err) != nil {
		err := protocolError("viewer.failure_body length=%d", len(body))
		c.finish(err)
		return err
	}
	return &err
}

// Awaiting a sent request retains the existing cancellation behavior: end
// the session so an abandoned operation cannot be mistaken for a later one.
func (c *Client) awaitReply(ctx context.Context, reply <-chan message) ([]byte, error) {
	select {
	case m := <-reply:
		if m.k == failure {
			return nil, c.parseFailure(m.body)
		}
		return m.body, nil
	case <-ctx.Done():
		c.finish(ctx.Err())
		return nil, ctx.Err()
	case <-c.done:
		return nil, c.Err()
	}
}

func (c *Client) call(ctx context.Context, f Features, k kind, payload []byte) ([]byte, error) {
	reply := make(chan message, 1)
	if err := c.beginCall(ctx, f, k, payload, reply); err != nil {
		return nil, err
	}
	return c.awaitReply(ctx, reply)
}

// fillPictures runs under visualMu; it never consumes a reliable reply.
func (c *Client) fillPictures(ctx context.Context, f Features, k kind) error {
	if c.pictureKind != 0 && c.pictureKind != k {
		return ErrUnsupported
	}
	credit := c.PictureCredit()
	for i, reply := range c.pictureReplies {
		if i >= credit {
			break
		}
		if reply != nil {
			continue
		}
		reply = make(chan message, 1)
		if err := c.beginCall(ctx, f, k, nil, reply); err != nil {
			return err
		}
		c.pictureKind = k
		c.pictureReplies[i] = reply
	}
	return nil
}

func (c *Client) consumePicture(m message) ([]byte, error) {
	copy(c.pictureReplies, c.pictureReplies[1:])
	c.pictureReplies[len(c.pictureReplies)-1] = nil
	if m.k == failure {
		return nil, c.parseFailure(m.body)
	}
	c.visualDelivery = message{id: m.id, receivedAt: m.receivedAt, dequeuedAt: time.Now()}
	c.observePictureSize(len(m.body))
	return m.body, nil
}

func (c *Client) nextPicture(ctx context.Context, f Features, k kind) ([]byte, error) {
	if err := c.fillPictures(ctx, f, k); err != nil {
		return nil, err
	}
	select {
	case m := <-c.pictureReplies[0]:
		return c.consumePicture(m)
	case <-ctx.Done():
		c.finish(ctx.Err())
		return nil, ctx.Err()
	case <-c.done:
		return nil, c.Err()
	}
}

func (c *Client) observePictureSize(size int) {
	if c.pictureBytesTarget > 0 {
		if c.pictureSamples > 0 {
			c.pictureSizes[(c.pictureSamples-1)%uint64(len(c.pictureSizes))] = size
			total := 0
			for _, size := range c.pictureSizes {
				total += size
			}
			// Exclude the initial full picture when estimating incremental sizes.
			average := float64(total) / float64(min(c.pictureSamples, uint64(len(c.pictureSizes))))
			credit := int(min(float64(c.PictureWindow()), float64(c.pictureBytesTarget)/max(1, average)))
			_ = c.SetPictureCredit(max(pictureWindow, min(c.PictureWindow(), credit)))
		}
		c.pictureSamples++
	}
}

func (c *Client) jsonCall(ctx context.Context, f Features, k kind, v, out any) error {
	var b []byte
	var e error
	if v != nil {
		b, e = jsonBody(v)
		if e != nil {
			return e
		}
	}
	b, e = c.call(ctx, f, k, b)
	if e != nil {
		return e
	}
	if out == nil {
		if len(b) != 0 {
			return ErrProtocol
		}
		return nil
	}
	return parseJSON(b, out)
}

// NextFrame requests one lossless update. Returned pixels are immutable and
// can be retained. No full-frame polling while a producer remains static.
func (c *Client) NextFrame(ctx context.Context) (frame.Frame, error) {
	c.visualMu.Lock()
	defer c.visualMu.Unlock()
	p, e := c.nextPicture(ctx, FeatureFrames, getFrame)
	if e != nil {
		return frame.Frame{}, e
	}
	f, e := c.decoder.Apply(p)
	if e != nil {
		c.finish(e)
		return frame.Frame{}, e
	}
	return f, nil
}

// VideoPacket is encoded H.264, not a serialized native handle. A GPUI or
// WASM host can use its own hardware decoder. Reset signifies a new context.
type VideoPacket struct {
	Size         image.Point
	Sequence     uint64
	Reset        bool
	AnnexB       []byte // specialized H264 packet only
	Codec        media.Codec
	Data, Config []byte
	PTS          int64
	TimeScale    uint32
	Keyframe     bool
}

func (p VideoPacket) Payload() []byte {
	if p.Data != nil {
		return p.Data
	}
	return p.AnnexB
}

func (c *Client) NextVideo(ctx context.Context) (VideoPacket, error) {
	c.visualMu.Lock()
	defer c.visualMu.Unlock()
	p, e := c.nextPicture(ctx, FeatureNativeVideo, getVideo)
	if e != nil {
		return VideoPacket{}, e
	}
	v, e := parseNegotiatedVideoPacket(p, c.n.pixels, c.videoSeq, negotiatedCodec(c.n.features))
	if e != nil {
		c.finish(e)
		return VideoPacket{}, e
	}
	if !c.videoClock.valid(v) {
		c.finish(ErrProtocol)
		return VideoPacket{}, ErrProtocol
	}
	c.videoClock.accept(v)
	c.videoSeq = v.Sequence
	return v, nil
}
func parseVideoPacket(p []byte, maxPixels int, prior uint64) (VideoPacket, error) {
	if len(p) < 21 || len(p)-20 > MaxVideoBytes || p[16] > 1 || p[17] != 0 || p[18] != 0 || p[19] != 0 {
		return VideoPacket{}, ErrProtocol
	}
	w, h := int(binary.BigEndian.Uint32(p)), int(binary.BigEndian.Uint32(p[4:]))
	seq := binary.BigEndian.Uint64(p[8:])
	if w <= 0 || h <= 0 || w > 65535 || h > 65535 || int64(w)*int64(h) > int64(maxPixels) || seq == 0 || (prior == 0 && p[16] == 0) || seq <= prior && p[16] == 0 {
		return VideoPacket{}, ErrProtocol
	}
	return VideoPacket{Size: image.Pt(w, h), Sequence: seq, Reset: p[16] != 0, AnnexB: p[20:], Codec: media.H264, Keyframe: p[16] != 0}, nil
}

// Input writes a key or pointer event. Remote refusals arrive on InputErrors.
func (c *Client) Input(ctx context.Context, e desktop.Event) error {
	if e.Kind == desktop.Scroll {
		if err := e.ValidateScroll(); err != nil {
			return err
		}
		if !c.ScrollCapabilities().Has(e.ScrollUnit) {
			return ErrUnsupported
		}
	} else if e.Kind != desktop.Key && e.Kind != desktop.Pointer {
		return ErrProtocol
	}
	payload, err := jsonBody(e)
	if err != nil {
		return err
	}
	return c.beginCall(ctx, FeatureInput, input, payload, nil)
}

// KeyPhysical writes a physical key event without waiting for its reply.
func (c *Client) KeyPhysical(ctx context.Context, usage desktop.KeyUsage, down bool) error {
	payload, err := jsonBody(PhysicalKey{usage, down})
	if err != nil {
		return err
	}
	return c.beginCall(ctx, FeaturePhysicalKeys, physicalKey, payload, nil)
}

// TypeText writes a text event without waiting for its reply.
func (c *Client) TypeText(ctx context.Context, text string) error {
	if !validText([]byte(text)) {
		return ErrProtocol
	}
	return c.beginCall(ctx, FeatureTypeText, typeText, []byte(text), nil)
}

// InputErrors delivers remote input failures unless InputErrorHandler is supplied. Drain it to keep the session
// open; the client closes the session if more than 32 failures go unread.
func (c *Client) InputErrors() <-chan error { return c.inputErrors }

func (c *Client) ClipboardUpdates() <-chan uint64 { return c.clipboardUpdates }
func (c *Client) CursorUpdates() <-chan struct{}  { return c.cursorUpdates }

// Done closes on connection termination; event notification channels are
// intentionally bounded latest-state channels and remain readable until Done.
func (c *Client) Done() <-chan struct{} { return c.done }

// Err returns the terminal error once Done is closed, or nil while connected.
func (c *Client) Err() error {
	select {
	case <-c.done:
		return c.err
	default:
		return nil
	}
}

func (c *Client) Clipboard(ctx context.Context) (desktop.ClipboardSnapshot, error) {
	p, e := c.call(ctx, FeatureClipboard, getClipboard, nil)
	if e != nil {
		return desktop.ClipboardSnapshot{}, e
	}
	return parseClipboard(p)
}
func (c *Client) SetClipboard(ctx context.Context, v desktop.ClipboardContent) error {
	b, e := clipboardBody(desktop.ClipboardSnapshot{Content: v})
	if e != nil {
		return e
	}
	_, e = c.call(ctx, FeatureClipboard, setClipboard, b)
	return e
}
func (c *Client) Cursor(ctx context.Context) (desktop.Cursor, error) {
	p, e := c.call(ctx, FeatureCursor, getCursor, nil)
	if e != nil {
		return desktop.Cursor{}, e
	}
	return parseCursor(p)
}

// ResizeDesktop requests a new pixel size for the capture source without
// selecting a display or native display mode.
func (c *Client) ResizeDesktop(ctx context.Context, size image.Point) error {
	if size.X <= 0 || size.Y <= 0 || size.X > 65535 || size.Y > 65535 {
		return ErrProtocol
	}
	var request [4]byte
	binary.BigEndian.PutUint16(request[:2], uint16(size.X))
	binary.BigEndian.PutUint16(request[2:], uint16(size.Y))
	reply, err := c.call(ctx, FeatureResize, resizeDesktop, request[:])
	if err != nil {
		return err
	}
	if len(reply) != 0 {
		return ErrProtocol
	}
	return nil
}

// SetOutputSize changes the next transmitted presentation, not the display.
// Each zero maximum dimension is unlimited. Percent must be 1–100.
func (c *Client) SetOutputSize(ctx context.Context, percent int, maxSize image.Point) error {
	if percent < 1 || percent > 100 || maxSize.X < 0 || maxSize.Y < 0 || maxSize.X > 65535 || maxSize.Y > 65535 {
		return ErrProtocol
	}
	var request [5]byte
	request[0] = byte(percent)
	binary.BigEndian.PutUint16(request[1:3], uint16(maxSize.X))
	binary.BigEndian.PutUint16(request[3:], uint16(maxSize.Y))
	_, err := c.call(ctx, FeatureOutputSize, setOutputSize, request[:])
	return err
}

// SetColorDepth requests a color depth for the transmitted view.
func (c *Client) SetColorDepth(ctx context.Context, depth frame.ColorDepth) error {
	if !depth.Valid() {
		return ErrProtocol
	}
	_, err := c.call(ctx, FeatureColorDepth, setColorDepth, []byte{byte(depth)})
	return err
}

// SetVisualPaused stops or resumes hybrid visuals without closing the connection.
// On resume, wait for a reliable VisualUpdate whose ResumeID matches the reply
// before accepting input for the displayed picture. Continue consuming visuals
// in order, including pictures that were already in flight when paused.
func (c *Client) SetVisualPaused(ctx context.Context, paused bool) (uint32, error) {
	var state byte
	if paused {
		state = 1
	}
	response, err := c.call(ctx, FeatureVisualPause, setVisualPaused, []byte{state})
	if err != nil {
		return 0, err
	}
	if len(response) != 4 {
		return 0, ErrProtocol
	}
	return binary.BigEndian.Uint32(response), nil
}

// SetPictureLatency changes the peer's picture latency objective. Zero
// disables it, and nonzero targets must be between 25 ms and 2 s.
func (c *Client) SetPictureLatency(ctx context.Context, target time.Duration) error {
	if !validPictureLatency(target) {
		return ErrProtocol
	}
	var request [8]byte
	binary.BigEndian.PutUint64(request[:], uint64(target))
	_, err := c.call(ctx, FeaturePictureLatency, setPictureLatency, request[:])
	return err
}

func (c *Client) ListDisplays(ctx context.Context) ([]desktop.Display, error) {
	var d []desktop.Display
	e := c.jsonCall(ctx, FeatureDisplays, listDisplays, nil, &d)
	return d, e
}
func (c *Client) DisplayModes(ctx context.Context, displayID string) ([]desktop.DisplayMode, error) {
	var m []desktop.DisplayMode
	e := c.jsonCall(ctx, FeatureDisplays, displayModes, displayID, &m)
	return m, e
}
func (c *Client) SetDisplayMode(ctx context.Context, displayID, modeID string) error {
	return c.jsonCall(ctx, FeatureDisplayManagement, setDisplayMode, modeRequest{displayID, modeID}, nil)
}
func (c *Client) SwitchDisplay(ctx context.Context, displayID string) error {
	return c.jsonCall(ctx, FeatureDisplayManagement, switchDisplay, displayID, nil)
}

func (c *Client) ScrollCapabilities() desktop.ScrollUnit {
	return scrollUnits(c.Features())
}
