// Package host is an event-driven direct go-desktop Session adapter for
// foreign runtimes. It uses transport/queue, not the RFB host or RFB wire.
package host

import (
	"bytes"
	"context"
	"errors"
	"image"
	"io"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/errcode"
	"github.com/VaalaCat/go-desktop/internal/hostwake"
	"github.com/VaalaCat/go-desktop/media"
	native "github.com/VaalaCat/go-desktop/protocol/session"
	"github.com/VaalaCat/go-desktop/transport/queue"
)

type Status uint8

const (
	Connecting Status = iota + 1
	Ready
	Closed
	Failed
)

var ErrClosed = errcode.New("closed", "session host: closed or unavailable")

type Options struct {
	Cursor, Clipboard, Input    bool
	ScrollUnits                 desktop.ScrollUnit // server host-declared precise units
	AllowJPEG, Displays, Resize bool
	HandshakeTimeout            time.Duration
	// Optional independent host-owned reliable picture queue and best-effort
	// raster preview queue. Zero keeps the original single-stream behavior.
	PictureCapacity, PreviewCapacity int
	// Optional reliable-lane credit ceiling and max message size.
	PictureWindow, MaxPayload int
	PictureBytesTarget        int
	// Optional color depth applied before the host requests its first picture.
	InitialColorDepth frame.ColorDepth
	Preview           native.PreviewConfig
	// Explicit peer extension offers for client mode; host-owned endpoints for server mode.
	Files, Semantic, SemanticActions        bool
	VirtualOutputs, VirtualOutputManagement bool
	VirtualOutputEndpoint                   desktop.VirtualOutputManager
	FileClipboard                           *native.FileClipboard
	SemanticEndpoint                        *native.SemanticEndpoint
	// VideoCodecs explicitly enables multi-codec negotiation on video,
	// hybrid or region clients. Empty preserves the original H.264 offer.
	// The list offers a set; the server chooses its preferred mutual codec.
	VideoCodecs []media.Codec
	// RasterAfterVideo opts in when the host draws video before the next raster update.
	RasterAfterVideo bool
}

func validateCodecs(codecs []media.Codec) error {
	seen := map[media.Codec]bool{}
	for _, c := range codecs {
		switch c {
		case media.H264, media.H265, media.AV1, media.VP8, media.VP9:
		default:
			return native.ErrUnsupported
		}
		if seen[c] {
			return native.ErrProtocol
		}
		seen[c] = true
	}
	return nil
}
func (s *Session) MultiCodec() bool { return len(s.opt.VideoCodecs) > 0 }

type FrameInfo struct {
	Width, Height, Stride int
	Sequence              uint64
}
type Session struct {
	stream             *queue.Stream
	change             *hostwake.Change
	picture            *queue.Stream
	preview            *queue.Datagrams
	cancel             context.CancelFunc
	done               <-chan struct{}
	mu                 sync.Mutex
	status             Status
	err                error
	source             *source
	client             *native.Client
	opt                Options
	frameInfo          FrameInfo
	operationErrors    []error
	cursor             desktop.Cursor
	cursorReady        bool
	clipboard          desktop.ClipboardSnapshot
	commands           chan InputEvent
	commandBytes       int
	maxPixels          int
	videoOnly          bool
	visual             native.VisualUpdate
	lastVisualDelivery uint32
	videoPacket        native.VideoPacket
	visualConsumed     chan struct{}
	extensionPending   bool
	extensionResult    *ExtensionResult
}

