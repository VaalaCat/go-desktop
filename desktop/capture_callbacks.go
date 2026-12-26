package desktop

import "time"

// CaptureCallbackStats separates native API callbacks from accepted frames.
// A stopped callback stream can therefore be distinguished from frame
// filtering, invalid samples, or idle callbacks before the protocol layer.
type CaptureCallbackStats struct {
	Callbacks                   uint64
	NonScreen                   uint64
	InvalidSample               uint64
	NoImage                     uint64
	IncompatibleSurface         uint64
	CPUMaps                     uint64
	CPUUnmaps                   uint64
	CPUMapErrors                uint64
	CPUUnmapErrors              uint64
	DirtyPatchFrames            uint64
	DirtyPatchRects             uint64
	DirtyFullFrames             uint64
	DirtyFallbackFrames         uint64
	DirtyGeometryFallbackFrames uint64
	DirtyReconcileFrames        uint64
	DirtyCopiedBytes            uint64
	LastCallback                time.Time
	// StopDelegate fields record asynchronous ScreenCaptureKit delegate
	// stop events before Close; CloseCompletion fields describe the
	// explicit stop request independently.
	StopCallbacks          uint64
	StopWhileClosing       uint64
	StopDomain             string
	StopCode               int64
	StopMessage            string
	LastStopCallback       time.Time
	CloseCompletionAt      time.Time
	CloseCompletionDomain  string
	CloseCompletionCode    int64
	CloseCompletionMessage string
	CloseAlreadyStopped    bool
}

type CaptureCallbackStatsSource interface {
	CaptureCallbackStats() CaptureCallbackStats
}
