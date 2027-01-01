package session

import (
	"context"
	"image"
	"sync/atomic"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/internal/visual"
)

// PacingPolicy optionally bounds picture refresh and adapts the lossy encoder
// budget to observed transport/consumer pressure. With AllowJPEG, nil enables
// interactive defaults. Without a hybrid policy nil retains pull-driven exact
// behavior. No new wire capabilities are required.
// The configured VideoFPS and VideoBitrate are ceilings (default 30 and
// 4 Mbps when omitted). The policy never changes exact encoding quality.
// Picture credit stays bounded by the existing negotiated session window.
type PacingPolicy struct {
	MinFPS     float64 // default min(5, configured FPS)
	MinBitrate int     // default 1/8 of configured bitrate (at least 1 kbps)
	// MinJPEGQuality applies only to an already negotiated lossy JPEG update.
	// Defaults to 55, or 40 with an active picture latency objective.
	// The quality ceiling is ServerConfig.JPEGQuality (default 80).
	MinJPEGQuality int
	// TargetPictureLatency optionally budgets picture bytes under sustained
	// transport backpressure. It allows a negotiated hybrid JPEG path to
	// choose temporary lossy updates earlier than its normal density rule.
	// Zero selects the automatic interactive objective when AllowJPEG is true,
	// otherwise no objective. A positive value explicitly favors responsiveness
	// even before transport evidence is available. DisablePictureLatency opts
	// out of the automatic objective (normal sustained-motion policy remains).
	// This is a byte/time budget, not a guarantee of end-to-end latency.
	TargetPictureLatency  time.Duration
	DisablePictureLatency bool
	// MinOutputScale is a network-only multiplier applied to the user's
	// requested viewport size. Defaults to 50; 100 disables adaptation.
	// Only negotiated, lossy-capable, explicitly scalable views use it.
	MinOutputScale int
	// OnSample runs on the picture worker after a completed successful
	// write. It must return promptly; it sees metadata, never pixels.
	OnSample func(PacingSample)
}

// PacingSample describes locally observed pressure, not RTT, displayed-frame
// latency, or a transport delivery acknowledgement. OutstandingRequests is
// the number of picture credits still queued/arriving at write completion.
// WriteTime includes writer-lock contention and blocking transport writes;
// a buffered transport may accept data before it has reached the receiver.
// ServiceTime includes source waiting, encoding and writing (not CPU time).
// CodecTime measures time inside video encoder calls (including driver waits).
// CreditWait measures the local idle interval
// before a new picture request when there was no outstanding credit at the
// previous successful write; it can include consumer/app pacing or RTT.
// TargetBitrate is a budget, not measured encoder bitrate: legacy encoders
// with neither a configurable factory nor a live bitrate setter may only
// benefit from frame pacing.
type PacingSample struct {
	PayloadBytes, OutstandingRequests int
	WriteTime, ServiceTime, CodecTime time.Duration
	CreditWait                        time.Duration
	TargetFPS                         float64
	TargetBitrate, JPEGQuality        int
	OutputScale                       int // percentage of the user-requested resolution
	JPEGEntryBytes                    int // exact-payload threshold for considering earlier negotiated JPEG
	// Feedback is the most recent new sample at each stage, when available.
	Feedback [3]VisualFeedback
}

type rateController struct {
	minFPS, maxFPS, fps             float64
	minRate, maxRate, bitrate       int
	minQuality, maxQuality, quality int
	targetPictureLatency            time.Duration
	proactiveLatency                bool
	initialProbeUsed                bool
	delivery                        deliveryBudget
	resolution                      visual.ResolutionBudget
	resolutionSink                  desktop.AdaptiveOutputSizer
	appliedScale                    int
	resolutionSize                  image.Point
	latencyOverride                 *atomic.Int64
	defaultMinJPEGQuality           bool
	writeGoodput                    float64 // bytes/s inferred from blocked writes
	budgetBad, budgetGood           int
	bad, good                       int
	codecTime, creditWait           time.Duration
	lastCredit                      int
	lastSample, lastChange, nextAt  time.Time
	onSample                        func(PacingSample)
	timer                           *time.Timer
	feedback                        *feedbackTracker
	feedbackSeen                    [3]uint32
}

