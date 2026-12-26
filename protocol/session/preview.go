package session

import (
	"bytes"
	"context"
	"encoding/binary"
	"hash/maphash"
	"image"
	"image/jpeg"
	"sort"
	"sync"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

// PreviewConfig selects when congestion should enable independent JPEG tiles.
type PreviewConfig struct {
	// BacklogBytes is the reliable picture backlog threshold; zero means 32 KiB.
	BacklogBytes int
}

// PreviewLane transports authenticated unordered messages. WaitSend waits for
// one available slot (including waiting for a connection), or cancellation.
// MaxDatagramSize reports the message limit (zero without a live connection),
// independent of how many send slots are free. TrySend never blocks and
// must take ownership or copy before reporting success. The host may fragment
// below this interface; Receive returns a complete message or terminal error.
type PreviewLane interface {
	MaxDatagramSize() int
	WaitSend(context.Context) error
	TrySend([]byte) bool
	Receive(context.Context) ([]byte, error)
	Close() error
}

// PreviewUpdate changes a transparent overlay, not the reliable framebuffer.
// Apply Reset/Clear before Rects. If JPEG decoding is asynchronous, discard
// its result if a later change cleared or replaced that cell in the meantime.
type PreviewUpdate struct {
	Reset bool
	Clear []image.Rectangle
	Rects []RasterRect
}

const (
	previewSide           = 128
	previewHeader         = laneNonceBytes + 8 + 8 + 2 + 2
	previewTileHeader     = 2 + 2 + 4 // grid origin plus JPEG byte length
	previewReliableHeader = 16        // reliable reply number and source geometry generation
	previewMaxMessage     = 256 << 10
	previewMaxPending     = 512 << 10
	previewIdleRelease    = 100 * time.Millisecond
	previewConnectionPoll = 25 * time.Millisecond
)

type previewGeometry struct {
	generation uint64
	size       image.Point
}

func (g previewGeometry) cell(p image.Point) image.Rectangle {
	return image.Rectangle{Min: p, Max: image.Pt(min(p.X+previewSide, g.size.X), min(p.Y+previewSide, g.size.Y))}
}
func geometryOf(f frame.PixelFrame) previewGeometry {
	return previewGeometry{f.Generation, f.Buffer.Bounds().Size()}
}

// The exact worker records a reply before it may block in Write. An ACK
// covers all earlier reliably received replies, including same-sequence repair.
type previewBacklog struct {
	lane                       PreviewLane
	threshold                  int
	nativeSnapshots            bool
	mu                         sync.Mutex
	changed                    chan struct{}
	base                       frame.PixelFrame
	ackID, sentID, ackSequence uint64
	previewSequence            uint64
	bytes                      int
	outstanding                []previewReply
}
type previewReply struct {
	sequence uint64
	bytes    int
}

func (b *previewBacklog) notify() { close(b.changed); b.changed = make(chan struct{}) }
func (b *previewBacklog) sent(size int, f frame.PixelFrame, seq uint64) (uint64, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.outstanding) == maxPictureWindow {
		return 0, false
	}
	if f.Buffer != nil && (b.base.Buffer == nil || geometryOf(b.base) != geometryOf(f)) {
		b.base = f
		b.previewSequence = 0
	}
	b.sentID++
	b.bytes += size
	b.outstanding = append(b.outstanding, previewReply{seq, size})
	b.notify()
	return b.sentID, true
}
func (b *previewBacklog) acknowledge(id uint64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if id != b.ackID+1 || id > b.sentID {
		return false
	}
	r := b.outstanding[0]
	b.bytes -= r.bytes
	b.ackSequence = r.sequence
	b.outstanding = b.outstanding[1:]
	b.ackID = id
	b.notify()
	return true
}

// hasNewerPreview reports whether another reliable visual can clear a tile
// already sent beyond the last reliable picture.
func (b *previewBacklog) hasNewerPreview(seq uint64) (bool, <-chan struct{}) {
	if b == nil {
		return false, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.previewSequence > seq, b.changed
}

func (b *previewBacklog) previewSent(g previewGeometry, seq uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if geometryOf(b.base) == g && seq > b.previewSequence {
		b.previewSequence = seq
		b.notify()
	}
}

func waitPreviewChange(ctx context.Context, progress, capture <-chan struct{}) {
	select {
	case <-ctx.Done():
	case <-progress:
	case <-capture:
	}
}

func (b *previewBacklog) snapshot() (int, uint64, frame.PixelFrame, <-chan struct{}) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.bytes, b.ackSequence, b.base, b.changed
}

// A positive message size means the preview path exists, not that it is idle.
// Do not wait on its send slots from the reliable worker.
func (b *previewBacklog) congestion() <-chan struct{} {
	if b == nil {
		return nil
	}
	bytes, _, _, changed := b.snapshot()
	if bytes <= b.threshold || b.lane.MaxDatagramSize() <= previewHeader+previewTileHeader {
		return nil
	}
	return changed
}