func newSession(capacity, max int, trusted bool, opt Options) (*Session, context.Context, error) {
	if !trusted {
		return nil, nil, native.ErrUntrusted
	}
	if err := validateCodecs(opt.VideoCodecs); err != nil {
		return nil, nil, err
	}
	opt.VideoCodecs = append([]media.Codec(nil), opt.VideoCodecs...)
	if max <= 0 {
		max = frame.DefaultMaxPixels
	}
	if max > frame.DefaultMaxPixels {
		return nil, nil, errors.New("session host: excessive pixel limit")
	}
	q, e := queue.New(capacity)
	if e != nil {
		return nil, nil, e
	}
	var picture *queue.Stream
	var preview *queue.Datagrams
	if opt.PictureCapacity != 0 {
		picture, e = queue.New(opt.PictureCapacity)
		if e != nil {
			q.Close()
			return nil, nil, e
		}
	}
	if opt.PreviewCapacity != 0 {
		if !opt.AllowJPEG {
			q.Close()
			if picture != nil {
				picture.Close()
			}
			return nil, nil, native.ErrUnsupported
		}
		preview, e = queue.NewDatagrams(opt.PreviewCapacity)
		if e != nil {
			q.Close()
			if picture != nil {
				picture.Close()
			}
			return nil, nil, e
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	change := hostwake.New()
	q.SetHostWake(change.Wake())
	if picture != nil {
		picture.SetHostWake(change.Wake())
	}
	if preview != nil {
		preview.SetHostWake(change.Wake())
	}
	return &Session{stream: q, change: change, picture: picture, preview: preview, cancel: cancel, done: ctx.Done(), status: Connecting, opt: opt, commands: make(chan InputEvent, 128), maxPixels: max}, ctx, nil
}

// OnChange registers the callback for coalesced host-visible updates. Nil unregisters it.
// Registration schedules an initial call. Callbacks run serially and may
// re-enter Session methods. Unregistration does not wait for an in-flight call.
func (s *Session) OnChange(fn func()) { s.change.OnChange(fn) }

func NewClient(capacity, max int, trusted bool, opt Options) (*Session, error) {
	return newClient(capacity, max, trusted, opt, clientExact)
}

// NewVideoClient selects encoded H.264 packets rather than CPU frames.
// The caller owns decoding and rendering. Exactly one packet is retained
// until it is consumed, preserving inter-frame dependencies and backpressure.
func NewVideoClient(capacity, max int, trusted bool, opt Options) (*Session, error) {
	return newClient(capacity, max, trusted, opt, clientVideo)
}

// NewHybridClient requests a unified lossless/H264 stream and tolerates
// legacy exact peers. Consuming an update refills the two-request window.
func NewHybridClient(capacity, max int, trusted bool, opt Options) (*Session, error) {
	return newClient(capacity, max, trusted, opt, clientHybrid)
}

// NewRegionClient adds optional simultaneous exact desktop and H264 ROI.
// Older hybrid and exact peers continue to work.
func NewRegionClient(capacity, max int, trusted bool, opt Options) (*Session, error) {
	return newClient(capacity, max, trusted, opt, clientRegion)
}

type clientMode uint8

const (
	clientExact clientMode = iota
	clientVideo
	clientHybrid
	clientRegion
)

func newClient(capacity, max int, trusted bool, opt Options, mode clientMode) (*Session, error) {
	if opt.InitialColorDepth != 0 && !opt.InitialColorDepth.Valid() {
		return nil, native.ErrProtocol
	}
	if mode == clientExact && len(opt.VideoCodecs) > 0 || opt.PreviewCapacity != 0 && mode != clientHybrid && mode != clientRegion {
		return nil, native.ErrUnsupported
	}
	s, ctx, e := newSession(capacity, max, trusted, opt)
	if e != nil {
		return nil, e
	}
	features := native.FeatureFrames | native.FeatureOutputSize | native.FeatureColorDepth
	video := mode == clientVideo
	if mode == clientHybrid || mode == clientRegion {
		features |= native.FeatureHybridVisual | native.FeatureVisualPause
		if mode == clientRegion {
			features |= native.FeatureRegionVisual
		}
	}
	if video {
		features = native.FeatureNativeVideo
		s.videoOnly = true
	}
	s.visualConsumed = make(chan struct{}, 1)
	if opt.AllowJPEG && (mode == clientHybrid || mode == clientRegion) {
		features |= native.FeatureVisualRaster | native.FeaturePictureLatency
		if opt.RasterAfterVideo {
			features |= native.FeatureRasterAfterVideo
		}
	}
	if opt.Displays {
		features |= native.FeatureDisplays | native.FeatureDisplayManagement
	}
	if opt.Resize {
		features |= native.FeatureResize
	}
	if opt.Input {
		features |= native.FeatureInput | native.FeaturePhysicalKeys | native.FeatureTypeText | native.FeatureTouch | native.FeaturePen
	}
	if opt.Clipboard {
		features |= native.FeatureClipboard
	}
	if opt.Cursor {
		features |= native.FeatureCursor
	}
	if opt.Files {
		features |= native.FeatureFileClipboard
	}
	if opt.Semantic {
		features |= native.FeatureSemantic
	}
	if opt.SemanticActions {
		features |= native.FeatureSemantic | native.FeatureSemanticActions
	}
	if opt.VirtualOutputs {
		features |= native.FeatureVirtualOutputs
	}
	if opt.VirtualOutputManagement {
		features |= native.FeatureVirtualOutputs | native.FeatureVirtualOutputManagement
	}
	go func() {
		c, e := native.ConnectLanes(ctx, s.lanes(), native.ClientConfig{TrustedStream: true, Requested: features, MaxPixels: max, MaxPayload: opt.MaxPayload, PictureWindow: opt.PictureWindow, PictureBytesTarget: opt.PictureBytesTarget, VideoCodecs: s.opt.VideoCodecs, HandshakeTimeout: opt.HandshakeTimeout, InputErrorHandler: s.recordOperationError})
		if e != nil {
			s.finish(e)
			return
		}
		defer c.Close()
		if (video && !c.Features().Has(native.FeatureNativeVideo)) || (!video && c.Features()&(native.FeatureHybridVisual|native.FeatureFrames) == 0) {
			s.finish(native.ErrUnsupported)
			return
		}
		if depth := opt.InitialColorDepth; depth != 0 && depth != frame.ColorDepthOriginal && c.Features().Has(native.FeatureColorDepth) {
			timeout := opt.HandshakeTimeout
			if timeout <= 0 {
				timeout = 10 * time.Second
			}
			setup, cancel := context.WithTimeout(ctx, timeout)
			err := c.SetColorDepth(setup, depth)
			cancel()
			if err != nil {
				s.finish(err)
				return
			}
		}
		s.mu.Lock()
		if s.status != Connecting {
			s.mu.Unlock()
			return
		}
		s.client = c
		s.status = Ready
		s.mu.Unlock()
		hostwake.Signal(s.change.Wake())
		go s.commandLoop(ctx, c)
		if c.Features().Has(native.FeatureClipboard) {
			go s.clipboardLoop(ctx, c)
		}
		if c.Features().Has(native.FeatureCursor) {
			go s.cursorLoop(ctx, c)
		}
		if video {
			s.videoLoop(ctx, c)
			return
		}
		s.visualLoop(ctx, c)
	}()
	return s, nil
}
func NewServer(capacity, max, w, h int, trusted bool, opt Options) (*Session, error) {
	if len(opt.VideoCodecs) > 0 {
		return nil, native.ErrUnsupported
	}
	s, ctx, e := newSession(capacity, max, trusted, opt)
	if e != nil {
		return nil, e
	}
	b, e := frame.New(w, h, s.maxPixels)
	if e != nil {
		s.Close()
		return nil, e
	}
	for i := 3; i < len(b.Pix); i += 4 {
		b.Pix[i] = 255
	}
	src := newSource(b, s.change.Wake())
	if opt.Input {
		src.scrollUnits = opt.ScrollUnits
	}
	s.source = src
	s.status = Ready
	var provider desktop.Source = src
	if opt.Cursor {
		provider = cursorSource{src}
	}
	go func() {
		cfg := native.ServerConfig{TrustedStream: true, AllowInput: opt.Input, AllowClipboard: opt.Clipboard, Files: opt.FileClipboard, Semantic: opt.SemanticEndpoint, VirtualOutputs: opt.VirtualOutputEndpoint, AllowVirtualOutputManagement: opt.VirtualOutputManagement, MaxPixels: s.maxPixels, MaxPayload: opt.MaxPayload, Preview: opt.Preview}
		if opt.AllowJPEG {
			cfg.AllowJPEG = true
			cfg.Hybrid = &native.AdaptiveVideoPolicy{}
		}
		s.finish(native.NewServer(provider, cfg).ServeLanes(ctx, s.lanes()))
	}()
	return s, nil
}
func (s *Session) finish(e error) {
	defer s.change.Finish()
	s.mu.Lock()
	if s.status != Closed && s.status != Failed {
		if e != nil && !errors.Is(e, io.EOF) && !errors.Is(e, context.Canceled) && !errors.Is(e, native.ErrClosed) {
			s.status = Failed
			s.err = e
		} else {
			s.status = Closed
		}
	}
	s.visual = native.VisualUpdate{}
	s.videoPacket = native.VideoPacket{}
	s.extensionPending = false
	s.extensionResult = nil
	s.mu.Unlock()
	s.cancel()
	s.stream.Close()
	if s.picture != nil {
		s.picture.Close()
	}
	if s.preview != nil {
		s.preview.Close()
	}
	if s.source != nil {
		s.source.close()
	}
}
func (s *Session) Close() {
	s.change.Close()
	s.mu.Lock()
	s.status = Closed
	s.frameInfo = FrameInfo{}
	s.videoPacket = native.VideoPacket{}
	s.visual = native.VisualUpdate{}
	s.cursor = desktop.Cursor{}
	s.clipboard = desktop.ClipboardSnapshot{}
	s.mu.Unlock()
	s.finish(nil)
}
func (s *Session) Feed(b []byte) (int, error) { return s.stream.Feed(b) }
func (s *Session) Drain(b []byte) int         { return s.stream.Drain(b) }
func (s *Session) EndInput()                  { s.stream.EndInput() }
func (s *Session) State() (Status, queue.State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status, s.stream.StateSnapshot(), s.err
}
func (s *Session) FrameInfo() FrameInfo { s.mu.Lock(); defer s.mu.Unlock(); return s.frameInfo }
func info(f frame.Frame) FrameInfo {
	if f.Buffer == nil {
		return FrameInfo{}
	}
	return FrameInfo{f.Buffer.Width, f.Buffer.Height, f.Buffer.Stride, f.Sequence}
}
func (s *Session) CopyFrame(dst []byte) (FrameInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.frameInfo
	if s.status != Ready || s.client == nil || s.videoOnly {
		return i, ErrClosed
	}
	f := s.visual.Frame
	if s.visual.Mode != native.VisualLossless {
		return i, ErrVisualPending
	}
	if len(dst) < len(f.Buffer.Pix) {
		return i, io.ErrShortBuffer
	}
	copy(dst, f.Buffer.Pix)
	s.consumeVisualLocked()
	return i, nil
}
func (s *Session) PublishFrame(p []byte, w, h int) error {
	s.mu.Lock()
	src, st := s.source, s.status
	s.mu.Unlock()
	if src == nil || st != Ready {
		return ErrClosed
	}
	b, e := frame.New(w, h, s.maxPixels)
	if e != nil {
		return e
	}
	if len(p) != len(b.Pix) {
		return errors.New("session host: frame size mismatch")
	}
	copy(b.Pix, p)
	for i := 3; i < len(b.Pix); i += 4 {
		b.Pix[i] = 255
	}
	return src.publish(b)
}
func (s *Session) commandLoop(ctx context.Context, c *native.Client) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-s.commands:
			s.mu.Lock()
			s.commandBytes -= ev.size()
			s.mu.Unlock()
			hostwake.Signal(s.change.Wake())
			var e error
			switch ev.Kind {
			case PhysicalKey:
				e = c.KeyPhysical(ctx, desktop.KeyUsage(ev.Keysym), ev.Down)
			case Text:
				e = c.TypeText(ctx, ev.Text)
			case Touch:
				e = c.Touch(ctx, *ev.TouchFrame)
			case Pen:
				e = c.Pen(ctx, *ev.PenEvent)
			case desktop.Clipboard:
				e = c.SetClipboard(ctx, desktop.ClipboardContent{Text: ev.Text, PNG: ev.PNG})
				if ev.clipboardReply != nil {
					ev.clipboardReply <- e
					continue
				}
			default:
				e = c.Input(ctx, ev.Event)
			}
			if e != nil {
				if terminal := c.Err(); terminal != nil {
					s.finish(terminal)
					return
				}
				s.recordOperationError(e)
			}
		}
	}
}

