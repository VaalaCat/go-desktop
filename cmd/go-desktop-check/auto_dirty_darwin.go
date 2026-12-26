//go:build darwin && !ios

package main

import (
	"context"
	"fmt"
	"github.com/VaalaCat/go-desktop/backend/darwin"
	"github.com/VaalaCat/go-desktop/desktop"
)

func probeNativeDirty(ctx context.Context, s desktop.Spec) *captureProbeReport {
	r := &captureProbeReport{Result: "not verified"}
	p := darwin.NewProvider(darwin.Options{FPS: 15, TrustNativeDirtyRects: true})
	d, e := p.Open(ctx, s)
	if e != nil {
		r.Error = e.Error()
		return r
	}
	defer finishProbe(d, r)
	fmt.Println("正在验证原生脏区采集候选（无需操作）…")
	rr := report{Automatic: &autoReport{}}
	e = autoCapture(ctx, d, &rr, "", false)
	r.Samples = rr.SourceSamples
	r.TransitionPixels = rr.Automatic.TransitionPixels
	if stats, ok := d.(desktop.CaptureCallbackStatsSource); ok {
		r.Stats = stats.CaptureCallbackStats()
	}
	if e != nil {
		r.Error = e.Error()
		return r
	}
	if r.Stats.DirtyPatchFrames == 0 {
		r.Result = "color transition PASS; native damage metadata path not observed (full fallback)"
	} else {
		r.Result = "PASS color transition; native damage patch callbacks observed"
	}
	return r
}

// Test the independently verified retained IOSurface path with an exact CPU
// copy/unlock worker (not H264). Kept separate from primary native CPU worker;
// failure or success does not overwrite its result. No desktop PNG is saved.
func probeNativeReadback(ctx context.Context, s desktop.Spec) *captureProbeReport {
	r := &captureProbeReport{Result: "not verified"}
	p := darwin.NewProvider(darwin.Options{FPS: 15, CPUFromNativeSurface: true})
	d, e := p.Open(ctx, s)
	if e != nil {
		r.Error = e.Error()
		return r
	}
	defer finishProbe(d, r)
	fmt.Println("正在独立验证 IOSurface 精确 CPU 回读（无需操作）…")
	rr := report{Automatic: &autoReport{}}
	e = autoCapture(ctx, d, &rr, "", false)
	r.Samples = rr.SourceSamples
	r.TransitionPixels = rr.Automatic.TransitionPixels
	if stats, ok := d.(desktop.CaptureCallbackStatsSource); ok {
		r.Stats = stats.CaptureCallbackStats()
	}
	if e != nil {
		r.Error = e.Error()
		return r
	}
	r.Result = "PASS retained IOSurface -> exact CPU RFB color transition"
	return r
}
