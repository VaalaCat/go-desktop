package rfb

import (
	"image"
	"time"
)

// AdaptiveVideoPolicy applies only to negotiated OpenH264 with a caller
// supplied encoder. It avoids video for sparse UI updates and repaints the
// exact lossless framebuffer after motion stops. Damage area is a conservative
// heuristic (dirty rectangles, not motion vectors); codec/device decisions
// remain with the caller. Zero fields select conservative defaults.
type AdaptiveVideoPolicy struct {
	EnterFraction float64
	ExitFraction  float64
	EnterFrames   int
	IdleRepair    time.Duration
}

func (p AdaptiveVideoPolicy) normalized() AdaptiveVideoPolicy {
	if !(p.EnterFraction > 0 && p.EnterFraction <= 1) {
		p.EnterFraction = .35
	}
	if !(p.ExitFraction > 0 && p.ExitFraction <= p.EnterFraction) {
		p.ExitFraction = p.EnterFraction * .5
	}
	if p.EnterFrames < 1 {
		p.EnterFrames = 3
	}
	if p.EnterFrames > 60 {
		p.EnterFrames = 60
	}
	if p.IdleRepair <= 0 {
		p.IdleRepair = 250 * time.Millisecond
	}
	if p.IdleRepair < 10*time.Millisecond {
		p.IdleRepair = 10 * time.Millisecond
	}
	return p
}

type adaptiveVideoState struct {
	dense int
	last  time.Time
}

func (s *adaptiveVideoState) choose(p AdaptiveVideoPolicy, active, incremental bool, dirty []image.Rectangle, bounds image.Rectangle, now time.Time) (video, repair bool) {
	if !incremental {
		s.dense = 0
		return false, active
	}
	if len(dirty) == 0 {
		if active && !s.last.IsZero() && now.Sub(s.last) >= p.IdleRepair {
			s.dense = 0
			return false, true
		}
		return active, false
	}
	var area int64
	for _, r := range dirty {
		r = r.Intersect(bounds)
		area += int64(r.Dx()) * int64(r.Dy())
	}
	total := int64(bounds.Dx()) * int64(bounds.Dy())
	fraction := float64(area) / float64(max(1, total))
	if active {
		if fraction < p.ExitFraction {
			s.dense = 0
			return false, true
		}
		return true, false
	}
	if fraction >= p.EnterFraction {
		s.dense++
	} else {
		s.dense = 0
	}
	return s.dense >= p.EnterFrames, false
}
