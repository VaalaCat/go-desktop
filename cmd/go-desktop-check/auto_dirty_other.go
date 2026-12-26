//go:build ios || (!darwin && !windows)

package main

import (
	"context"
	"github.com/VaalaCat/go-desktop/desktop"
)

func probeNativeDirty(_ context.Context, _ desktop.Spec) *captureProbeReport { return nil }

func probeNativeReadback(_ context.Context, _ desktop.Spec) *captureProbeReport { return nil }
