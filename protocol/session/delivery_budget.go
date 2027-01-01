package session

import "time"

const deliveryReferenceAge = 5 * time.Second

// deliveryBudget estimates only the *size-dependent* part of visual delivery
// time. A small recent consumed update provides a reference that includes
// propagation, the reverse control path and local scheduling. Consumer time
// is subtracted by duration (not clock synchronization). A stable 300ms RTT
// therefore doesn't look like a 300ms picture transfer. Since this is not a
// transport congestion controller, use repeated evidence and short expiry;
// local blocked writes remain an independent, faster pressure signal.
type deliveryBudget struct {
	seen       uint32
	refBytes   int
	refDelay   time.Duration
	refAt      time.Time
	estimate   float64
	evidenceAt time.Time
	slow, fast int
	fastBytes  int
}

func budgetForGoodput(goodput float64, target time.Duration) int {
	return max(8<<10, min(normalJPEGEntryBytes, int(goodput*target.Seconds()*0.8)))
}

func (d *deliveryBudget) observe(v VisualFeedback, now time.Time, target time.Duration) {
	if v.DeliveryID <= d.seen || v.Stage != VisualConsumed || target <= 0 {
		return
	}
	d.seen = v.DeliveryID
	if v.Bytes <= 0 || v.DeliveryTime < v.ConsumerTime || v.ConsumerTime < 0 {
		return
	}
	delay := v.DeliveryTime - v.ConsumerTime
	// A new small sample refreshes the path reference without interpreting
	// its absolute duration as either throughput or congestion.
	if v.Bytes <= 32<<10 {
		if d.refAt.IsZero() || now.Sub(d.refAt) > deliveryReferenceAge || delay < d.refDelay || v.Bytes <= d.refBytes*2 {
			d.refBytes, d.refDelay, d.refAt = v.Bytes, delay, now
		}
		return
	}
	if d.refAt.IsZero() || now.Sub(d.refAt) > deliveryReferenceAge || v.Bytes-d.refBytes < 16<<10 {
		return
	}
	delta := delay - d.refDelay
	// A small or negative difference is evidence only for a sufficiently
	// substantial transfer. Ignore near-zero deltas when estimating a rate.
	if delta <= target/3 {
		if d.fast == 0 {
			d.fastBytes = v.Bytes
		} else {
			d.fastBytes = min(d.fastBytes, v.Bytes)
		}
		d.fast = min(3, d.fast+1)
		d.evidenceAt = now
		if d.fast >= 3 || d.slow < 2 {
			d.slow = 0
			d.estimate = 0
		}
		return
	}
	if delta <= target {
		d.fast = 0
		if d.slow < 2 {
			d.slow = 0
			d.estimate = 0
		}
		return
	}
	estimate := float64(v.Bytes-d.refBytes) / delta.Seconds()
	if d.estimate == 0 || estimate < d.estimate {
		d.estimate = estimate
	} else {
		d.estimate = .75*d.estimate + .25*estimate
	}
	d.evidenceAt = now
	d.fast = 0
	d.slow = min(2, d.slow+1)
}

func (d *deliveryBudget) budget(now time.Time, target time.Duration) int {
	if d.slow < 2 || d.estimate <= 0 || now.Sub(d.evidenceAt) > deliveryReferenceAge || target <= 0 {
		return normalJPEGEntryBytes
	}
	return budgetForGoodput(d.estimate, target)
}

// Only suppress density-based lossiness when recent real feedback shows that
// multiple substantial exact writes were cheap even after accounting for RTT.
// Do not suppress video or JPEG merely from a fast local socket write.
func (d *deliveryBudget) canSustain(bytes int, now time.Time, target time.Duration) bool {
	return target > 0 && d.fast >= 3 && now.Sub(d.evidenceAt) <= deliveryReferenceAge && bytes <= 2*d.fastBytes
}

func (r *rateController) updateDeliveryBudget(now time.Time) {
	if r.feedback == nil || r.targetPictureLatency <= 0 {
		return
	}
	v := r.feedback.snapshot()[0]
	if v.DeliveryID <= r.delivery.seen {
		return
	}
	r.delivery.observe(v, now, r.targetPictureLatency)
	if budget := r.delivery.budget(now, r.targetPictureLatency); budget < normalJPEGEntryBytes && v.Bytes > budget*2 {
		r.quality = max(r.minQuality, r.quality-5)
	}
}