const maxOperationErrors = 32

func (s *Session) recordOperationError(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status != Ready {
		return
	}
	hostwake.Signal(s.change.Wake())
	if len(s.operationErrors) == maxOperationErrors {
		copy(s.operationErrors, s.operationErrors[1:])
		s.operationErrors[maxOperationErrors-1] = err
		return
	}
	s.operationErrors = append(s.operationErrors, err)
}

// TakeOperationError consumes the oldest of the last 32 recoverable operation failures.
func (s *Session) TakeOperationError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.operationErrors) == 0 {
		return nil
	}
	err := s.operationErrors[0]
	n := copy(s.operationErrors, s.operationErrors[1:])
	s.operationErrors[n] = nil
	s.operationErrors = s.operationErrors[:n]
	return err
}

func (s *Session) sessionClient() (*native.Client, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status != Ready || s.client == nil {
		return nil, ErrClosed
	}
	return s.client, nil
}

// Features returns the negotiated Session features, or zero before negotiation.
func (s *Session) Features() native.Features {
	c, err := s.sessionClient()
	if err != nil {
		return 0
	}
	return c.Features()
}

func (s *Session) ListDisplays(ctx context.Context) ([]desktop.Display, error) {
	c, err := s.sessionClient()
	if err != nil {
		return nil, err
	}
	return c.ListDisplays(ctx)
}

