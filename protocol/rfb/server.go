package rfb

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"sync"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/rfb/internal/wire"
)

// Server shares one capture source, but each connection has its own pixel
// format, update requests, and baseline. No listener or platform is hardcoded.
type Server struct {
	desktopResizeMu    sync.Mutex
	desktopResizePeers map[*desktopResizePeer]bool
	source             desktop.Source
	cfg                ServerConfig
	limits             Limits
	controller         sync.Mutex
	slots              chan struct{}
}

func NewServer(source desktop.Source, cfg ServerConfig) *Server {
	if cfg.Name == "" {
		cfg.Name = "go-desktop P0"
	}
	if cfg.TileSize < 1 || cfg.TileSize > 256 {
		cfg.TileSize = 64
	}
	if cfg.MaxViewers <= 0 {
		cfg.MaxViewers = 8
	}
	if cfg.HandshakeTimeout <= 0 {
		cfg.HandshakeTimeout = 10 * time.Second
	}
	if cfg.WriteTimeout <= 0 {
		cfg.WriteTimeout = 5 * time.Second
	}
	return &Server{source: source, cfg: cfg, limits: cfg.Limits.normalized(), slots: make(chan struct{}, cfg.MaxViewers)}
}

type readResult struct {
	msg     clientMessage
	err     error
	barrier bool
}
type pendingRequest struct {
	rect        image.Rectangle
	incremental bool
	continuous  bool
}
type inputState struct {
	physicalNegotiated, textNegotiated bool
	physicalRoutes                     map[uint32]serverPhysicalRoute
	owner                              bool
	pressed                            map[uint32]bool
	buttons                            uint8
	position                           image.Point
}

func (s *Server) applyInput(ctx context.Context, state *inputState, e desktop.Event, bounds image.Rectangle) error {
	sink, ok := s.source.(desktop.InputSink)
	if !ok || s.cfg.ReadOnly {
		return nil
	}
	if e.Kind == desktop.Pointer && !e.Position.In(bounds) {
		return nil
	}
	acquired := false
	if !state.owner {
		if !s.controller.TryLock() {
			return nil
		}
		state.owner = true
		acquired = true
	}
	if err := sink.Input(ctx, e); err != nil {
		if acquired {
			if reset, ok := sink.(desktop.InputResetter); ok {
				resetCtx, stop := context.WithTimeout(context.Background(), 150*time.Millisecond)
				_ = reset.ResetInput(resetCtx)
				stop()
			}
			state.owner = false
			s.controller.Unlock()
		}
		if errors.Is(err, desktop.ErrUnsupportedInput) || errors.Is(err, desktop.ErrControlBusy) {
			return nil
		}
		return err
	}
	switch e.Kind {
	case desktop.Key:
		if e.Down {
			state.pressed[e.Keysym] = true
		} else {
			delete(state.pressed, e.Keysym)
		}
	case desktop.Pointer:
		state.buttons = e.Buttons
		state.position = e.Position
	}
	return nil
}
func (s *Server) releaseInput(state *inputState) {
	if !state.owner {
		return
	}
	defer s.controller.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if sink, ok := s.source.(desktop.InputSink); ok {
		for k := range state.pressed {
			_ = sink.Input(ctx, desktop.Event{Kind: desktop.Key, Keysym: k, Down: false})
		}
		if state.buttons != 0 {
			_ = sink.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: state.position})
		}
	}
	if sink, ok := s.source.(desktop.PhysicalKeySink); ok {
		for _, route := range state.physicalRoutes {
			if route.physical {
				_ = sink.KeyPhysical(ctx, route.usage, false)
			}
		}
	}
	if reset, ok := s.source.(desktop.InputResetter); ok {
		// Give the backend a fresh, bounded cleanup opportunity even if
		// individual key-up operations exhausted their own deadline.
		resetCtx, stop := context.WithTimeout(context.Background(), 250*time.Millisecond)
		_ = reset.ResetInput(resetCtx)
		stop()
	}
}