func newRateController(cfg ServerConfig) *rateController {
	if cfg.DisablePacing {
		return nil
	}
	p := cfg.Pacing
	if p == nil {
		if !cfg.AllowJPEG || cfg.NativeVideoOnly {
			return nil
		}
		p = &PacingPolicy{}
	}
	target := p.TargetPictureLatency
	proactive := target > 0
	if p.DisablePictureLatency {
		target, proactive = 0, false
	} else if target == 0 && cfg.AllowJPEG && !cfg.NativeVideoOnly {
		target = 120 * time.Millisecond
	}
	fps := cfg.VideoFPS
	if !(fps >= 1 && fps <= 120) {
		fps = 30
	}
	bitrate := cfg.VideoBitrate
	if bitrate < 1000 || bitrate > 100_000_000 {
		bitrate = 4_000_000
	}
	minFPS := p.MinFPS
	if !(minFPS >= 1 && minFPS <= fps) {
		minFPS = min(5, fps)
	}
	minRate := p.MinBitrate
	if minRate < 1000 || minRate > bitrate {
		minRate = max(1000, bitrate/8)
	}
	maxQuality := normalizeJPEGQuality(cfg.JPEGQuality)
	minQuality := p.MinJPEGQuality
	defaultMinQuality := minQuality < 1 || minQuality > 100
	if defaultMinQuality {
		minQuality = 55
		if target > 0 {
			minQuality = 40
		}
	}
	minQuality = min(minQuality, maxQuality)
	if target > 0 {
		target = max(25*time.Millisecond, min(target, 2*time.Second))
	}
	return &rateController{resolution: visual.NewResolutionBudget(p.MinOutputScale), appliedScale: 100, targetPictureLatency: target, proactiveLatency: proactive, defaultMinJPEGQuality: defaultMinQuality, minFPS: minFPS, maxFPS: fps, fps: fps, minRate: minRate, maxRate: bitrate, bitrate: bitrate, minQuality: minQuality, maxQuality: maxQuality, quality: maxQuality, onSample: p.OnSample}
}

func validPictureLatency(target time.Duration) bool {
	return target == 0 || target >= 25*time.Millisecond && target <= 2*time.Second
}

// Only the picture worker updates pacing state. An idle request checks the
// most recent override when it resumes, just before selecting a picture.
func (r *rateController) refreshPictureLatency() {
	if r.latencyOverride == nil {
		return
	}
	value := r.latencyOverride.Load()
	if value == 0 {
		return
	}
	target := time.Duration(value - 1)
	proactive := target > 0
	if target == r.targetPictureLatency && proactive == r.proactiveLatency {
		return
	}
	r.targetPictureLatency, r.proactiveLatency = target, proactive
	r.budgetBad, r.budgetGood, r.writeGoodput = 0, 0, 0
	r.delivery = deliveryBudget{}
	if target == 0 {
		r.resolution.Restore(time.Now())
	}
	if r.defaultMinJPEGQuality {
		minQuality := 55
		if r.targetPictureLatency > 0 {
			minQuality = 40
		}
		r.minQuality = min(r.maxQuality, minQuality)
		r.quality = max(r.quality, r.minQuality)
	}
}

func (r *rateController) interval() time.Duration {
	return time.Duration(float64(time.Second) / r.fps)
}

// beginPicture is called when the worker receives an outstanding picture
// request, before intentional pacing. With the existing pull window, a
// period with no credit can indicate slow consumption or a slower request
// cadence. It is not a network ACK and must not lower image quality by itself.
func (r *rateController) beginPicture(now time.Time) {
	if r == nil {
		return
	}
	r.creditWait, r.codecTime = 0, 0
	if !r.lastSample.IsZero() && r.lastCredit == 0 {
		r.creditWait = now.Sub(r.lastSample)
	}
}

// wait runs before acquiring pixels or a native surface. The source's latest
// immutable snapshot is selected after pacing; no texture is pinned and no
// already-encoded delta or predictive picture is dropped.
func (r *rateController) wait(ctx context.Context) error {
	if r == nil {
		return nil
	}
	if d := time.Until(r.nextAt); d > 0 {
		if r.timer == nil {
			r.timer = time.NewTimer(d)
		} else {
			r.timer.Reset(d) // previous expiration consumed, or stopped on cancellation
		}
		select {
		case <-ctx.Done():
			r.timer.Stop()
			return ctx.Err()
		case <-r.timer.C:
		}
	}
	return ctx.Err()
}

func normalizeJPEGQuality(q int) int {
	if q == 0 {
		return 80
	}
	return max(1, min(100, q))
}
func (r *rateController) jpegQuality(configured int) int {
	if r == nil {
		return normalizeJPEGQuality(configured)
	}
	return r.quality
}

const normalJPEGEntryBytes = 128 << 10

// jpegEntryBudget is conservative until multiple substantive writes exceed
// the latency objective. Small writes and a slow client's request cadence
// alone cannot activate the low-latency lossy policy.
func (r *rateController) jpegEntryBudget() int { return r.pictureBudget() }

