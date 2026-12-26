package rfb

import (
	"context"
	"image"
	"io"
	"sync/atomic"
)

// peerReader separates ordered, acknowledgement-free input from the writer
// loop. Stock RFB key/pointer messages must be applied even when a framebuffer
// update is blocked on a slow connection. The reader owns inputState except
// at an explicit barrier for negotiation, text, clipboard and resizing.
// These barriers preserve ordering without concurrent ownership of the
// controller or the pressed-key ledger.
type peerReader struct {
	in       chan readResult
	stop     chan struct{}
	done     chan struct{}
	input    inputState
	inputCtx context.Context
	bounds   atomic.Pointer[image.Rectangle]
	barrier  bool // writer-owned
	pending  atomic.Int32
}

func (s *Server) startPeerReader(ctx context.Context, conn io.ReadWriteCloser, bounds image.Rectangle) *peerReader {
	p := &peerReader{in: make(chan readResult, 32), stop: make(chan struct{}), done: make(chan struct{}), input: inputState{pressed: make(map[uint32]bool)}}
	p.setBounds(bounds)
	inputCtx, cancelInput := context.WithCancel(ctx)
	p.inputCtx = inputCtx
	go func() {
		defer close(p.done)
		defer cancelInput()
		for {
			select {
			case <-p.stop:
				return
			case <-ctx.Done():
				return
			default:
			}
			m, e := readClientMessage(conn, s.limits, s.cfg.AllowClipboard && !s.cfg.DisableExtendedClipboard)
			ordered := false
			if e == nil {
				switch m.kind {
				case msgKey, msgPointer, msgQEMU:
					// While a state-affecting request is queued, preserve
					// its order by queueing later input as well. Never stop
					// reading merely to await a negotiation response: some
					// viewers write their next request before reading it.
					if p.pending.Load() == 0 {
						e = s.applyPeerInput(ctx, p, m)
						if e == nil {
							continue
						}
					} else {
						ordered = true
					}
				case msgEncodings, msgSetDesktopSize, msgCutText, msgGoDesktopTypeText:
					ordered = true
				}
			}
			rr := readResult{msg: m, err: e, barrier: ordered}
			if ordered {
				p.pending.Add(1)
			}
			select {
			case p.in <- rr:
			case <-ctx.Done():
				return
			case <-p.stop:
				return
			}
			if e != nil {
				return
			}

		}
	}()
	return p
}
func (p *peerReader) setBounds(b image.Rectangle) { p.bounds.Store(&b) }
func (p *peerReader) received(rr readResult)      { p.barrier = rr.barrier }
func (p *peerReader) finishBarrier() {
	if p.barrier {
		p.barrier = false
		p.pending.Add(-1)
	}
}
func (s *Server) applyPeerInput(ctx context.Context, p *peerReader, m clientMessage) error {
	// Allow an in-flight source input its bounded write opportunity; it
	// does not own the shared upstream source. Parent cancellation still
	// interrupts it.
	inputCtx, cancel := context.WithTimeout(ctx, s.cfg.WriteTimeout)
	defer cancel()
	if m.kind == msgQEMU {
		return s.applyPhysical(inputCtx, &p.input, m, *p.bounds.Load())
	}
	return s.applyInput(inputCtx, &p.input, m.event, *p.bounds.Load())
}
func (s *Server) closePeerReader(p *peerReader, conn io.Closer) {
	close(p.stop)
	_ = conn.Close()
	<-p.done
	s.releaseInput(&p.input)
}
