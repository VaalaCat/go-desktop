// Package nativerfbcheck is a local diagnostic, separate from production
// native video encoding and rendering. No desktop pixels are saved or sent.
package nativerfbcheck

import (
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

type Report struct {
	CloseError                                             string
	Result, Error                                          string
	Frames                                                 int
	MagentaPixels, MagentaToGreenPixels, GreenToCyanPixels int
	IdleWaitMS                                             int64
	LastDecodedSurface                                     frame.SurfaceDesc
	ClientDiagnosticMaps                                   int
	ServerCallbacks                                        desktop.CaptureCallbackStats
	ServerCapture                                          desktop.CaptureStats
	ServerCPUReadbackCalls                                 uint64
}