// pictureBudget is the transport-side byte budget, independent of codec.
func (r *rateController) pictureBudget() int {
	if r == nil {
		return normalJPEGEntryBytes
	}
	r.refreshPictureLatency()
	if r.targetPictureLatency <= 0 {
		return normalJPEGEntryBytes
	}
	r.updateDeliveryBudget(time.Now())
	budget := normalJPEGEntryBytes
	if r.budgetBad >= 2 && r.writeGoodput > 0 {
		budget = budgetForGoodput(r.writeGoodput, r.targetPictureLatency)
	}
	return min(budget, r.delivery.budget(time.Now(), r.targetPictureLatency))
}

func (r *rateController) observePictureBudget(elapsed time.Duration, bytes int, idle bool) {
	if r.targetPictureLatency <= 0 {
		return
	}
	if idle {
		r.budgetBad, r.budgetGood, r.writeGoodput = 0, 0, 0
	}
	if bytes < 4096 {
		// Small markers cannot establish a fast or slow transport.
		return
	}
	if elapsed > r.targetPictureLatency {
		goodput := float64(bytes) / elapsed.Seconds()
		if r.writeGoodput == 0 {
			r.writeGoodput = goodput
		} else if goodput < r.writeGoodput {
			// Fast downward convergence matters when a good LAN abruptly
			// becomes a weak link: an old high-rate sample must not mask
			// a newly completed multi-second blocked write.
			r.writeGoodput = goodput
		} else {
			r.writeGoodput = r.writeGoodput*0.75 + goodput*0.25
		}
		r.budgetBad = min(r.budgetBad+1, 2)
		// An explicit latency target can react to one exceptionally long,
		// substantial blocked picture. Waiting several seconds for another
		// full-size reply would itself violate the responsiveness objective.
		if bytes >= 64<<10 && elapsed >= 5*r.targetPictureLatency {
			r.budgetBad = 2
		}
		r.budgetGood = 0
	} else if elapsed <= r.targetPictureLatency/3 && (r.budgetBad < 2 || float64(bytes)/max(elapsed.Seconds(), 0.000001) >= 2*r.writeGoodput) {
		if r.budgetBad < 2 {
			r.budgetBad, r.writeGoodput = 0, 0
		}
		r.budgetGood = min(r.budgetGood+1, 4)
		if r.budgetGood == 4 {
			r.budgetBad, r.writeGoodput = 0, 0
		}
	} else {
		r.budgetGood = 0
		if r.budgetBad < 2 {
			r.budgetBad, r.writeGoodput = 0, 0
		}
	}
}