func (s *Session) DisplayModes(ctx context.Context, id string) ([]desktop.DisplayMode, error) {
	c, err := s.sessionClient()
	if err != nil {
		return nil, err
	}
	return c.DisplayModes(ctx, id)
}

func (s *Session) SetDisplayMode(ctx context.Context, id, modeID string) error {
	c, err := s.sessionClient()
	if err != nil {
		return err
	}
	return c.SetDisplayMode(ctx, id, modeID)
}

func (s *Session) SwitchDisplay(ctx context.Context, id string) error {
	c, err := s.sessionClient()
	if err != nil {
		return err
	}
	return c.SwitchDisplay(ctx, id)
}

func (s *Session) ResizeDesktop(ctx context.Context, size image.Point) error {
	c, err := s.sessionClient()
	if err != nil {
		return err
	}
	return c.ResizeDesktop(ctx, size)
}

// SetOutputSize changes only the transmitted presentation on the connected peer.
func (s *Session) SetOutputSize(ctx context.Context, percent int, maxSize image.Point) error {
	c, err := s.sessionClient()
	if err != nil {
		return err
	}
	return c.SetOutputSize(ctx, percent, maxSize)
}

// SetColorDepth changes the transmitted color depth on the connected peer.
func (s *Session) SetColorDepth(ctx context.Context, depth frame.ColorDepth) error {
	c, err := s.sessionClient()
	if err != nil {
		return err
	}
	return c.SetColorDepth(ctx, depth)
}