func waitPreviewCongestion(ctx context.Context, changed, progress <-chan struct{}, idleIn time.Duration) error {
	t := time.NewTimer(min(idleIn, previewConnectionPoll))
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-changed:
	case <-progress:
	case <-t.C:
	}
	return nil
}

// Use the representation-selected sequence for both CPU preview and native
// visuals, including CPU fallback when the paired capture is unavailable.
func (b *previewBacklog) readPixels(ctx context.Context, source desktop.Source) (frame.PixelFrame, <-chan struct{}, error) {
	if b == nil || !b.nativeSnapshots {
		return desktop.ReadPixels(ctx, source)
	}
	snap, changed, err := desktop.ReadSnapshot(ctx, source, frame.SnapshotCPU)
	defer snap.Close()
	return snap.PixelFrame(), changed, err
}

type previewCell struct{ hash, sequence uint64 }

func (s *Server) sendPreviews(ctx context.Context, token [laneNonceBytes]byte, b *previewBacklog) {
	lane, threshold := b.lane, b.threshold
	var geometry previewGeometry
	var scanned uint64
	var seen map[image.Point]previewCell
	var sent map[image.Point]uint64
	var candidates []image.Point
	var changed <-chan struct{}
	seed := maphash.MakeSeed()
	for ctx.Err() == nil {
		backlog, ack, base, progress := b.snapshot()
		if backlog <= threshold || base.Buffer == nil {
			select {
			case <-ctx.Done():
				return
			case <-progress:
			}
			continue
		}
		if lane.WaitSend(ctx) != nil {
			return
		}
		limit := min(lane.MaxDatagramSize(), previewMaxMessage)
		if limit <= previewHeader+previewTileHeader {
			// A connection can disappear after WaitSend has returned.
			continue
		}
		// The slot can take time to open. Recheck backlog, then sample the newest
		// capture, never a backlog of already encoded JPEG tiles.
		backlog, ack, base, _ = b.snapshot()
		if backlog <= threshold {
			continue
		}
		f, ch, err := b.readPixels(ctx, s.Source)
		if err != nil {
			return
		}
		changed = ch
		g := geometryOf(f)
		if g != geometryOf(base) || f.Sequence <= ack {
			waitPreviewChange(ctx, progress, changed)
			continue
		}
		if g != geometry || seen == nil {
			geometry, scanned = g, 0
			seen = make(map[image.Point]previewCell)
			sent = make(map[image.Point]uint64)
			for y := 0; y < g.size.Y; y += previewSide {
				for x := 0; x < g.size.X; x += previewSide {
					p := image.Pt(x, y)
					h := previewHash(base.Buffer, g.cell(p), seed)
					seen[p] = previewCell{h, base.Sequence}
					sent[p] = h
				}
			}
		}
		if f.Sequence != scanned {
			scanned = f.Sequence
			candidates = candidates[:0]
			for y := 0; y < g.size.Y; y += previewSide {
				for x := 0; x < g.size.X; x += previewSide {
					p := image.Pt(x, y)
					h := previewHash(f.Buffer, g.cell(p), seed)
					if old := seen[p]; h != old.hash {
						seen[p] = previewCell{h, f.Sequence}
					}
					if h != sent[p] {
						candidates = append(candidates, p)
					}
				}
			}
			sort.SliceStable(candidates, func(i, j int) bool { return seen[candidates[i]].sequence > seen[candidates[j]].sequence })
		}
		if len(candidates) == 0 {
			waitPreviewChange(ctx, progress, changed)
			continue
		}
		raw := make([]byte, previewHeader, limit)
		copy(raw, token[:])
		p := raw[laneNonceBytes:]
		binary.BigEndian.PutUint64(p, f.Sequence)
		binary.BigEndian.PutUint64(p[8:], g.generation)
		binary.BigEndian.PutUint16(p[16:], uint16(g.size.X))
		binary.BigEndian.PutUint16(p[18:], uint16(g.size.Y))
		count := 0
		for _, o := range candidates {
			r := g.cell(o)
			pixels := image.NewRGBA(r)
			for y := r.Min.Y; y < r.Max.Y; y++ {
				frame.SwapRedBlue(pixels.Pix[pixels.PixOffset(r.Min.X, y):], f.Buffer.Row(y, r.Min.X, r.Dx()), true)
			}
			var jpg bytes.Buffer
			budget := limit - len(raw) - previewTileHeader
			if budget <= 0 {
				break
			}
			for _, q := range []int{60, 40, 20} {
				jpg.Reset()
				_ = jpeg.Encode(&jpg, pixels, &jpeg.Options{Quality: q})
				if jpg.Len() <= budget || count > 0 {
					break
				}
			}
			if jpg.Len() > budget {
				break
			}
			raw = binary.BigEndian.AppendUint16(raw, uint16(o.X))
			raw = binary.BigEndian.AppendUint16(raw, uint16(o.Y))
			raw = binary.BigEndian.AppendUint32(raw, uint32(jpg.Len()))
			raw = append(raw, jpg.Bytes()...)
			count++
		}
		if count == 0 { // This message limit cannot fit this cell; await a new sample.
			waitPreviewChange(ctx, progress, changed)
			continue
		}
		if lane.TrySend(raw) {
			b.previewSent(g, f.Sequence)
			for _, p := range candidates[:count] {
				sent[p] = seen[p].hash
			}
			candidates = candidates[count:]
		}
	}
}

