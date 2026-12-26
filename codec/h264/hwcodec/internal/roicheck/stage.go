// Package roicheck connects an explicit synthetic ROI diagnostic to constant
// native stage labels. Ordinary SDK calls have no callback or diagnostic I/O.
package roicheck

import "context"

type key struct{}

// WithStage installs a callback for this diagnostic context only.
func WithStage(ctx context.Context, checkpoint func(string)) context.Context {
	return context.WithValue(ctx, key{}, checkpoint)
}

// Stage emits a safe, fixed label, never native pointers or captured pixels.
func Stage(ctx context.Context, stage string) {
	if f, ok := ctx.Value(key{}).(func(string)); ok && f != nil {
		f(stage)
	}
}
