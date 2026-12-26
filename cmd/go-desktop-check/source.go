package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
)

type sourceSample struct {
	Label       string                        `json:"label"`
	Sequence    uint64                        `json:"sequence"`
	Timestamp   time.Time                     `json:"timestamp"`
	AgeMS       float64                       `json:"age_ms"`
	PixelSHA256 string                        `json:"pixel_sha256"`
	Native      *desktop.CaptureStats         `json:"native,omitempty"`
	Callbacks   *desktop.CaptureCallbackStats `json:"callbacks,omitempty"`
}

// Sample the actual provider independently of the protocol client. No native
// pixels are retained or transmitted, only the source ID, time and digest.
func recordSource(parent context.Context, d desktop.Desktop, r *report, label string) error {
	return recordSourceSample(parent, d, r, label, true)
}
func recordSourceQuiet(parent context.Context, d desktop.Desktop, r *report, label string) error {
	return recordSourceSample(parent, d, r, label, false)
}
func recordSourceSample(parent context.Context, d desktop.Desktop, r *report, label string, log bool) error {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	f, _, err := desktop.ReadPixels(ctx, d)
	if err != nil {
		return err
	}
	if err = f.Buffer.Validate(0); err != nil {
		return err
	}
	hash := sha256.New()
	sz := f.Buffer.Bounds().Size()
	for y := 0; y < sz.Y; y++ {
		hash.Write(f.Buffer.Row(y, 0, sz.X))
	}
	x := sourceSample{Label: label, Sequence: f.Sequence, Timestamp: f.Time, AgeMS: float64(time.Since(f.Time)) / float64(time.Millisecond), PixelSHA256: hex.EncodeToString(hash.Sum(nil))}
	if p, ok := d.(desktop.CaptureStatsSource); ok {
		v := p.CaptureStats()
		x.Native = &v
		if log {
			fmt.Printf("采集源 seq=%d / 实际采集=%s / 帧龄=%.1fms / native frames=%d idle=%d superseded=%d\n", x.Sequence, x.Timestamp.Format(time.RFC3339Nano), x.AgeMS, v.Frames, v.Idle, v.Superseded)
		}
	} else {
		if log {
			fmt.Printf("采集源 seq=%d / 实际采集=%s / 帧龄=%.1fms\n", x.Sequence, x.Timestamp.Format(time.RFC3339Nano), x.AgeMS)
		}
	}
	if p, ok := d.(desktop.CaptureCallbackStatsSource); ok {
		v := p.CaptureCallbackStats()
		x.Callbacks = &v
		if log {
			fmt.Printf("回调=%d 无效=%d 无图像=%d 不兼容=%d CPU map/unmap=%d/%d\n", v.Callbacks, v.InvalidSample, v.NoImage, v.IncompatibleSurface, v.CPUMaps, v.CPUUnmaps)
		}
	}
	r.SourceSamples = append(r.SourceSamples, x)
	return nil
}