func previewHash(src frame.PixelReader, r image.Rectangle, seed maphash.Seed) uint64 {
	var h maphash.Hash
	h.SetSeed(seed)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		h.Write(src.Row(y, r.Min.X, r.Dx()))
	}
	return h.Sum64()
}

type previewPaint struct {
	seq  uint64
	tile RasterRect
}

// The reader holds only the newest tile per cell and a fixed byte budget.
// NextVisual owns the overlay delivered to the renderer; it never enters the decoder.
type previewReceiver struct {
	mu       sync.Mutex
	changed  chan struct{}
	geometry previewGeometry
	reliable uint64
	pending  map[image.Point]previewPaint
	visible  map[image.Point]uint64
	bytes    int
}

func newPreviewReceiver() *previewReceiver {
	return &previewReceiver{changed: make(chan struct{}, 1), pending: make(map[image.Point]previewPaint), visible: make(map[image.Point]uint64)}
}
func (p *previewReceiver) read(ctx context.Context, lane PreviewLane, token [laneNonceBytes]byte) {
	for ctx.Err() == nil {
		raw, err := lane.Receive(ctx)
		if err != nil {
			return
		}
		p.feed(raw, token)
	}
}
func (p *previewReceiver) feed(raw []byte, token [laneNonceBytes]byte) {
	if len(raw) <= previewHeader || len(raw) > previewMaxMessage || !bytes.Equal(raw[:laneNonceBytes], token[:]) {
		return
	}
	d := raw[laneNonceBytes:]
	seq := binary.BigEndian.Uint64(d)
	g := previewGeometry{binary.BigEndian.Uint64(d[8:]), image.Pt(int(binary.BigEndian.Uint16(d[16:])), int(binary.BigEndian.Uint16(d[18:])))}
	d = raw[previewHeader:]
	p.mu.Lock()
	defer p.mu.Unlock()
	if seq <= p.reliable || p.geometry != g {
		return
	}
	for len(d) >= previewTileHeader {
		o := image.Pt(int(binary.BigEndian.Uint16(d)), int(binary.BigEndian.Uint16(d[2:])))
		n := binary.BigEndian.Uint32(d[4:])
		d = d[previewTileHeader:]
		if n == 0 || uint64(n) > uint64(len(d)) {
			break
		}
		data := d[:int(n)]
		d = d[int(n):]
		if o.X%previewSide != 0 || o.Y%previewSide != 0 || !o.In(image.Rectangle{Max: g.size}) || seq <= p.visible[o] {
			continue
		}
		old := p.pending[o]
		if seq <= old.seq || int(n) > previewMaxPending-p.bytes+len(old.tile.Data) {
			continue
		}
		r := g.cell(o)
		cfg, e := jpeg.DecodeConfig(bytes.NewReader(data))
		if e != nil || cfg.Width != r.Dx() || cfg.Height != r.Dy() {
			continue
		}
		p.pending[o] = previewPaint{seq, RasterRect{Rect: r, Codec: RasterJPEG, Data: bytes.Clone(data)}}
		p.bytes += int(n) - len(old.tile.Data)
		select {
		case p.changed <- struct{}{}:
		default:
		}
	}
}
func (p *previewReceiver) take() *PreviewUpdate {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.pending) == 0 {
		return nil
	}
	out := &PreviewUpdate{}
	for o, next := range p.pending {
		if next.seq > p.reliable && next.seq > p.visible[o] {
			out.Rects = append(out.Rects, next.tile)
			p.visible[o] = next.seq
		}
	}
	clear(p.pending)
	p.bytes = 0
	if len(out.Rects) == 0 {
		return nil
	}
	return out
}
func (p *previewReceiver) confirm(g previewGeometry, seq uint64) *PreviewUpdate {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reliable = seq
	if p.geometry != g {
		p.geometry = g
		clear(p.pending)
		clear(p.visible)
		p.bytes = 0
		return &PreviewUpdate{Reset: true}
	}
	var clearRects []image.Rectangle
	for o, old := range p.visible {
		if old <= seq {
			clearRects = append(clearRects, g.cell(o))
			delete(p.visible, o)
		}
	}
	for o, next := range p.pending {
		if next.seq <= seq {
			p.bytes -= len(next.tile.Data)
			delete(p.pending, o)
		}
	}
	if len(clearRects) == 0 {
		return nil
	}
	return &PreviewUpdate{Clear: clearRects}
}