// ServeConn takes ownership of conn. Close must unblock pending Read/Write.
// Source Snapshot and optional Input must honor context cancellation.
func (s *Server) ServeConn(parent context.Context, conn io.ReadWriteCloser) error {
	return s.serveConn(parent, conn, false)
}

// authenticated is only set by the routed server after a completed VNCAuth
// handshake. No public configuration permits skipping authentication.
func (s *Server) serveConn(parent context.Context, conn io.ReadWriteCloser, authenticated bool) error {
	if conn == nil {
		return fmt.Errorf("rfb: nil connection")
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if !authenticated {
		if _, e := securityKind(s.cfg.AllowNone, s.cfg.VNCPassword); e != nil {
			return e
		}
	}
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		return fmt.Errorf("rfb: viewer limit reached")
	}
	if s.source == nil {
		return fmt.Errorf("rfb: nil source")
	}
	if s.cfg.H264SurfaceEncoder != nil {
		if s.cfg.AdaptiveVideo == nil {
			return s.serveNativeVideoConn(ctx, conn, authenticated)
		}
		if s.cfg.H264Encoder != nil {
			return fmt.Errorf("rfb: choose either CPU or native adaptive video encoder")
		}
	}
	initial, _, e := desktop.ReadPixels(ctx, s.source)
	if e != nil {
		return e
	}
	if initial.Buffer == nil {
		return fmt.Errorf("rfb: nil initial frame")
	}
	if e = initial.Buffer.Validate(s.limits.MaxPixels); e != nil {
		return e
	}
	timer := time.AfterFunc(s.cfg.HandshakeTimeout, func() { _ = conn.Close() })
	if authenticated {
		e = serverInitSize(conn, initial.Buffer.Bounds().Size(), s.cfg, s.limits)
	} else {
		e = serverHandshake(conn, initial.Buffer, s.cfg, s.limits)
	}
	timer.Stop()
	if e != nil {
		return e
	}
	base, e := newBaseline(initial.Buffer.Bounds().Dx(), initial.Buffer.Bounds().Dy(), s.limits.MaxPixels)
	if e != nil {
		return e
	}
	peer := s.startPeerReader(ctx, conn, base.pixels.Bounds())
	defer s.closePeerReader(peer, conn)
	in := peer.in
	input := &peer.input
	meter := jpegWriteMeter{Writer: wire.FullWriter{Writer: conn}}
	w := bufio.NewWriterSize(&meter, 64*1024)
	pixel := DefaultPixelFormat()
	resize := false
	extendedResize, desktopAnnounced := false, false
	desktopPeer := s.registerDesktopResize(conn)
	defer s.unregisterDesktopResize(desktopPeer)
	zrleEnabled := false
	tightEnabled := false
	preferTight := false
	jpegQuality := 0
	var jpegRepair tightJPEGRepair
	var jpegRate jpegPressure
	var tight *tightEncoder
	copyEnabled := false
	videoEnabled := false
	video := videoEncoder{factory: s.cfg.H264Encoder}
	if s.cfg.H264SurfaceEncoder != nil {
		if source, ok := s.source.(frame.SurfaceSource); ok {
			video.native = &adaptiveSurfaceVideo{source: source, codec: surfaceVideoEncoder{factory: s.cfg.H264SurfaceEncoder}, maxPixels: s.limits.MaxPixels}
		}
	}
	defer video.reset()
	var zrle *zrleEncoder
	var pending *pendingRequest
	continuousAdvertised, continuousActive := false, false
	var continuousRegion image.Rectangle
	var cursor cursorWireState
	var cursorChanged <-chan struct{}
	var clipboard clipboardWireState
	var clipboardChanged <-chan struct{}
	clipboardSource, clipboardOK := s.source.(desktop.ClipboardSource)
	clipboardScan := false
	sendClipboard := func(packet []byte) error {
		if len(packet) == 0 {
			return nil
		}
		return s.timedWrite(conn, func() error {
			if err := wire.Write(w, packet); err != nil {
				return err
			}
			return w.Flush()
		})
	}
	var changed <-chan struct{}
	scan := false
	var baselineSequence uint64
	baselineSequenceValid := false
	var adaptive adaptiveVideoState
	var policy AdaptiveVideoPolicy
	if s.cfg.AdaptiveVideo != nil {
		policy = s.cfg.AdaptiveVideo.normalized()
	}
	var idleTimer *time.Timer
	var idleWake <-chan time.Time
	stopIdle := func() {
		if idleTimer != nil {
			idleTimer.Stop()
		}
		idleWake = nil
	}
	defer stopIdle()
	armIdle := func() {
		if pending == nil || idleWake != nil {
			return
		}
		var deadline time.Time
		if s.cfg.AdaptiveVideo != nil && video.active {
			deadline = adaptive.last.Add(policy.IdleRepair)
		}
		if jpegDeadline := jpegRepair.deadline(pending.rect); !jpegDeadline.IsZero() {
			if deadline.IsZero() || jpegDeadline.Before(deadline) {
				deadline = jpegDeadline
			}
		}
		if deadline.IsZero() {
			return
		}
		delay := max(0, time.Until(deadline))
		if idleTimer == nil {
			idleTimer = time.NewTimer(delay)
		} else {
			idleTimer.Reset(delay)
		}
		idleWake = idleTimer.C
	}

	wakeNow := make(chan struct{})
	close(wakeNow)
	afterUpdate := func(ch, cch <-chan struct{}) {
		explicit := pending != nil && !pending.continuous
		pending = nil
		changed = nil
		cursorChanged = nil
		if continuousActive {
			pending = &pendingRequest{rect: continuousRegion, incremental: true, continuous: true}
			changed, cursorChanged = ch, cch
			if explicit {
				changed = wakeNow
			}
		}
	}
	sendDesktopLayout := func(reason DesktopSizeReason, status DesktopSizeStatus, layout DesktopLayout) error {
		e := s.timedWrite(conn, func() error { return writeExtendedDesktopSize(w, reason, status, layout) })
		if e == nil {
			desktopAnnounced = true
		}
		return e
	}
	applyDesktopLayout := func(layout DesktopLayout) error {
		if layout.Size == base.pixels.Bounds().Size() {
			return nil
		}
		stopIdle()
		adaptive.dense = 0
		video.reset()
		jpegRepair.reset()
		cursor.reset()
		next, e := newBaseline(layout.Size.X, layout.Size.Y, s.limits.MaxPixels)
		if e != nil {
			return e
		}
		base = next
		peer.setBounds(base.pixels.Bounds())
		baselineSequenceValid = false
		pending = nil
		changed, cursorChanged = nil, nil
		if continuousActive {
			r := continuousRegion.Intersect(base.pixels.Bounds())
			if !r.Empty() {
				pending = &pendingRequest{rect: r, incremental: true, continuous: true}
				scan = true
			}
		}
		return nil
	}
	otherDesktopLayout := func(layout DesktopLayout) error {
		if !extendedResize {
			return nil
		}
		if e := sendDesktopLayout(DesktopSizeOtherClient, DesktopSizeSuccess, layout); e != nil {
			return e
		}
		return applyDesktopLayout(layout)
	}
	for {
		peer.finishBarrier()
		select {
		case layout := <-desktopPeer.events:
			if e := otherDesktopLayout(layout); e != nil {
				return e
			}
			continue
		default:
		}
		if clipboardScan {
			clipboardScan = false
			packet, ch, err := clipboard.scan(ctx, clipboardSource, s.cfg, s.limits)
			clipboardChanged = ch
			if err != nil {
				return err
			}
			if err = sendClipboard(packet); err != nil {
				return err
			}
		}
		if pending != nil && scan {
			scan = false
			snap, ch, e := desktop.ReadPixels(ctx, s.source)
			if e != nil {
				return e
			}
			src := snap.Buffer
			if src == nil {
				return fmt.Errorf("rfb: nil framebuffer")
			}
			if e = src.Validate(s.limits.MaxPixels); e != nil {
				return e
			}
			if src.Bounds() != base.pixels.Bounds() {
				if extendedResize {
					if layout, ok := s.popDesktopResize(desktopPeer); ok {
						if e = otherDesktopLayout(layout); e != nil {
							return e
						}
						continue
					}
					layout := singleLayout(src.Bounds().Size())
					if e = sendDesktopLayout(DesktopSizeServer, DesktopSizeSuccess, layout); e != nil {
						return e
					}
					if e = applyDesktopLayout(layout); e != nil {
						return e
					}
					continue
				}
				stopIdle()
				adaptive.dense = 0
				video.reset()
				jpegRepair.reset()
				if !resize {
					return fmt.Errorf("rfb: viewer did not advertise DesktopSize")
				}
				if e = s.timedWrite(conn, func() error { return writeResize(w, src.Bounds()) }); e != nil {
					return e
				}
				base, e = newBaseline(src.Bounds().Dx(), src.Bounds().Dy(), s.limits.MaxPixels)
				if e != nil {
					return e
				}
				peer.setBounds(base.pixels.Bounds())
				afterUpdate(ch, nil)
				if continuousActive {
					changed = wakeNow
				}
				baselineSequenceValid = false
			} else {
				if extendedResize && !pending.incremental {
					// Metadata must be in a separate, data-free update.
					if e = sendDesktopLayout(DesktopSizeServer, DesktopSizeSuccess, singleLayout(src.Bounds().Size())); e != nil {
						return e
					}
				}
				r := pending.rect.Intersect(src.Bounds())
				cd, cursorCh := cursor.plan(ctx, s.source, src.Bounds())
				videoWanted := videoEnabled && !video.failed && pixel.Depth == 24 && r == src.Bounds()
				// JPEG is a separate standard Tight capability; full-screen
				// incremental requests only. Explicit refreshes/partial views
				// stay exact. Prefer negotiated full-frame video when enabled.
				jpegWanted := s.cfg.AllowJPEG && jpegQuality > 0 && tightEnabled && pixel.Depth == 24 && pixel.BitsPerPixel == 32 && r == src.Bounds() && pending.incremental && !videoEnabled
				canCopy := copyEnabled
				// A partial-request transition out of video cannot repair pixels
				// outside the requested region. Do not re-enter adaptive video
				// until the lossless baseline is complete again.
				if s.cfg.AdaptiveVideo != nil && !base.allValid {
					videoWanted = false
				}
				if video.active && !videoWanted {
					stopIdle()
					adaptive.dense = 0
					video.reset()
					clear(base.valid)
					base.allValid = false
					baselineSequenceValid = false
				}
				var rects []image.Rectangle
				var plannedCopies []copyOp
				movePlanned := false
				if !r.Empty() {
					if pending.incremental {
						scanRegion := r
						if baselineSequenceValid && base.borrowed && samePixelReader(base.pixels, src) {
							scanRegion = image.Rectangle{}
						} else if baselineSequenceValid {
							if hints, known := snap.DamageSince(baselineSequence); known {
								if canCopy && !videoWanted {
									plannedCopies, rects, movePlanned = base.planSourceMotion(src, r, hints, s.limits.MaxRectangles, snap.Motion.Since(baselineSequence))
									if !movePlanned {
										plannedCopies, rects, movePlanned = base.planHintMove(src, r, hints, s.cfg.TileSize, s.limits.MaxRectangles)
									}
								}
								if !movePlanned {
									rects = base.dirtyHints(src, r, hints, s.cfg.TileSize, s.limits.MaxRectangles)
								}
								scanRegion = image.Rectangle{}
							}
						}
						if !scanRegion.Empty() {
							rects = base.dirty(src, scanRegion, s.cfg.TileSize, s.limits.MaxRectangles)
						}
					} else {
						rects = []image.Rectangle{r}
					}
				}
				if s.cfg.AdaptiveVideo != nil && videoWanted {
					var repair bool
					videoWanted, repair = adaptive.choose(policy, video.active, pending.incremental, rects, src.Bounds(), time.Now())
					if repair {
						stopIdle()
						video.reset()
						clear(base.valid)
						base.allValid = false
						baselineSequenceValid = false
						rects = []image.Rectangle{r}
					}
				}
				if len(rects) > 0 && videoWanted {
					data, flags, err := video.encodePixels(ctx, snap, ch)
					if err == nil {
						cd = cd.fit(s.limits.MaxRectangles - 1)
						if e = s.timedWrite(conn, func() error { return writeVideo(w, src.Bounds(), data, flags, cd, pixel) }); e != nil {
							return e
						}
						cursor.commit(cd)
						jpegRepair.reset()
						stopIdle()
						adaptive.last = time.Now()
						base.setFull(src)
						baselineSequenceValid = true
						baselineSequence = snap.Sequence
						afterUpdate(ch, cursorCh)
						goto selectEvent
					}
					video.failed = !errors.Is(err, errSurfaceCaptureMismatch)
					stopIdle()
					adaptive.dense = 0
					video.reset()
					clear(base.valid)
					base.allValid = false
					baselineSequenceValid = false
					rects = []image.Rectangle{r}
				}
				// Decide ordinary damage/copies first. Quiet lossy areas
				// are independent exact repairs, even while another region moves.
				copies := plannedCopies
				if !movePlanned {
					if pending.incremental && canCopy {
						copies, rects = base.planCopiesMode(src, rects, preferTight && tightEnabled)
					} else {
						rects = coalesce(rects)
					}
				}
				if !jpegRepair.safeCopies(copies) {
					for _, c := range copies {
						rects = append(rects, c.rect)
					}
					copies = nil
				}
				covered := append([]image.Rectangle(nil), rects...)
				for _, c := range copies {
					covered = append(covered, c.rect)
				}
				repairs := jpegRepair.due(r, covered, time.Now(), !jpegWanted)
				// A conservative full-region repair on excessive fragmentation
				// supersedes all copies and candidate JPEGs.
				if len(repairs) == 1 && repairs[0] == r {
					copies, rects = nil, nil
					jpegWanted = false
				}
				if len(copies)+len(rects)+len(repairs) > s.limits.MaxRectangles {
					copies, rects, repairs = nil, []image.Rectangle{r}, nil
					jpegWanted = false
				}
				if len(rects) > 0 || len(repairs) > 0 || len(copies) > 0 || r.Empty() || cd.count() > 0 {
					var jpegWrite *tightJPEGWrite
					if jpegWanted && len(rects) > 0 {
						rects, jpegWrite = partitionTightJPEG(src, rects, s.limits.MaxRectangles-len(copies)-len(repairs), jpegRate.quality(jpegQuality))
					}
					rects = append(rects, repairs...)
					if (preferTight || jpegWanted) && tightEnabled {
						rects = splitTight(rects, s.limits.MaxRectangles-len(copies))
					}
					cd = cd.fit(s.limits.MaxRectangles - len(rects) - len(copies))
					meter.begin(jpegWanted)
					if e = s.timedWrite(conn, func() error {
						return writeUpdate(w, src, copies, rects, pixel, zrle, zrleEnabled, tight, tightEnabled, preferTight, cd, s.limits.MaxRectangles, jpegWrite)
					}); e != nil {
						return e
					}
					if jpegWanted {
						jpegRate.observe(meter)
					}
					meter.enabled = false
					cursor.commit(cd)
					var sentJPEG []image.Rectangle
					if jpegWrite != nil {
						sentJPEG = jpegWrite.sent
					}
					if len(jpegRepair.pending) > 0 || len(sentJPEG) > 0 {
						sent := append([]image.Rectangle(nil), rects...)
						for _, c := range copies {
							sent = append(sent, c.rect)
						}
						jpegRepair.commit(sent, sentJPEG, time.Now())
						stopIdle()
					}
					if r == src.Bounds() {
						base.setFull(src)
					} else {
						for _, c := range copies {
							base.update(src, c.rect)
						}
						for _, rr := range rects {
							base.update(src, rr)
						}
					}
					baselineSequenceValid = r == src.Bounds() && base.allValid
					baselineSequence = snap.Sequence
					afterUpdate(ch, cursorCh)
				} else {
					if r == src.Bounds() && base.allValid {
						base.setFull(src)
						baselineSequenceValid = true
						baselineSequence = snap.Sequence
					}
					changed = ch
					cursorChanged = cursorCh
				}
			}
		}
	selectEvent:
		if pending == nil {
			cursorChanged = nil
			stopIdle()
		} else {
			armIdle()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-clipboardChanged:
			clipboardChanged = nil
			clipboardScan = true
		case layout := <-desktopPeer.events:
			if e := otherDesktopLayout(layout); e != nil {
				return e
			}
		case <-idleWake:
			idleWake = nil
			scan = true
		case <-cursorChanged:
			cursorChanged = nil
			scan = true
		case <-changed:
			changed = nil
			scan = true
		case rr := <-in:
			peer.received(rr)
			if rr.err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if errors.Is(rr.err, io.EOF) {
					return nil
				}
				return rr.err
			}
			m := rr.msg
			switch m.kind {
			case msgPixelFormat:
				stopIdle()
				adaptive.dense = 0
				pixel = m.format
				cursor.reset()
				video.reset()
				jpegRepair.reset()
				clear(base.valid)
				base.allValid = false
				baselineSequenceValid = false
				scan = true
			case msgEncodings:
				if e := s.negotiateKeyboard(ctx, input, m.encodings, conn, w); e != nil {
					return e
				}
				clipPacket, clipErr := clipboard.negotiate(m.encodings, s.cfg, s.limits, s.clipboardReceiveFormats())
				if clipErr != nil {
					return clipErr
				}
				if clipErr = sendClipboard(clipPacket); clipErr != nil {
					return clipErr
				}
				clipboardScan = s.cfg.AllowClipboard && clipboardOK
				resize = false
				extendedResize = false
				zrleEnabled = false
				tightEnabled = false
				preferTight = false
				jpegQuality = 0
				jpegRate = jpegPressure{}
				copyEnabled = false
				videoEnabled = false
				cursor = cursorWireState{}
				cursorChanged = nil
				scan = true
				for _, en := range m.encodings {
					if quality := tightJPEGQuality(en); quality > 0 {
						jpegQuality = quality
						if s.cfg.JPEGQuality > 0 {
							jpegQuality = min(jpegQuality, s.cfg.JPEGQuality)
						}
					}
					if en == EncodingExtendedDesktopSize {
						extendedResize = true
					}
					if en == EncodingContinuousUpdates && !s.cfg.DisableContinuousUpdates && !continuousAdvertised {
						continuousAdvertised = true
						if e := s.timedWrite(conn, func() error {
							if e := w.WriteByte(150); e != nil {
								return e
							}
							return w.Flush()
						}); e != nil {
							return e
						}
					}
					if en == EncodingRichCursor {
						cursor.rich = true
					}
					if en == EncodingPointerPos {
						cursor.pointer = true
					}
					if en == EncodingOpenH264 && (video.factory != nil || video.native != nil) {
						videoEnabled = true
					}
					if en == EncodingCopyRect && !s.cfg.DisableCopyRect {
						copyEnabled = true
					}
					if en == EncodingZRLE && !s.cfg.DisableZRLE {
						zrleEnabled = true
					}
					if en == EncodingTight && !s.cfg.DisableTight {
						tightEnabled = true
						if !zrleEnabled {
							preferTight = true
						}
					}
					if en == EncodingDesktopSize {
						resize = true
					}
				}
				s.setDesktopResizeEnabled(desktopPeer, extendedResize)
			case msgContinuous:
				if !continuousAdvertised {
					return fmt.Errorf("rfb: continuous updates not negotiated")
				}
				if !m.enable {
					continuousActive = false
					if pending != nil && pending.continuous {
						pending = nil
						changed = nil
						cursorChanged = nil
					}
					if e := s.timedWrite(conn, func() error {
						if e := w.WriteByte(150); e != nil {
							return e
						}
						return w.Flush()
					}); e != nil {
						return e
					}
				} else {
					continuousActive = true
					continuousRegion = m.rect
					if tightEnabled && tight == nil {
						tight = &tightEncoder{}
					}
					if zrleEnabled && zrle == nil {
						zrle = &zrleEncoder{}
					}
					if pending == nil || pending.continuous {
						pending = &pendingRequest{rect: continuousRegion, incremental: true, continuous: true}
					}
					scan = true
				}
			case msgRequest:
				if !clipboard.started {
					clipboard.started = true
					clipboardScan = s.cfg.AllowClipboard && clipboardOK
				}
				if continuousActive && m.incremental {
					continue
				}
				if pending != nil && pending.continuous {
					pending = nil
				}
				if tightEnabled && tight == nil {
					tight = &tightEncoder{}
				}
				if zrleEnabled && zrle == nil {
					zrle = &zrleEncoder{}
				}
				scan = true
				if pending == nil {
					pending = &pendingRequest{rect: m.rect, incremental: m.incremental}
				} else {
					pending.rect = pending.rect.Union(m.rect)
					pending.incremental = pending.incremental && m.incremental
				}
			case msgSetDesktopSize:
				if !extendedResize || !desktopAnnounced {
					return fmt.Errorf("rfb: SetDesktopSize before ExtendedDesktopSize negotiation")
				}
				status := s.applyDesktopSize(ctx, desktopPeer, input, m.layout, s.confirmCPUSize)
				layout := m.layout
				if status != DesktopSizeSuccess {
					layout = singleLayout(base.pixels.Bounds().Size())
				}
				if e := sendDesktopLayout(DesktopSizeRequested, status, layout); e != nil {
					return e
				}
				if status == DesktopSizeSuccess {
					if e := applyDesktopLayout(layout); e != nil {
						return e
					}
				}
			case msgCutText:
				packet, rescan, clipErr := s.handleClipboard(ctx, &clipboard, input, m, clipboardSource)
				if clipErr != nil {
					return clipErr
				}
				if clipErr = sendClipboard(packet); clipErr != nil {
					return clipErr
				}
				if rescan && clipboardOK {
					clipboardScan = true
				}
			case msgGoDesktopTypeText:
				status, e := s.applyTypeText(peer.inputCtx, input, m)
				if e != nil {
					return e
				}
				if e := s.timedWrite(conn, func() error { return writeTextResponse(w, m.textID, status) }); e != nil {
					return e
				}
			case msgKey, msgPointer, msgQEMU:
				if e := s.applyPeerInput(ctx, peer, m); e != nil {
					return e
				}
			}
		}
	}
}
func (s *Server) timedWrite(conn io.Closer, fn func() error) error {
	timer := time.AfterFunc(s.cfg.WriteTimeout, func() { _ = conn.Close() })
	defer timer.Stop()
	return fn()
}
func writeResize(w *bufio.Writer, r image.Rectangle) error {
	if e := wire.Write(w, []byte{0, 0, 0, 1}); e != nil {
		return e
	}
	h := rectHeader(r, EncodingDesktopSize)
	if e := wire.Write(w, h[:]); e != nil {
		return e
	}
	return w.Flush()
}
func writeUpdate(w *bufio.Writer, src frame.PixelReader, copies []copyOp, rects []image.Rectangle, p PixelFormat, zrle *zrleEncoder, zrleEnabled bool, tight *tightEncoder, tightEnabled, preferTight bool, cd cursorDelta, maxRects int, jpegWrite *tightJPEGWrite) error {
	plan := planGeometry(src, rects, maxRects-len(copies)-cd.count(), zrleEnabled && zrle != nil, tightEnabled && tight != nil)
	count := len(rects)
	if plan != nil {
		count = len(plan)
	}
	var h [4]byte
	wire.Put16(h[2:], uint16(count+len(copies)+cd.count()))
	if e := wire.Write(w, h[:]); e != nil {
		return e
	}
	for _, cp := range copies {
		rh := rectHeader(cp.rect, EncodingCopyRect)
		if e := wire.Write(w, rh[:]); e != nil {
			return e
		}
		var p [4]byte
		pt := cp.rect.Min.Add(cp.offset)
		wire.Put16(p[:], uint16(pt.X))
		wire.Put16(p[2:], uint16(pt.Y))
		if e := wire.Write(w, p[:]); e != nil {
			return e
		}
	}
	var scratch []byte
	if p != DefaultPixelFormat() {
		scratch = make([]byte, src.Bounds().Dx()*p.bytes())
	}
	for i := 0; i < count; i++ {
		var r image.Rectangle
		var solid bool
		var solidPixel [4]byte
		if plan != nil {
			r, solid = plan[i].Bounds, plan[i].Solid
			if solid {
				solidPixel = nativePixelBytes(plan[i].Pixel)
			}
		} else {
			r = rects[i]
		}
		area := r.Dx() * r.Dy()
		if jpegWrite != nil && tightEnabled && tight != nil && !solid && jpegWrite.permits(r) {
			if data, ok := tryTightJPEG(src, r, p, jpegWrite.quality); ok {
				if e := writeTightJPEG(w, r, data); e != nil {
					return e
				}
				jpegWrite.sent = append(jpegWrite.sent, r)
				continue
			}
		}
		smallSolid := false
		if area >= 8 && area < 256 && (tightEnabled || zrleEnabled) {
			_, smallSolid = solidNative(src, r)
		}
		// A client advertising both encodings can receive Tight solid and
		// lossless gradient rectangles even if ZRLE is its initial preference.
		useTight := preferTight || !zrleEnabled
		if !useTight && tightEnabled && tight != nil && (solid || smallSolid || p.tightRGB() && gradientLikelyPixels(src, r)) {
			useTight = true
		}
		if tightEnabled && tight != nil && useTight && r.Dx() <= 2048 && r.Dx()*r.Dy() <= 1<<19 && (area >= 256 || smallSolid) {
			rh := rectHeader(r, EncodingTight)
			if e := wire.Write(w, rh[:]); e != nil {
				return e
			}
			if solid {
				if e := writeTightSolid(w, solidPixel, p); e != nil {
					return e
				}
			} else if e := tight.encode(w, src, r, p); e != nil {
				return e
			}
			continue
		}
		if zrleEnabled && zrle != nil && (area >= 256 || smallSolid) {
			rh := rectHeader(r, EncodingZRLE)
			if e := wire.Write(w, rh[:]); e != nil {
				return e
			}
			if solid {
				if e := zrle.encodeRegion(w, src, r, p, &solidPixel); e != nil {
					return e
				}
			} else if e := zrle.encode(w, src, r, p); e != nil {
				return e
			}
			continue
		}
		rh := rectHeader(r, EncodingRaw)
		if e := wire.Write(w, rh[:]); e != nil {
			return e
		}
		for y := r.Min.Y; y < r.Max.Y; y++ {
			row := src.Row(y, r.Min.X, r.Dx())
			if scratch != nil {
				out := scratch[:r.Dx()*p.bytes()]
				p.encode(out, row)
				row = out
			}
			if e := wire.Write(w, row); e != nil {
				return e
			}
		}
	}
	if e := cd.write(w, p); e != nil {
		return e
	}
	return w.Flush()
}

// Limit each Tight chunk to 2048 width and 512K pixels to ensure a worst-case
// zlib length fits the protocol's compact 22-bit length. If rectangle budget
// is insufficient, preserve original rectangles for Raw/ZRLE fallback.
func splitTight(rects []image.Rectangle, limit int) []image.Rectangle {
	var out []image.Rectangle
	needs := false
	for _, r := range rects {
		if r.Dx() > 2048 || r.Dx()*r.Dy() > 1<<19 {
			needs = true
			break
		}
	}
	if !needs {
		return rects
	}
	for _, r := range rects {
		for x := r.Min.X; x < r.Max.X; x += 2048 {
			xx := min(x+2048, r.Max.X)
			height := (1 << 19) / (xx - x)
			for y := r.Min.Y; y < r.Max.Y; y += height {
				out = append(out, image.Rect(x, y, xx, min(y+height, r.Max.Y)))
				if len(out) > limit {
					return rects
				}
			}
		}
	}
	return out
}
