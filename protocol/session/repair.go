package session

import (
	"encoding/binary"
	"image"
	"time"

	"github.com/VaalaCat/go-desktop/frame"
)

// Large exact repairs are atomic at the decoder, but interruptible on the
// wire. A chunk is not a visual update and never changes the reference or
// advances a preview's reliable sequence. The producer may supersede the
// transaction before sending its final chunk. The existing exact codec,
// including retained anchors and predictive references, remains unchanged.
const (
	visualRepairChunk byte = 6
	repairChunkHeader      = visualHeader + 8 // mode + total, offset
)

type repairTransfer struct {
	target       frame.PixelFrame
	packet       []byte // complete exact payload (no visual header)
	offset       int
	budget       int
	startupProbe bool
}

func (r *repairTransfer) next() (out []byte, complete bool) {
	size := min(r.budget-repairChunkHeader, len(r.packet)-r.offset)
	out = make([]byte, repairChunkHeader+size)
	out[0] = visualRepairChunk
	binary.BigEndian.PutUint32(out[4:], uint32(len(r.packet)))
	binary.BigEndian.PutUint32(out[8:], uint32(r.offset))
	copy(out[repairChunkHeader:], r.packet[r.offset:r.offset+size])
	r.offset += size
	return out, r.offset == len(r.packet)
}

// stillCurrent also tolerates duplicate acquisitions: hosts may publish
// fresh sequence numbers while an unchanged desktop is being repaired.
func (r *repairTransfer) stillCurrent(f frame.PixelFrame, bounds image.Rectangle) bool {
	if f.Generation != r.target.Generation || r.target.Buffer.Bounds() != bounds || f.Sequence < r.target.Sequence {
		return false
	}
	if f.Sequence == r.target.Sequence {
		return true
	}
	dirty, known := f.DamageSince(r.target.Sequence)
	if known {
		for _, rect := range dirty {
			if rect.Empty() || !rect.In(bounds) {
				known = false
				break
			}
		}
	}
	if !known {
		dirty = []image.Rectangle{bounds}
	}
	return jpegChangedPixels(r.target.Buffer, f.Buffer, dirty) == 0
}

func (r *rateController) repairBudget() int {
	// On a responsive LAN retain the normal full repair. Only bounded
	// writes with measured pressure justify extra picture round trips.
	if r == nil {
		return 0
	}
	budget := r.pictureBudget()
	if budget >= normalJPEGEntryBytes {
		return 0
	}
	// Credit is normally two replies, so one latency-budget-sized
	// fragment can leave a high-RTT link idle waiting for the next
	// request. Allow up to two intervals per fragment to preserve
	// throughput while still bounding obsolete work.
	return min(normalJPEGEntryBytes, 2*budget)
}

type repairReceiver struct {
	total int
	body  []byte
}

// accept either returns a complete normal visual packet or no packet.
// Nonchunk messages replace any incomplete repair, with no decoder mutation.
// The complete packet is still subject to its usual checksum, baseline and
// geometry validation by the normal exact decoder.
func (r *repairReceiver) accept(p []byte, limit int, negotiated bool) ([]byte, error) {
	if len(p) == 0 {
		return nil, protocolError("viewer.repair_empty")
	}
	if p[0] != visualRepairChunk {
		*r = repairReceiver{}
		return p, nil
	}
	if !negotiated || len(p) <= repairChunkHeader || p[1]|p[2]|p[3] != 0 {
		return nil, protocolError("viewer.repair_header length=%d", len(p))
	}
	total := uint64(binary.BigEndian.Uint32(p[4:]))
	offset := uint64(binary.BigEndian.Uint32(p[8:]))
	part := p[repairChunkHeader:]
	if limit < visualHeader+minFramePayload || total < minFramePayload || total > uint64(limit-visualHeader) || offset >= total || uint64(len(part)) > total-offset {
		return nil, protocolError("viewer.repair_bounds total=%d offset=%d length=%d limit=%d", total, offset, len(part), limit)
	}
	if offset == 0 {
		// Do not allocate the claimed full size on receipt of one small chunk.
		r.total = int(total)
		r.body = append(make([]byte, visualHeader, visualHeader+len(part)), part...)
		r.body[0] = byte(VisualLossless)
	} else {
		if r.total != int(total) || len(r.body)-visualHeader != int(offset) {
			return nil, protocolError("viewer.repair_order expected=%d received=%d total=%d previous_total=%d", len(r.body)-visualHeader, offset, total, r.total)
		}
		r.body = append(r.body, part...)
	}
	if len(r.body)-visualHeader == r.total {
		out := r.body
		*r = repairReceiver{}
		return out, nil
	}
	return nil, nil
}

// Transfer chunks sample backpressure without masquerading as visual frames.
// A large repair consumes bandwidth, but should not artificially lower the
// session frame clock because it was divided into a number of wire messages.
func (r *rateController) observeRepairChunk(start, end time.Time, size, credit int, startupProbe bool) {
	r.refreshPictureLatency()
	elapsed := end.Sub(start)
	r.observePictureBudget(elapsed, size, false)
	// The calibration prefix is substantial. A single write exceeding
	// twice the target with a low observed goodput justifies a prompt
	// bounded response; it is direct writer pressure, not RTT feedback.
	if startupProbe && r.targetPictureLatency > 0 && size >= 32<<10 &&
		elapsed > 2*r.targetPictureLatency && r.writeGoodput > 0 &&
		budgetForGoodput(r.writeGoodput, r.targetPictureLatency) < normalJPEGEntryBytes {
		r.budgetBad = 2
	}
	r.lastSample, r.lastCredit = end, credit
	r.nextAt = end
}

// Keep feedback about an actual visual update, not each invisible wire
// fragment. For a completed repair delivery time starts with its first write.
type repairDelivery struct {
	start time.Time
	bytes int
}

func (r *repairDelivery) sent(f *feedbackTracker, id uint32, wireBytes int, payload []byte, now time.Time) {
	if len(payload) > repairChunkHeader && payload[0] == visualRepairChunk {
		total := int(binary.BigEndian.Uint32(payload[4:]))
		offset := int(binary.BigEndian.Uint32(payload[8:]))
		if offset == 0 {
			*r = repairDelivery{start: now}
		}
		r.bytes += wireBytes
		if offset+len(payload)-repairChunkHeader < total {
			return
		}
		f.sent(id, r.bytes, r.start)
	} else {
		f.sent(id, wireBytes, now)
	}
	*r = repairDelivery{}
}
