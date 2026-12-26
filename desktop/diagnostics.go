package desktop

import "time"

// CaptureStats describe native capture delivery, not RFB output. A provider
// may expose these optional counters to diagnostics without reading pixels.
type CaptureStats struct {
	Frames, Idle, Superseded uint64
	Last                     time.Time
}
type CaptureStatsSource interface {
	CaptureStats() CaptureStats
}