// SetVisualPaused pauses reliable pictures and previews without disconnecting.
func (s *Session) SetVisualPaused(ctx context.Context, paused bool) (uint32, error) {
	c, err := s.sessionClient()
	if err != nil {
		return 0, err
	}
	return c.SetVisualPaused(ctx, paused)
}

// SetPictureLatency sets the picture latency objective on the connected peer.
func (s *Session) SetPictureLatency(ctx context.Context, target time.Duration) error {
	c, err := s.sessionClient()
	if err != nil {
		return err
	}
	return c.SetPictureLatency(ctx, target)
}

func (s *Session) SendInput(ev desktop.Event) error { return s.send(InputEvent{Event: ev}) }

// ScrollPrecise queues a two-axis scroll in a negotiated unit. Position and
// frameSize describe the displayed frame; dx and dy are not scaled with it.
// Only pixel scrolling supports the end flag. Query ScrollCapabilities first.
func (s *Session) ScrollPrecise(position, frameSize image.Point, unit desktop.ScrollUnit, dx, dy int32, end bool) error {
	ev := desktop.ScrollEvent(position, unit, dx, dy)
	ev.FrameSize, ev.ScrollEnd = frameSize, end
	return s.SendInput(ev)
}

func (s *Session) SendClipboard(v desktop.ClipboardContent) error {
	return s.queueClipboard(v, nil)
}

