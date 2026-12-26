// Package h264 defines optional, transport-independent low-latency H.264
// encoder/decoder contracts. No hardware library is imported by RFB or WASM.
// The CPU-buffer interface is the baseline path, not a zero-copy GPU lease.
package h264

import (
	"context"
	"fmt"
	"github.com/VaalaCat/go-desktop/frame"
	"image"
)

type Encoder interface {
	// Encode emits complete Annex-B access units, in order. On reset it MUST
	// start with baseline SPS/PPS+IDR; it must not return delayed stale frames.
	Encode(context.Context, frame.Frame, bool) ([]byte, error)
	Close() error
}
type Decoder interface {
	// Decode accepts complete Annex-B units (possibly multiple pictures) and
	// returns the last decoded CPU BGRA picture. Decoder owns input only until
	// Decode returns; a returned picture is immutable until next Decode.
	Decode(context.Context, []byte) (*frame.Buffer, error)
	Close() error
}
type EncoderFactory func(context.Context, image.Point) (Encoder, error)
type DecoderFactory func(context.Context, image.Point) (Decoder, error)

// ValidateStart checks the RFB Open H.264 reset contract. It is not a full
// H.264 bitstream parser or security validator; the decoder must still validate.
func ValidateStart(data []byte) error {
	haveSPS, havePPS, haveIDR := false, false, false
	for i := 0; i+3 < len(data); i++ {
		if data[i] != 0 || data[i+1] != 0 {
			continue
		}
		k := i + 2
		if data[k] == 0 && k+1 < len(data) {
			k++
		}
		if data[k] != 1 || k+1 >= len(data) {
			continue
		}
		k++
		switch data[k] & 31 {
		case 7:
			if k+1 >= len(data) || data[k+1] != 66 {
				return fmt.Errorf("h264: first SPS must report baseline profile")
			}
			haveSPS = true
		case 8:
			havePPS = true
		case 5:
			if !haveSPS || !havePPS {
				return fmt.Errorf("h264: IDR missing preceding SPS/PPS")
			}
			haveIDR = true
		case 1:
			if !haveIDR {
				return fmt.Errorf("h264: inter picture before reset IDR")
			}
		}
		i = k
	}
	if !haveSPS || !havePPS || !haveIDR {
		return fmt.Errorf("h264: reset requires baseline SPS/PPS and IDR")
	}
	return nil
}
