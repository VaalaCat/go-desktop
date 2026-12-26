package main

import "github.com/VaalaCat/go-desktop/desktop"

// Candidate capture is separate from the default full-copy acceptance. A
// color change alone is insufficient: report how many callbacks really used
// native damage metadata rather than full-frame fallback/reconciliation.
type captureProbeReport struct {
	Result, Error    string
	Samples          []sourceSample
	Stats            desktop.CaptureCallbackStats
	TransitionPixels int
	CloseStats       *desktop.CaptureCallbackStats `json:"close_stats,omitempty"`
	NativeDamage     any                           `json:"native_damage,omitempty"` // diagnostic-only platform counters
}

func callbackStats(d desktop.Desktop) *desktop.CaptureCallbackStats {
	if p, ok := d.(desktop.CaptureCallbackStatsSource); ok {
		v := p.CaptureCallbackStats()
		return &v
	}
	return nil
}
func finishProbe(d desktop.Desktop, r *captureProbeReport) {
	if e := d.Close(); e != nil {
		if r.Error == "" {
			r.Error = e.Error()
		} else {
			r.Error += "; close: " + e.Error()
		}
	}
	r.CloseStats = callbackStats(d)
}
