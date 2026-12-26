//go:build windows

package main

import (
	"context"
	"fmt"
	"github.com/VaalaCat/go-desktop/backend/windows"
	"github.com/VaalaCat/go-desktop/backend/windows/nativecapture"
	"github.com/VaalaCat/go-desktop/desktop"
)

// Exercise the candidate independently from the ordinary DXGI capture. Only
// an actual successful color transition plus patch counters is evidence for
// native dirty use. No fallback to GDI and no desktop PNG written.
func probeNativeDirty(ctx context.Context, s desktop.Spec) *captureProbeReport {
	r := &captureProbeReport{Result: "not verified"}
	p := windows.NewProvider(windows.Options{FPS: 15, RequireDXGI: true, TrustNativeDXGIDamage: true})
	d, e := p.Open(ctx, s)
	if e != nil {
		r.Error = e.Error()
		return r
	}
	defer finishProbe(d, r)
	fmt.Println("正在验证 DXGI 原生 dirty/move 候选（无需操作）…")
	rr := report{Automatic: &autoReport{}}
	e = autoCapture(ctx, d, &rr, "", false)
	r.Samples = rr.SourceSamples
	r.TransitionPixels = rr.Automatic.TransitionPixels
	if stats := callbackStats(d); stats != nil {
		r.Stats = *stats
	}
	if p, ok := d.(interface {
		NativeDamageStats() nativecapture.DXGIDamageStats
	}); ok {
		r.NativeDamage = p.NativeDamageStats()
	}
	if e != nil {
		r.Error = e.Error()
		return r
	}
	if r.Stats.DirtyPatchFrames == 0 {
		r.Result = "color transition PASS; native DXGI patch path not observed"
	} else {
		r.Result = "PASS exact color transition; native DXGI patch callbacks observed"
	}
	return r
}

// Exercise the paired native texture -> exact CPU readback independently.
func probeNativeReadback(ctx context.Context, s desktop.Spec) *captureProbeReport {
	r := &captureProbeReport{Result: "not verified"}
	p := windows.NewProvider(windows.Options{FPS: 15, NativeSurfaces: true, RequireDXGI: true})
	d, e := p.Open(ctx, s)
	if e != nil {
		r.Error = e.Error()
		return r
	}
	defer finishProbe(d, r)
	fmt.Println("正在独立验证 DXGI native texture 精确 CPU 回读（无需操作）…")
	rr := report{Automatic: &autoReport{}}
	e = autoCapture(ctx, d, &rr, "", false)
	r.Samples = rr.SourceSamples
	r.TransitionPixels = rr.Automatic.TransitionPixels
	if stats := callbackStats(d); stats != nil {
		r.Stats = *stats
	}
	if e != nil {
		r.Error = e.Error()
		return r
	}
	r.Result = "PASS native D3D11 texture -> exact CPU RFB color transition"
	return r
}
