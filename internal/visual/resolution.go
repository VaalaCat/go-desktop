package visual

import "time"

// ResolutionBudget coordinates a connection-local resolution factor. The
// caller supplies transport evidence after cheaper quality/cadence decisions;
// no transport API, capture API, or pixel representation is assumed.
// It intentionally uses time and sample hysteresis to avoid resize thrash.
type ResolutionBudget struct {
	minimum, scale            int
	bad, good                 int
	first, changed, idleSince time.Time
}

func NewResolutionBudget(minimum int) ResolutionBudget {
	if minimum < 1 || minimum > 100 {
		minimum = 50
	}
	return ResolutionBudget{minimum: minimum, scale: 100}
}

func (r *ResolutionBudget) Scale() int {
	if r.scale == 0 {
		return 100
	}
	return r.scale
}

func (r *ResolutionBudget) set(now time.Time, scale int) {
	r.scale, r.changed = scale, now
	r.bad, r.good, r.first = 0, 0, time.Time{}
}

// Observe consumes a substantive picture sample. Stress must indicate actual
// excessive serialization/delivery cost at the reduced fidelity budget;
// recovery likewise requires substantial timely delivery, not absence of
// pictures or a single small write. Recovery is slower than degradation.
func (r *ResolutionBudget) Observe(now time.Time, stressed, recovered bool) {
	if r.minimum <= 0 || r.minimum == 100 {
		return
	}
	switch {
	case stressed:
		if r.bad == 0 {
			r.first = now
		}
		r.good = 0
		r.bad++
		if r.bad >= 3 && now.Sub(r.first) >= 500*time.Millisecond &&
			(r.changed.IsZero() || now.Sub(r.changed) >= 1500*time.Millisecond) && r.scale > r.minimum {
			r.set(now, max(r.minimum, r.scale-15))
		}
	case recovered:
		if r.good == 0 {
			r.first = now
		}
		r.bad = 0
		r.good++
		if r.good >= 6 && now.Sub(r.first) >= 1500*time.Millisecond &&
			(r.changed.IsZero() || now.Sub(r.changed) >= 2*time.Second) && r.scale < 100 {
			r.set(now, min(100, r.scale+15))
		}
	default:
		r.bad, r.good, r.first = 0, 0, time.Time{}
	}
}

// Idle returns the time until a stationary view should recover its full
// requested resolution. The caller must observe the same source sequence
// again when this deadline expires, rather than infer idle from network wait.
func (r *ResolutionBudget) Idle(now time.Time, stationary bool) (restore bool, wait time.Duration) {
	if !stationary || r.Scale() == 100 {
		r.idleSince = time.Time{}
		return false, 0
	}
	if r.idleSince.IsZero() {
		r.idleSince = now
	}
	left := r.idleSince.Add(1500 * time.Millisecond).Sub(now)
	if left <= 0 {
		r.set(now, 100)
		r.idleSince = time.Time{}
		return true, 0
	}
	return false, left
}

func (r *ResolutionBudget) Restore(now time.Time) {
	if r.Scale() != 100 {
		r.set(now, 100)
	}
	r.bad, r.good, r.first, r.idleSince = 0, 0, time.Time{}, time.Time{}
}
