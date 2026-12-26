package rfb

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/rfb/internal/wire"
)

// serveNativeVideoConn is intentionally independent of the CPU framebuffer
// baseline/diff pipeline. In this explicit mode a viewer either negotiates
// standard OpenH264 for full frames, or receives no pixels and disconnects.
func (s *Server) serveNativeVideoConn(ctx context.Context, conn io.ReadWriteCloser, authenticated bool) error {
	if s.cfg.H264Encoder != nil || s.cfg.AdaptiveVideo != nil {
		return fmt.Errorf("%w: incompatible CPU/hybrid video configuration", ErrNativeVideoRequired)
	}
	src, ok := s.source.(frame.SurfaceSource)
	if !ok {
		return fmt.Errorf("%w: source has no native surface", ErrNativeVideoRequired)
	}
	initialCtx, cancel := context.WithTimeout(ctx, s.cfg.HandshakeTimeout)
	initial, _, e := nextSurface(initialCtx, src)
	cancel()
	if e != nil {
		return e
	}
	desc, e := surfaceDescriptor(initial, s.limits.MaxPixels)
	_ = initial.Close() // negotiation never pins a capture resource
	if e != nil {
		return e
	}
	bounds := image.Rectangle{Max: desc.Size}
	timer := time.AfterFunc(s.cfg.HandshakeTimeout, func() { _ = conn.Close() })
	if authenticated {
		e = serverInitSize(conn, desc.Size, s.cfg, s.limits)
	} else {
		e = serverHandshakeSize(conn, desc.Size, s.cfg, s.limits)
	}
	timer.Stop()
	if e != nil {
		return e
	}
	peer := s.startPeerReader(ctx, conn, bounds)
	defer s.closePeerReader(peer, conn)
	in := peer.in
	input := &peer.input
	w := bufio.NewWriterSize(wire.FullWriter{Writer: conn}, 64*1024)
	video := surfaceVideoEncoder{factory: s.cfg.H264SurfaceEncoder}
	defer video.close()
	pixel := DefaultPixelFormat()
	var cursor cursorWireState
	var clipboard clipboardWireState
	var clipboardChanged, cursorChanged, changed <-chan struct{}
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
	videoEnabled, resize := false, false
	extendedResize, desktopAnnounced := false, false
	desktopPeer := s.registerDesktopResize(conn)
	defer s.unregisterDesktopResize(desktopPeer)
	continuousAdvertised, continuousActive := false, false
	var continuousRegion image.Rectangle
	var pending *pendingRequest
	var lastSequence uint64
	var lastDesc frame.SurfaceDesc
	haveFrame, scan := false, false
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
		if layout.Size == bounds.Size() {
			return nil
		}
		if e := validateVideoSize(layout.Size, s.limits.MaxPixels); e != nil {
			return e
		}
		video.close()
		haveFrame = false
		bounds = image.Rectangle{Max: layout.Size}
		peer.setBounds(bounds)
		cursor.reset()
		// Strict video only resumes on a new, full-size request/region.
		pending = nil
		changed, cursorChanged = nil, nil
		if continuousActive && continuousRegion == bounds {
			pending = &pendingRequest{rect: bounds, incremental: true, continuous: true}
			scan = true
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
	confirmSurfaceSize := func(ctx context.Context, size image.Point) error {
		for {
			f, ch, e := nextSurface(ctx, src)
			if e != nil {
				return e
			}
			desc, e := surfaceDescriptor(f, s.limits.MaxPixels)
			_ = f.Close()
			if e != nil {
				return e
			}
			if desc.Size == size {
				return nil
			}
			select {
			case <-ch:
			case <-ctx.Done():
				return fmt.Errorf("rfb: native surface did not confirm requested size: %w", ctx.Err())
			}
		}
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
			if !videoEnabled || pixel.Depth != 24 {
				return fmt.Errorf("%w: viewer did not negotiate OpenH264 true color", ErrNativeVideoRequired)
			}
			f, ch, e := nextSurface(ctx, src)
			if e != nil {
				return e
			}
			desc, e := surfaceDescriptor(f, s.limits.MaxPixels)
			if e != nil {
				_ = f.Close()
				return e
			}
			current := image.Rectangle{Max: desc.Size}
			if current != bounds {
				_ = f.Close()
				if extendedResize {
					if layout, ok := s.popDesktopResize(desktopPeer); ok {
						if e = otherDesktopLayout(layout); e != nil {
							return e
						}
						continue
					}
					layout := singleLayout(current.Size())
					if e = sendDesktopLayout(DesktopSizeServer, DesktopSizeSuccess, layout); e != nil {
						return e
					}
					if e = applyDesktopLayout(layout); e != nil {
						return e
					}
					continue
				}
				if !resize {
					return fmt.Errorf("rfb: native viewer did not advertise DesktopSize")
				}
				video.close()
				haveFrame = false
				bounds = current
				peer.setBounds(bounds)
				cursor.reset()
				if e = s.timedWrite(conn, func() error { return writeResize(w, bounds) }); e != nil {
					return e
				}
				// Await the client's new full-sized request/continuous region,
				// rather than sending a stale region or holding a lease.
				pending = nil
				changed = nil
				cursorChanged = nil
				continue
			}
			if pending.rect != bounds {
				_ = f.Close()
				return fmt.Errorf("%w: partial native video request %v", ErrNativeVideoRequired, pending.rect)
			}
			if extendedResize && !pending.incremental {
				// Release the native lease before any network metadata write.
				_ = f.Close()
				if e = sendDesktopLayout(DesktopSizeServer, DesktopSizeSuccess, singleLayout(bounds.Size())); e != nil {
					return e
				}
				// The server still owes the requested full picture, but in an
				// independent update. Re-acquire on the next capture pass.
				pending.incremental = true
				haveFrame = false
				scan = true
				continue
			}
			needFrame := !haveFrame || !pending.incremental || f.Sequence != lastSequence || desc != lastDesc
			if needFrame {
				force := !haveFrame || !pending.incremental || f.Sequence < lastSequence || desc != lastDesc
				data, flags, e := video.encode(ctx, f, desc, force)
				_ = f.Close() // immediately free capture pool before network write
				if e != nil {
					return fmt.Errorf("rfb: native video encode: %w", e)
				}
				cd, cch := cursor.plan(ctx, s.source, bounds)
				cd = cd.fit(s.limits.MaxRectangles - 1)
				if e = s.timedWrite(conn, func() error { return writeVideo(w, bounds, data, flags, cd, pixel) }); e != nil {
					return e
				}
				lastSequence = f.Sequence
				lastDesc = desc
				haveFrame = true
				cursor.commit(cd)
				afterUpdate(ch, cch)
			} else {
				_ = f.Close()
				cd, cch := cursor.plan(ctx, s.source, bounds)
				cd = cd.fit(s.limits.MaxRectangles)
				if cd.count() > 0 {
					if e = s.timedWrite(conn, func() error { return writeSurfaceCursor(w, cd, pixel) }); e != nil {
						return e
					}
					cursor.commit(cd)
					afterUpdate(ch, cch)
				} else {
					changed, cursorChanged = ch, cch
				}
			}
		}
		if pending == nil {
			cursorChanged = nil
			changed = nil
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
				pixel = m.format
				video.close()
				haveFrame = false
				cursor.reset()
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
				videoEnabled = false
				resize = false
				extendedResize = false
				cursor = cursorWireState{}
				cursorChanged = nil
				for _, enc := range m.encodings {
					switch enc {
					case EncodingExtendedDesktopSize:
						extendedResize = true
					case EncodingOpenH264:
						videoEnabled = true
					case EncodingDesktopSize:
						resize = true
					case EncodingRichCursor:
						cursor.rich = true
					case EncodingPointerPos:
						cursor.pointer = true
					case EncodingContinuousUpdates:
						if !s.cfg.DisableContinuousUpdates && !continuousAdvertised {
							continuousAdvertised = true
							if e = s.timedWrite(conn, func() error {
								if e := w.WriteByte(150); e != nil {
									return e
								}
								return w.Flush()
							}); e != nil {
								return e
							}
						}
					}
				}
				s.setDesktopResizeEnabled(desktopPeer, extendedResize)
				// Encoding renegotiation invalidates prior decoder context.
				video.close()
				haveFrame = false
				scan = true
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
					if e = s.timedWrite(conn, func() error {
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
				// An explicit request is accepted after resize (including while
				// CU was advertised), resetting or replacing the pending region.
				if continuousActive && m.incremental && pending != nil && pending.continuous {
					continue
				}
				if pending != nil && pending.continuous {
					pending = nil
				}
				if pending == nil {
					pending = &pendingRequest{rect: m.rect, incremental: m.incremental}
				} else {
					pending.rect = pending.rect.Union(m.rect)
					pending.incremental = pending.incremental && m.incremental
				}
				scan = true
			case msgSetDesktopSize:
				if !extendedResize || !desktopAnnounced {
					return fmt.Errorf("rfb: SetDesktopSize before ExtendedDesktopSize negotiation")
				}
				status := DesktopSizeInvalidLayout
				if validateVideoSize(m.layout.Size, s.limits.MaxPixels) == nil {
					status = s.applyDesktopSize(ctx, desktopPeer, input, m.layout, confirmSurfaceSize)
				}
				layout := m.layout
				if status != DesktopSizeSuccess {
					layout = singleLayout(bounds.Size())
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