func (s *Session) queueClipboard(v desktop.ClipboardContent, reply chan error) error {
	if err := v.Validate(); err != nil {
		return err
	}
	return s.send(InputEvent{Event: desktop.Event{Kind: desktop.Clipboard, Text: v.Text}, PNG: bytes.Clone(v.PNG), clipboardReply: reply})
}

// SetClipboard queues the clipboard write in input order and waits for the remote reply.
func (s *Session) SetClipboard(v desktop.ClipboardContent) error {
	reply := make(chan error, 1)
	if err := s.queueClipboard(v, reply); err != nil {
		return err
	}
	select {
	case err := <-reply:
		return err
	case <-s.done:
		return ErrClosed
	}
}

func (s *Session) send(ev InputEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status != Ready || s.client == nil {
		return ErrClosed
	}
	var f native.Features
	switch ev.Kind {
	case desktop.Key:
		f = native.FeatureInput
	case desktop.Scroll:
		f = native.FeatureInput
		if err := ev.Event.ValidateScroll(); err != nil {
			return err
		}
		if !s.client.ScrollCapabilities().Has(ev.ScrollUnit) {
			return native.ErrUnsupported
		}
	case desktop.Pointer:
		f = native.FeatureInput
		if ev.Position.X < 0 || ev.Position.Y < 0 || ev.Position.X > 65535 || ev.Position.Y > 65535 {
			return native.ErrProtocol
		}
	case PhysicalKey:
		f = native.FeaturePhysicalKeys
		if ev.Keysym > 65535 {
			return native.ErrProtocol
		}
	case Text:
		f = native.FeatureTypeText
		if len(ev.Text) > native.MaxControlBytes || !utf8.ValidString(ev.Text) {
			return native.ErrProtocol
		}
	case Touch:
		f = native.FeatureTouch
		if ev.TouchFrame == nil {
			return desktop.ErrInvalidContact
		}
		if err := ev.TouchFrame.Validate(); err != nil {
			return err
		}
	case Pen:
		f = native.FeaturePen
		if ev.PenEvent == nil {
			return desktop.ErrInvalidContact
		}
		if err := ev.PenEvent.Validate(); err != nil {
			return err
		}
	case desktop.Clipboard:
		f = native.FeatureClipboard
		if len(ev.Text) > desktop.MaxClipboardBytes-len(ev.PNG) || !utf8.ValidString(ev.Text) {
			return desktop.ErrInvalidClipboard
		}
	default:
		return desktop.ErrUnsupportedInput
	}
	if !s.client.Features().Has(f) {
		return native.ErrUnsupported
	}
	if ev.size() > desktop.MaxClipboardBytes-s.commandBytes {
		return queue.ErrFull
	}
	select {
	case s.commands <- ev:
		s.commandBytes += ev.size()
		return nil
	default:
		return queue.ErrFull
	}
}
func (s *Session) SendPhysicalKey(usage desktop.KeyUsage, down bool) error {
	return s.SendInput(desktop.Event{Kind: PhysicalKey, Keysym: uint32(usage), Down: down})
}
func (s *Session) SendText(text string) error {
	return s.SendInput(desktop.Event{Kind: Text, Text: text})
}
func (s *Session) NextInput() (InputEvent, bool) {
	if s.source == nil {
		return InputEvent{}, false
	}
	s.source.mu.Lock()
	defer s.source.mu.Unlock()
	select {
	case e := <-s.source.events:
		s.source.eventBytes -= e.size()
		return e, true
	default:
		return InputEvent{}, false
	}
}

