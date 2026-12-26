package main

import (
	"context"
	"errors"
	"image"
	"strings"
	"testing"

	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/roicheck"
	"github.com/VaalaCat/go-desktop/frame"
)

func TestRegionStagesRetainedAcrossAttempts(t *testing.T) {
	var report regionMeasurement
	var observed []regionMeasurement
	checkpoint := func(stage string) {
		snapshot := report
		snapshot.Attempts = append([]regionAttempt(nil), report.Attempts...)
		observed = append(observed, snapshot)
		if snapshot.Source.Empty() || snapshot.Region.Empty() || snapshot.Stage != stage || len(snapshot.Attempts) == 0 || snapshot.Attempts[len(snapshot.Attempts)-1].Stage != stage {
			t.Errorf("incomplete checkpoint: %+v", snapshot)
		}
	}
	measure := func(ctx context.Context, r *regionMeasurement, sz image.Point, roi image.Rectangle, _ []byte) error {
		roicheck.Stage(ctx, "fixture decoder")
		roicheck.Stage(ctx, "Metal blit copy plane 0")
		if sz.X == 320 {
			return errors.New("fixture injected first-crop failure")
		}
		roicheck.Stage(ctx, "Metal command completion fence")
		r.EncodedBytes = 100
		return nil
	}
	if e := runSurfaceRegionWithMeasure(&report, checkpoint, measure); e != nil {
		t.Fatal(e)
	}
	if len(report.Attempts) != 2 || !strings.HasPrefix(report.Result, "PASS") || report.Error != "" ||
		report.Attempts[0].Stage != "Metal blit copy plane 0" || !strings.Contains(report.Attempts[0].Error, "first-crop failure") ||
		report.Attempts[1].Stage != "complete ROI attempt" {
		t.Fatalf("wrong completed report %+v", report)
	}
	var found bool
	for _, v := range observed {
		if v.Stage == "Metal blit copy plane 0" && v.Source.Dx() == 320 && len(v.Attempts) == 1 && v.Result == "not verified" {
			found = true
		}
	}
	if !found {
		t.Fatal("didn't checkpoint native call before it could abort")
	}
}

func TestRegionFailureRetainsLastNativeStage(t *testing.T) {
	var report regionMeasurement
	err := runSurfaceRegionWithMeasure(&report, nil, func(ctx context.Context, _ *regionMeasurement, _ image.Point, _ image.Rectangle, _ []byte) error {
		roicheck.Stage(ctx, "Metal blit copy plane 1")
		return errors.New("fixture injected plane failure")
	})
	if err == nil || len(report.Attempts) != 2 || !strings.HasPrefix(report.Result, "FAIL") || report.Stage != "Metal blit copy plane 1" || report.Error == "" {
		t.Fatalf("wrong failed report: %+v, %v", report, err)
	}
}

func TestRegionUnsupportedIsNotVerified(t *testing.T) {
	var report regionMeasurement
	err := runSurfaceRegionWithMeasure(&report, nil, func(ctx context.Context, _ *regionMeasurement, _ image.Point, _ image.Rectangle, _ []byte) error {
		roicheck.Stage(ctx, "open native ROI source decoder")
		return frame.ErrSurfaceUnavailable
	})
	if !errors.Is(err, frame.ErrSurfaceUnavailable) || !strings.HasPrefix(report.Result, "UNAVAILABLE") || report.Stage == "" || len(report.Attempts) != 2 {
		t.Fatalf("unsupported ROI should remain explicit: %+v, %v", report, err)
	}
}
