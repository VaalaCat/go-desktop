//go:build linux

package main

import (
	"github.com/VaalaCat/go-desktop/protocol/rfb"
	"testing"
)

func TestStrictZRLETrace(t *testing.T) {
	for _, tc := range []struct {
		name            string
		initial, update map[int32]int64
		pass            bool
	}{
		{"ZRLE and LastRect", map[int32]int64{rfb.EncodingZRLE: 1}, map[int32]int64{rfb.EncodingZRLE: 2, rfb.EncodingLastRect: 1}, true},
		{"competing Tight", map[int32]int64{rfb.EncodingZRLE: 1}, map[int32]int64{rfb.EncodingTight: 1}, false},
		{"CopyRect", map[int32]int64{rfb.EncodingZRLE: 1}, map[int32]int64{rfb.EncodingCopyRect: 1}, false},
		{"raw fallback", map[int32]int64{rfb.EncodingRaw: 1}, map[int32]int64{rfb.EncodingZRLE: 1}, false},
		{"only metadata", nil, map[int32]int64{rfb.EncodingLastRect: 1}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := viewer{rfb: &rfb.Client{}, rfbProfile: "strict-zrle", initialEncodings: tc.initial, encodingCounts: tc.update}
			if got := v.validateEncodingTrace() == nil; got != tc.pass {
				t.Fatalf("pass=%t want %t", got, tc.pass)
			}
		})
	}
}
