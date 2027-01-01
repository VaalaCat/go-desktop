package session

import (
	"bytes"
	"context"
	"encoding/binary"
	"hash/maphash"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"sort"
	"sync"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/visual"
)

// PreviewConfig selects when congestion should enable independent raster tiles.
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
// Apply Reset/Clear before Rects. If raster decoding is asynchronous, discard
// its result if a later change cleared or replaced that cell in the meantime.
type PreviewUpdate struct {
	Reset bool
	Clear []image.Rectangle
	Rects []RasterRect
}

const (
	previewSide            = 128
	previewHeader          = laneNonceBytes + 8 + 8 + 2 + 2 + 2 + 4
	previewTileHeader      = 2 + 2 + 1 + 4 // grid origin, RasterCodec, payload length
	previewReliableHeader  = 16            // reliable reply number and source geometry generation
	previewMaxMessage      = 256 << 10
	previewMaxPending      = 512 << 10
	previewCellsPerMessage = 64
	previewIdleRelease     = 100 * time.Millisecond
	previewConnectionPoll  = 25 * time.Millisecond
)

type previewGeometry struct {
	generation uint64
	size       image.Point
}

func (g previewGeometry) cell(p image.Point) image.Rectangle {
	return g.cellWithSide(p, previewSide)
}
func (g previewGeometry) cellWithSide(p image.Point, side int) image.Rectangle {
	return image.Rectangle{Min: p, Max: image.Pt(min(p.X+side, g.size.X), min(p.Y+side, g.size.Y))}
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
func (b *previewBacklog) acknowledge(id uint64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if id != b.ackID+1 || id > b.sentID {
		return protocolError("host.visual_ack expected=%d received=%d sent=%d", b.ackID+1, id, b.sentID)
	}
	r := b.outstanding[0]
	b.bytes -= r.bytes
	b.ackSequence = r.sequence
	b.outstanding = b.outstanding[1:]
	b.ackID = id
	b.notify()
	return nil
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

type previewCell struct {
	hash, sequence uint64
	content        visual.Content
}

func (s *Server) sendPreviews(pauses *visualPause, token [laneNonceBytes]byte, b *previewBacklog) {
	lane, threshold := b.lane, b.threshold
	var geometry previewGeometry
	var scanned uint64
	var side, lastLimit int
	var oversize bool
	var epoch uint32
	var seen map[image.Point]previewCell
	var sent map[image.Point]uint64
	var candidates []image.Point
	var changed <-chan struct{}
	seed := maphash.MakeSeed()
	for {
		ctx, _, err := pauses.wait()
		if err != nil {
			return
		}
		backlog, ack, base, progress := b.snapshot()
		if backlog <= threshold || base.Buffer == nil {
			select {
			case <-ctx.Done():
			case <-progress:
			}
			continue
		}
		if err := lane.WaitSend(ctx); err != nil {
			if ctx.Err() != nil {
				continue
			}
			return
		}
		limit := min(lane.MaxDatagramSize(), previewMaxMessage)
		if limit <= previewHeader+previewTileHeader {
			// A connection can disappear after WaitSend has returned, or
			// the host may temporarily advertise a positive but tiny MTU.
			waitPreviewCongestion(ctx, progress, nil, previewConnectionPoll)
			continue
		}
		// The slot can take time to open. Recheck backlog, then sample the newest
		// capture, never a backlog of already encoded raster tiles.
		backlog, ack, base, _ = b.snapshot()
		if backlog <= threshold {
			continue
		}
		f, ch, err := b.readPixels(ctx, s.Source)
		if err != nil {
			if ctx.Err() != nil {
				continue
			}
			return
		}
		changed = ch
		g := geometryOf(f)
		if g != geometryOf(base) || f.Sequence <= ack {
			waitPreviewChange(ctx, progress, changed)
			continue
		}
		nextSide := previewGridSide(limit)
		if g != geometry || seen == nil || side != nextSide {
			geometry, scanned, side = g, 0, nextSide
			epoch++
			if epoch == 0 {
				epoch = 1
			}
			seen = make(map[image.Point]previewCell)
			sent = make(map[image.Point]uint64)
			for y := 0; y < g.size.Y; y += side {
				for x := 0; x < g.size.X; x += side {
					p := image.Pt(x, y)
					h := previewHash(base.Buffer, g.cellWithSide(p, side), seed)
					seen[p] = previewCell{hash: h, sequence: base.Sequence}
					sent[p] = h
				}
			}
		}
		if f.Sequence != scanned || lastLimit != limit {
			scanned, lastLimit = f.Sequence, limit
			oversize = false
			candidates = candidates[:0]
			for y := 0; y < g.size.Y; y += side {
				for x := 0; x < g.size.X; x += side {
					p := image.Pt(x, y)
					rect := g.cellWithSide(p, side)
					h := previewHash(f.Buffer, rect, seed)
					if old := seen[p]; h != old.hash {
						seen[p] = previewCell{hash: h, sequence: f.Sequence, content: visual.Classify(f.Buffer, rect)}
					}
					if h != sent[p] && seen[p].sequence > ack {
						candidates = append(candidates, p)
					}
				}
			}
			// Prioritize small/UI changes over constantly changing photo cells,
			// then newest changes within each class.
			sort.SliceStable(candidates, func(i, j int) bool {
				a, b := seen[candidates[i]], seen[candidates[j]]
				if a.content != b.content {
					return a.content == visual.Structured
				}
				return a.sequence > b.sequence
			})
		}
		if len(candidates) == 0 {
			// A slot/MTU can change without another desktop acquisition.
			if oversize {
				waitPreviewCongestion(ctx, progress, changed, previewConnectionPoll)
			} else {
				waitPreviewChange(ctx, progress, changed)
			}
			continue
		}
		raw, processed, painted := packPreview(f, g, side, epoch, token, limit, candidates, seen)
		oversize = oversize || processed > len(painted)
		if len(painted) == 0 {
			// An oversized head tile is not allowed to block other cells,
			// or spin on an unchanged acquisition. Retry on new pixels/MTU.
			candidates = candidates[processed:]
			if len(candidates) == 0 {
				waitPreviewCongestion(ctx, progress, changed, previewConnectionPoll)
			}
			continue
		}
		if ctx.Err() == nil && lane.TrySend(raw) {
			b.previewSent(g, f.Sequence)
			for _, p := range painted {
				sent[p] = seen[p].hash
			}
			candidates = candidates[processed:]
		}
	}
}

// Do not require a 128px cell to fit a QUIC-size datagram. A changing
// path MTU changes the grid epoch; the receiver rejects earlier layouts.
func previewGridSide(limit int) int {
	switch {
	case limit >= 4<<10:
		return 128
	case limit >= 1800:
		return 64
	default:
		return 32
	}
}
func validPreviewSide(side int) bool { return side == 32 || side == 64 || side == 128 }

func packPreview(f frame.PixelFrame, g previewGeometry, side int, epoch uint32, token [laneNonceBytes]byte, limit int, candidates []image.Point, seen map[image.Point]previewCell) (raw []byte, processed int, painted []image.Point) {
	if limit <= previewHeader+previewTileHeader {
		return nil, len(candidates), nil
	}
	raw = make([]byte, previewHeader, limit)
	copy(raw, token[:])
	p := raw[laneNonceBytes:]
	binary.BigEndian.PutUint64(p, f.Sequence)
	binary.BigEndian.PutUint64(p[8:], g.generation)
	binary.BigEndian.PutUint16(p[16:], uint16(g.size.X))
	binary.BigEndian.PutUint16(p[18:], uint16(g.size.Y))
	binary.BigEndian.PutUint16(p[20:], uint16(side))
	binary.BigEndian.PutUint32(p[22:], epoch)
	fullBudget := limit - previewHeader - previewTileHeader
	for _, o := range candidates {
		if processed >= previewCellsPerMessage {
			break
		}
		r := g.cellWithSide(o, side)
		pixels := image.NewRGBA(r)
		for y := r.Min.Y; y < r.Max.Y; y++ {
			frame.SwapRedBlue(pixels.Pix[pixels.PixOffset(r.Min.X, y):], f.Buffer.Row(y, r.Min.X, r.Dx()), true)
		}
		codec, data := encodePreviewTile(pixels, seen[o].content, fullBudget)
		if len(data) == 0 {
			processed++
			continue
		}
		if len(data) > limit-len(raw)-previewTileHeader {
			break
		}
		raw = binary.BigEndian.AppendUint16(raw, uint16(o.X))
		raw = binary.BigEndian.AppendUint16(raw, uint16(o.Y))
		raw = append(raw, byte(codec))
		raw = binary.BigEndian.AppendUint32(raw, uint32(len(data)))
		raw = append(raw, data...)
		painted = append(painted, o)
		processed++
	}
	return raw, processed, painted
}

// An exact palette is a cheap representation for glyphs and flat UI. Do not
// quantize; if more than 256 colors are present, use the ordinary lossless PNG.
func previewPalette(pixels *image.RGBA) *image.Paletted {
	indices := make(map[uint32]uint8, 32)
	palette := make(color.Palette, 0, 32)
	indexed := image.NewPaletted(pixels.Rect, nil)
	for y := pixels.Rect.Min.Y; y < pixels.Rect.Max.Y; y++ {
		for x := pixels.Rect.Min.X; x < pixels.Rect.Max.X; x++ {
			offset := pixels.PixOffset(x, y)
			v := binary.LittleEndian.Uint32(pixels.Pix[offset:])
			index, ok := indices[v]
			if !ok {
				if len(palette) == 256 {
					return nil
				}
				index = uint8(len(palette))
				indices[v] = index
				palette = append(palette, color.RGBA{uint8(v), uint8(v >> 8), uint8(v >> 16), uint8(v >> 24)})
			}
			indexed.SetColorIndex(x, y, index)
		}
	}
	indexed.Palette = palette
	return indexed
}

func encodePreviewTile(pixels *image.RGBA, content visual.Content, budget int) (RasterCodec, []byte) {
	var exact, jpg bytes.Buffer
	if content == visual.Structured {
		var src image.Image = pixels
		if palette := previewPalette(pixels); palette != nil {
			src = palette
		}
		encoder := png.Encoder{CompressionLevel: png.BestSpeed}
		if err := encoder.Encode(&exact, src); err == nil && exact.Len() <= min(budget, 4096) {
			return RasterPNG, exact.Bytes()
		}
		// Compress more tightly only if the inexpensive encode missed the
		// datagram budget. This keeps small readable updates eligible.
		if exact.Len() > budget {
			exact.Reset()
			encoder.CompressionLevel = png.DefaultCompression
			if err := encoder.Encode(&exact, src); err == nil && exact.Len() <= min(budget, 4096) {
				return RasterPNG, exact.Bytes()
			}
		}
	}
	if budget < 512 {
		if exact.Len() > 0 && exact.Len() <= budget {
			return RasterPNG, exact.Bytes()
		}
		return 0, nil
	}
	for _, q := range []int{60, 40, 20} {
		jpg.Reset()
		if err := jpeg.Encode(&jpg, pixels, &jpeg.Options{Quality: q}); err != nil {
			break
		}
		if jpg.Len() <= budget {
			if exact.Len() > 0 && exact.Len() <= budget && exact.Len() <= 2*jpg.Len() {
				return RasterPNG, exact.Bytes()
			}
			return RasterJPEG, jpg.Bytes()
		}
	}
	if exact.Len() > 0 && exact.Len() <= budget {
		return RasterPNG, exact.Bytes()
	}
	return 0, nil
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
	mu           sync.Mutex
	changed      chan struct{}
	geometry     previewGeometry
	reliable     uint64
	gridSide     int
	gridEpoch    uint32
	resetPending bool
	pending      map[image.Point]previewPaint
	visible      map[image.Point]uint64
	bytes        int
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
	side := int(binary.BigEndian.Uint16(d[20:]))
	epoch := binary.BigEndian.Uint32(d[22:])
	if !validPreviewSide(side) || epoch == 0 {
		return
	}
	d = raw[previewHeader:]
	p.mu.Lock()
	defer p.mu.Unlock()
	if seq <= p.reliable || p.geometry != g || epoch < p.gridEpoch || epoch == p.gridEpoch && side != p.gridSide {
		return
	}
	for len(d) >= previewTileHeader {
		o := image.Pt(int(binary.BigEndian.Uint16(d)), int(binary.BigEndian.Uint16(d[2:])))
		codec := RasterCodec(d[4])
		n := binary.BigEndian.Uint32(d[5:])
		d = d[previewTileHeader:]
		if n == 0 || uint64(n) > uint64(len(d)) {
			break
		}
		data := d[:int(n)]
		d = d[int(n):]
		if o.X%side != 0 || o.Y%side != 0 || !o.In(image.Rectangle{Max: g.size}) || !codec.valid() {
			continue
		}
		r := g.cellWithSide(o, side)
		cfg, e := codec.decodeConfig(data)
		if e != nil || cfg.Width != r.Dx() || cfg.Height != r.Dy() {
			continue
		}
		if epoch > p.gridEpoch {
			p.gridEpoch, p.gridSide = epoch, side
			clear(p.pending)
			clear(p.visible)
			p.bytes = 0
			p.resetPending = true
		}
		if seq <= p.visible[o] {
			continue
		}
		old := p.pending[o]
		if seq <= old.seq || int(n) > previewMaxPending-p.bytes+len(old.tile.Data) {
			continue
		}
		p.pending[o] = previewPaint{seq, RasterRect{Rect: r, Codec: codec, Data: bytes.Clone(data)}}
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
	if len(p.pending) == 0 && !p.resetPending {
		return nil
	}
	out := &PreviewUpdate{Reset: p.resetPending}
	p.resetPending = false
	for o, next := range p.pending {
		if next.seq > p.reliable && next.seq > p.visible[o] {
			out.Rects = append(out.Rects, next.tile)
			p.visible[o] = next.seq
		}
	}
	clear(p.pending)
	p.bytes = 0
	sort.Slice(out.Rects, func(i, j int) bool {
		a, b := out.Rects[i], out.Rects[j]
		if a.Codec != b.Codec {
			return a.Codec == RasterPNG
		}
		if a.Rect.Min.Y != b.Rect.Min.Y {
			return a.Rect.Min.Y < b.Rect.Min.Y
		}
		return a.Rect.Min.X < b.Rect.Min.X
	})
	if len(out.Rects) == 0 && !out.Reset {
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
		p.gridEpoch, p.gridSide = 0, 0
		p.resetPending = false
		clear(p.pending)
		clear(p.visible)
		p.bytes = 0
		return &PreviewUpdate{Reset: true}
	}
	var clearRects []image.Rectangle
	for o, old := range p.visible {
		if old <= seq {
			clearRects = append(clearRects, g.cellWithSide(o, p.gridSide))
			delete(p.visible, o)
		}
	}
	for o, next := range p.pending {
		if next.seq <= seq {
			p.bytes -= len(next.tile.Data)
			delete(p.pending, o)
		}
	}
	if len(clearRects) == 0 && !p.resetPending {
		return nil
	}
	out := &PreviewUpdate{Clear: clearRects, Reset: p.resetPending}
	p.resetPending = false
	return out
}
