package video

import (
	"context"
	"fmt"
)

// BitrateController is an optional Encoder capability for changing the target
// bits per second without discarding the current encoder or its reference
// pictures. It follows the Encoder's single-caller contract. Call only at a
// frame boundary after receiving pending output; ErrAgain means output must
// be drained. Implementations may report ErrUnsupported if the running
// backend cannot change its bitrate. Other failures do not promise that the
// encoder's state survived. Success changes the target, not a guarantee of
// exact output size or quality for the next picture.
type BitrateController interface {
	SetBitrate(context.Context, int) error
}

const minBitrate = 1000
const maxBitrate = 100000000

// ValidateBitrate enforces the same supported range used by EncoderConfig.
func ValidateBitrate(bitsPerSecond int) error {
	if bitsPerSecond < minBitrate || bitsPerSecond > maxBitrate {
		return fmt.Errorf("video: bitrate %d outside %d..%d bits/s", bitsPerSecond, minBitrate, maxBitrate)
	}
	return nil
}
