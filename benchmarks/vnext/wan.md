# WAN simulation and preview repair

## Reliable-stream feedback

The WAN fixture drives real Native Session, RFB and authenticated RDP peers
with an animated 320×240 scene and 12 ordered pointer states. A bounded local
stream models bandwidth, propagation delay, jitter, retry delay and recovery.
This is not kernel TCP congestion control or a physical WAN.

From the repository root, run the opt-in matrix:

```sh
GO_DESKTOP_WAN=1 CGO_ENABLED=0 go test ./protocol/session ./protocol/rdp/integration \
  -run '^Test(WANVisibleFeedback|RDPWANVisibleFeedback)$' -count=1 -v -parallel=6 -timeout=210s
```

Record the actual retries: a test with a low configured loss probability
may not lose any chunks. Visible latency measures the time from offering
input to decoding the first picture that shows its effect. Frame age runs
from capture to decoded picture and excludes presentation. Each case checks
that all inputs arrive in order and that the final frame is pixel-exact.

For reference, a historical run at 500 ms RTT and no loss measured visible
p95 at 769 ms with eight Native Session picture credits and 814 ms with two.
At the same RTT and 20% configured loss, p95 was 2,274 ms with eight credits
and 1,361 ms with two. These figures illustrate a credit trade-off in this
fixture, not expected production latency. Rerun the matrix for current data.

## Expiring JPEG preview

On the negotiated preview path, independently decoded tiles limit the area
a lost datagram can affect. The reliable raster path still repairs the image
when preview updates are missing or the desktop becomes idle.

Run the preview regressions for loss during motion, credit changes, and
idle repair without a preview connection:

```sh
CGO_ENABLED=0 go test ./protocol/session -v -count=1 \
  -run '^TestPreview(LostStaticCellWhileMotionContinues|IndependentWithEightCredits|ContinuesAfterAdaptiveCreditShrinks|WithoutConnectionKeepsRasterIdleRepair)$'
```

These tests exercise behavior, not decoded-area percentages, perceived
quality, or full-frame datagram video throughput.
