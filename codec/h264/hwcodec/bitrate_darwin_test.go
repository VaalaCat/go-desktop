//go:build darwin

package hwcodec

import (
	"context"
	"errors"
	"testing"

	"github.com/VaalaCat/go-desktop/codec/video"
)

func TestVTBitrateUpdatesExactlyOnceAndKeepsSession(t *testing.T) {
	var status int32
	var value int32
	var writes, releases int
	e := &macSurfaceEncoder{
		bitrate: 4000000, session: 1,
		c: &vtNativeAPI{
			number: func(allocator uintptr, cfType int, valueRef *int32) uintptr {
				if allocator != 0 || cfType != 3 {
					t.Fatal("unexpected CF number")
				}
				value = *valueRef
				return 23
			},
			release: func(ref uintptr) {
				if ref != 23 {
					t.Fatal("unexpected CF release")
				}
				releases++
			},
		},
		a: &vtNativeEncoderAPI{
			bitrate: 2,
			property: func(session, key, v uintptr) int32 {
				if session != 1 || key != 2 || v != 23 {
					t.Fatal("unexpected VT handle")
				}
				writes++
				return status
			},
		},
	}
	ctx := context.Background()
	if err := e.SetBitrate(ctx, 1500000); err != nil || e.bitrate != 1500000 || value != 1500000 || writes != 1 || releases != 1 {
		t.Fatal("runtime update failed", err)
	}
	if err := e.SetBitrate(ctx, 1500000); err != nil || writes != 1 {
		t.Fatal("unchanged bitrate rewrote property")
	}
	status = -12901
	if err := e.SetBitrate(ctx, 1000000); !errors.Is(err, video.ErrUnsupported) || e.bitrate != 1500000 || releases != 2 {
		t.Fatal("readonly changed state", err)
	}
	status = -12903
	if err := e.SetBitrate(ctx, 1000000); err == nil || errors.Is(err, video.ErrUnsupported) || e.bitrate != 1500000 || releases != 3 {
		t.Fatal("unexpected driver error classified as unsupported", err)
	}
	if err := e.SetBitrate(ctx, 0); err == nil || writes != 3 {
		t.Fatal("invalid rate reached driver", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := e.SetBitrate(canceled, 1000000); !errors.Is(err, context.Canceled) || writes != 3 {
		t.Fatal("canceled rate reached driver", err)
	}
}

func TestVTCompletionFenceOnlySkippedForConfirmedZeroDelay(t *testing.T) {
	var calls int
	e := &macSurfaceEncoder{
		session: 1,
		a: &vtNativeEncoderAPI{complete: func(s uintptr, _ cmTime) int32 {
			if s != 1 {
				t.Fatal("wrong session")
			}
			calls++
			return -123
		}},
	}
	emitted := &callbackResult{calls: 1, buffer: 99}
	for _, tc := range []struct {
		zero   bool
		status int32
		r      *callbackResult
		skip   bool
	}{
		{false, 0, emitted, false},
		{true, 0, emitted, true},
		{true, -1, emitted, false},
		{true, 0, &callbackResult{}, false},
		{true, 0, &callbackResult{calls: 1}, false},
		{true, 0, &callbackResult{calls: 2, buffer: 99}, false},
		{true, 0, &callbackResult{calls: 1, buffer: 99, status: -1}, false},
	} {
		before := calls
		e.zeroDelay = tc.zero
		result := e.finishSubmittedFrame(tc.status, cmTime{}, tc.r)
		if tc.skip && (result != 0 || calls != before) || !tc.skip && (result != -123 || calls != before+1) {
			t.Fatalf("case %+v result=%d calls=%d", tc, result, calls)
		}
	}
}
