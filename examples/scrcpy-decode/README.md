# scrcpy v5.2 to generic native hardware decoder

This independent example/test module depends on both optional SDK modules.
Neither the core SDK nor the generic codec provider needs to import an
Android protocol package for production.

The host establishes the authorized scrcpy streams (ADB/tunnel and device
management are outside this example). With a caller-owned video stream,
open `scrcpy.OpenSamples` using exact server version and codec settings,
then open `hwcodec.Provider{}.OpenDecoder` with matching codec and stream
time scale (scrcpy uses 1,000,000). A sample may be configuration rather
than a picture: submit it to `Decoder.Send` and do not expect it to display.
For each successfully submitted sample, receive pictures until
`video.ErrAgain`; close each picture when the host renderer is finished.
If Send returns ErrAgain, drain available output/release held pictures
and retry the *same unconsumed sample*. Flush and drain at EOF. Session
generation changes require a decoder reset/keyframe; these are reported
by `media.Sample.Discontinuity`. See `pipeline_test.go` for the concrete
integration with exact-size fixtures. Decoder size/clock may be chosen
after stream session metadata is known.

## Reproducible test

```sh
CGO_ENABLED=0 go test -v ./...
# Explicit isolated simulated device (Linux, host libva, GCC for test fixture):
LIBVA_HEADERS=/path/to/matching/libva-headers ./run-fake.sh
```

The second command compiles an upstream fake VA driver and fake DRM shim
into a private temporary directory, opens only /dev/null, then runs two
CGO-disabled Go test executables through the system libva. Test-only C
shared libraries are never linked into or distributed as the SDK runtime.
It validates the actual generic hardware-provider binding and grouped
AV1 output admission through the native direct VA engine. The simulated
driver paints synthetic NV12 pixels; this is not GPU image quality,
hardware performance or Android device interoperability validation.
No ADB, real DRM device, FFmpeg process, capture or networking is needed.

Fixtures in `protocol/scrcpy/testdata/stream-v5.2-h265.bin` and
`stream-v5.2-av1.bin` are actual official v5.2 Streamer.java media/session
serializer output with synthetic encoded pictures, using test-only host
Java stubs. The AV1 sequence header is a separate configuration packet;
the next encoder generation repeats configuration and starts at a keyframe.
Both streams preserve the wire PTS and have independent session generations.
