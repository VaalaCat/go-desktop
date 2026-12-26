package main

import (
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

type nativeCaptureResult struct {
	Result, Error           string
	Backend                 string
	Stats                   desktop.CaptureStats
	Callbacks               desktop.CaptureCallbackStats
	CloseCallbacks          *desktop.CaptureCallbackStats `json:"CloseCallbacks,omitempty"`
	Frames                  []nativeCaptureMeasurement
	DistinctDecodedPictures bool
	FixtureTransitionPixels int
}
type nativeCaptureMeasurement struct {
	Descriptor     frame.SurfaceDesc
	Sequence       uint64
	EncodedBytes   int
	NativeEncodeMS float64
}