// observe uses blocking writes and credit as pressure signals, not inferred
// RTT. Sparse/dormant updates do not accumulate "good" samples: there has
// been no sustained load with which to probe a larger budget. Reductions
// react faster than increases; both are clamped and have a cooldown. A
// long-lived exact desktop may lower cadence but never become lossy.
func (r *rateController) observe(workStart, writeStart, end time.Time, bytes, credit int, lossy bool) {
	if r == nil {
		return
	}
	r.refreshPictureLatency()
	elapsed := end.Sub(writeStart)
	period := r.interval()
	writePressure := elapsed >= max(10*time.Millisecond, 3*period/4) && (credit > 0 || elapsed >= period)
	codecPressure := lossy && r.codecTime >= period
	creditPressure := r.creditWait >= 3*period/2 && credit == 0
	r.updateDeliveryBudget(end)
	var feedback [3]VisualFeedback
	var consumerPressure bool
	if r.feedback != nil {
		for i, sample := range r.feedback.snapshot() {
			if sample.DeliveryID <= r.feedbackSeen[i] {
				continue
			}
			r.feedbackSeen[i] = sample.DeliveryID
			feedback[i] = sample
			// Slow local consumption/presentation means lower cadence.
			// Never infer congestion or reduce fidelity from long RTT alone.
			if sample.ConsumerTime > max(2*period, 50*time.Millisecond) {
				consumerPressure = true
			}
		}
	}
	// A long *write* is pressure, not an idle sample. Use time before
	// the current write to identify inactivity, otherwise consecutive
	// multi-second replies continually reset the congestion streak.
	idleGap := r.lastSample.IsZero() || writeStart.Sub(r.lastSample) > max(time.Second, 4*period)
	r.observePictureBudget(elapsed, bytes, idleGap)
	// A latency objective budgets bytes as well as cadence. Reduce the
	// quality of the next authorized JPEG candidate promptly if a costly
	// write still exceeded that budget. Never affect exact raster tiles.
	budget := r.jpegEntryBudget()
	latencyReduction := r.targetPictureLatency > 0 && budget < normalJPEGEntryBytes && elapsed > r.targetPictureLatency && bytes > budget
	if latencyReduction {
		drop := max(5, min(15, int(6*(float64(bytes)/float64(budget)-1))))
		r.quality = max(r.minQuality, r.quality-drop)
	}
	if idleGap {
		r.bad, r.good = 0, 0
	}
	if !idleGap || writePressure || codecPressure || consumerPressure {
		switch {
		case writePressure || codecPressure || creditPressure || consumerPressure:
			r.bad = min(r.bad+1, 3)
			r.good = 0
		case elapsed <= 9*period/20 && r.codecTime <= period/2 && r.creditWait <= period/2:
			r.good = min(r.good+1, 12)
			r.bad = 0
		default:
			r.bad, r.good = 0, 0
		}
	}
	r.lastSample, r.lastCredit = end, credit
	since := end.Sub(r.lastChange)
	if r.bad >= 3 && (r.lastChange.IsZero() || since >= 400*time.Millisecond) {
		r.bad = 0
		r.lastChange = end
		r.fps = max(r.minFPS, r.fps*.8)
		// Tiny writes can be slow because of scheduling or fixed latency.
		// Do not infer available bitrate from those samples.
		if writePressure && lossy && bytes >= 4096 {
			capacity := int(min(float64(r.maxRate), float64(bytes)*8/elapsed.Seconds()))
			r.bitrate = max(r.minRate, min(r.bitrate*3/4, capacity*4/5))
			if !latencyReduction {
				r.quality = max(r.minQuality, r.quality-5)
			}
		}
	} else if r.good >= 12 && (r.lastChange.IsZero() || since >= time.Second) {
		r.good = 0
		r.lastChange = end
		r.fps = min(r.maxFPS, r.fps+max(1, r.fps*.1))
		r.bitrate = min(r.maxRate, r.bitrate+max(1000, r.bitrate/8))
		r.quality = min(r.maxQuality, r.quality+5)
	}
	// Time already spent waiting for, encoding and delivering the previous
	// acquisition counts toward pacing. An idle source needs no extra delay.
	r.nextAt = workStart.Add(r.interval())
	// Resolution is a last resort. Small rectangles, exact text, codec
	// stalls and RTT by themselves do not justify a blurrier desktop.
	if r.resolutionSink != nil && r.targetPictureLatency > 0 && lossy && bytes >= 4096 {
		qualityReduced := r.quality <= r.minQuality+10 || r.bitrate <= r.minRate+r.minRate/2
		oversized := budget < normalJPEGEntryBytes && bytes > max(24<<10, 2*budget)
		sizeUseful := int64(r.resolutionSize.X)*int64(r.resolutionSize.Y) > 320*240
		stressed := qualityReduced && oversized && sizeUseful
		recovered := budget >= normalJPEGEntryBytes && elapsed <= r.targetPictureLatency/3
		r.resolution.Observe(end, stressed, recovered)
	}
	if r.onSample != nil {
		r.onSample(PacingSample{PayloadBytes: bytes, OutstandingRequests: credit, WriteTime: elapsed, ServiceTime: end.Sub(workStart), CodecTime: r.codecTime, CreditWait: r.creditWait, TargetFPS: r.fps, TargetBitrate: r.bitrate, JPEGQuality: r.quality, OutputScale: r.appliedScale, JPEGEntryBytes: r.jpegEntryBudget(), Feedback: feedback})
	}
}

func lossyPicture(k kind, payload []byte) bool {
	if k == getVideo {
		return true
	}
	if k != getVisual || len(payload) == 0 {
		return false
	}
	m := VisualMode(payload[0])
	return m == VisualVideo || m == VisualRegion || m == VisualRaster
}

// Calibrate a large initial exact delta with one bounded reliable prefix.
// This does not assume that propagation delay implies poor throughput or
// reduce LAN fidelity. If the writer accepts the prefix quickly, the next
// fragment completes the ordinary exact picture. On a slow writer a newer
// acquisition may supersede it, now with measured byte-budget pressure.
func (r *rateController) initialExactProbe() bool {
	if r == nil {
		return false
	}
	r.refreshPictureLatency()
	if r.targetPictureLatency <= 0 || r.proactiveLatency || r.initialProbeUsed {
		return false
	}
	r.initialProbeUsed = true
	return true
}

// applyResolution runs at a complete visual boundary (or stationary recovery),
// never mutates a physical display and never overwrites manual output limits.
func (r *rateController) applyResolution(ctx context.Context) error {
	if r == nil || r.resolutionSink == nil {
		return nil
	}
	r.refreshPictureLatency()
	scale := r.resolution.Scale()
	if scale == r.appliedScale {
		return nil
	}
	if err := r.resolutionSink.SetAdaptiveOutputScale(ctx, scale); err != nil {
		return err
	}
	r.appliedScale = scale
	return nil
}

func (r *rateController) idleResolution(ctx context.Context, stationary bool) (bool, time.Duration, error) {
	if r == nil || r.resolutionSink == nil {
		return false, 0, nil
	}
	restore, delay := r.resolution.Idle(time.Now(), stationary)
	if restore {
		return true, 0, r.applyResolution(ctx)
	}
	return false, delay, nil
}