func (s *Session) clipboardLoop(ctx context.Context, c *native.Client) {
	for {
		v, err := c.Clipboard(ctx)
		if err != nil {
			if terminal := c.Err(); terminal != nil {
				s.finish(terminal)
				return
			}
			s.recordOperationError(err)
		} else {
			s.mu.Lock()
			if s.status == Ready {
				s.clipboard = v
				hostwake.Signal(s.change.Wake())
			}
			s.mu.Unlock()
		}
		select {
		case <-ctx.Done():
			return
		case <-c.Done():
			s.finish(c.Err())
			return
		case <-c.ClipboardUpdates():
		}
	}
}
func (s *Session) cursorLoop(ctx context.Context, c *native.Client) {
	for {
		v, err := c.Cursor(ctx)
		if err != nil {
			if terminal := c.Err(); terminal != nil {
				s.finish(terminal)
				return
			}
			s.recordOperationError(err)
		} else {
			s.mu.Lock()
			if s.status == Ready {
				s.cursor = v
				s.cursorReady = true
				hostwake.Signal(s.change.Wake())
			}
			s.mu.Unlock()
		}
		select {
		case <-ctx.Done():
			return
		case <-c.Done():
			s.finish(c.Err())
			return
		case <-c.CursorUpdates():
		}
	}
}
func (s *Session) Cursor() (desktop.Cursor, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cursor, s.status == Ready && s.cursorReady
}
func (s *Session) Clipboard() (desktop.ClipboardSnapshot, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return desktop.ClipboardSnapshot{Sequence: s.clipboard.Sequence, Content: s.clipboard.Content.Clone()}, s.status == Ready && s.clipboard.Sequence != 0
}
func (s *Session) PublishClipboard(text string) error {
	return s.PublishClipboardContent(desktop.ClipboardContent{Text: text})
}
func (s *Session) PublishClipboardContent(v desktop.ClipboardContent) error {
	if !s.opt.Clipboard || s.source == nil {
		return desktop.ErrUnsupportedClipboard
	}
	if e := v.Validate(); e != nil {
		return e
	}
	d := s.source
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return ErrClosed
	}
	if d.clipboard.Sequence != 0 && d.clipboard.Content.Text == v.Text && bytes.Equal(d.clipboard.Content.PNG, v.PNG) {
		return nil
	}
	d.clipboard.Sequence++
	d.clipboard.Content = v.Clone()
	close(d.clipboardChanged)
	d.clipboardChanged = make(chan struct{})
	return nil
}
func (s *Session) PublishCursor(p []byte, w, h, x, y, hx, hy int, visible bool) error {
	if !s.opt.Cursor || s.source == nil {
		return desktop.ErrCursorUnavailable
	}
	d := s.source
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return ErrClosed
	}
	v := d.cursor
	v.Position = image.Pt(x, y)
	v.Visible = visible
	if !visible {
		if v.Shape != nil {
			v.ShapeID++
		}
		v.Shape = nil
		v.Hotspot = image.Point{}
	} else if len(p) != 0 {
		if w <= 0 || h <= 0 || w > desktop.MaxCursorDimension || h > desktop.MaxCursorDimension || len(p) != w*h*4 {
			return desktop.ErrCursorUnavailable
		}
		v.Shape = image.NewNRGBA(image.Rect(0, 0, w, h))
		copy(v.Shape.Pix, p)
		v.Hotspot = image.Pt(hx, hy)
		v.ShapeID++
	}
	if e := v.Validate(); e != nil {
		return e
	}
	if v != d.cursor {
		d.cursor = v
		close(d.cursorChanged)
		d.cursorChanged = make(chan struct{})
	}
	return nil
}

// SetPictureCredit tunes the ready client's visual refill limit. It does not
// alter the transport queue capacities or drop already-buffered visual data.
func (s *Session) SetPictureCredit(n int) error {
	s.mu.Lock()
	c, ready := s.client, s.status == Ready
	s.mu.Unlock()
	if !ready || c == nil {
		return ErrClosed
	}
	return c.SetPictureCredit(n)
}

func (s *Session) ScrollCapabilities() desktop.ScrollUnit {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status != Ready || s.client == nil {
		return 0
	}
	return s.client.ScrollCapabilities()
}
