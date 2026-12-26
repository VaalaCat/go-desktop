# Interactive desktop and impaired byte-stream benchmark

This opt-in benchmark uses **real Native Session protocol encoding and decoding**
over an independently rate-limited, ordered, bounded local byte-stream link.
It models serialization, one-way propagation, delay variation and a short
downlink stall; it does not model TCP congestion windows, retransmissions or
physical packet loss. It measures displayed-sequence age against a same-machine
source clock, not the client decoder's own timestamp.

The ordinary test suite runs `internal/testlink` deterministic ordering,
bandwidth/propagation and queue-bound checks, and the Native Session blocked
picture/input regression. Real-time tests are opt-in so the unit suite does not
depend on host scheduling or installed GUI tools.

## Generate and replay a trace

Run the examples from the repository root with the Go workspace enabled.

- `gtk_trace.sh` launches an authenticated **test-owned** Xorg dummy display
  and renders GTK document scrolling, source editing/terminal status, and
  moving a separate project-files window. It captures the test root only
  (800×600 RGB24, 120 frames; set `GO_DESKTOP_WEAKNET_SIZE=1920x1080` for
  full HD). Requires Xorg at `/usr/lib/xorg/Xorg`, its dummy driver, GTK 3
  Python GI bindings, `xauth`, `xdpyinfo`, and `openssl`. It refuses to use
  an occupied display.
- `browser_trace.py` renders offline HTML through Chromium's actual layout,
  scrolling, editing and moving a panel. It never visits a personal page or
  downloads content. Optional Python Playwright, Pillow and an installed
  Chromium/headless shell; not SDK runtime dependencies.
- Any 120-frame RGB24 fixture can be provided, including independent player,
  terminal and office-app traces. The benchmark hashes every reconstructed
  frame against the same source generation. It never treats dropping
  intermediate frames as reconstructing them.

```sh
bash benchmarks/weaknet/gtk_trace.sh /tmp/desktop-traces
GO_DESKTOP_WEAKNET_RGB=/tmp/desktop-traces/scroll.rgb \
  GO_DESKTOP_WEAKNET_SIZE=800x600 GO_DESKTOP_WEAKNET_MODE=pull \
  GO_DESKTOP_WEAKNET_JSON=/tmp/scroll CGO_ENABLED=0 \
  go test ./protocol/session -run '^TestWeakLinkDesktopTrace$' -count=1 -v
python3 benchmarks/weaknet/summarize.py /tmp/scroll-pull.json
```

The opt-in mode `hybrid-jpeg` exercises actual negotiated JPEG updates,
composites them into a display, computes full-image PSNR against the original
RGB trace, and requires exact final idle repair. Report visual modes separately;
lossy and exact payload sizes are not equal-quality comparisons. The input
generator offers 98 ordered transitions independently of transport credit,
including sender queuing latency.

The opt-in mode `rfb` uses the standard RFB client and server over the same
link. Since RFB has no source generation field, freshness is inferred only
from complete exact framebuffer equality against the most recent matching
source capture. A final nonincremental refresh ensures the last exact
state is observable even when the pixels have stopped changing. Input
transitions are verified at the source; RFB has no standard per-key ACK.

The optional TCP fixture is for isolated environments where Unix local X11
sockets are unavailable; it uses its own ephemeral authorization cookie and
loopback client. Do not point the capture helper at an existing user session.

By default both pull and optional adaptive picture pacing are tested. Initial
image is synchronized on a good link; the trace then changes from 20 Mbps
down/5 Mbps up, 30 ms nominal RTT, to 1 Mbps down/256 kbps up, 160 ms nominal
RTT with jitter, then a 500 ms downlink stall and a good-link recovery.
Source target cadence is 20 fps. Reports include source and delivered
generation, actual timestamps, received-frame age, key press/release arrival
latency, received bytes, bounded queue depth, final-frame age, and time to
first fresh frame after recovery (age ≤250 ms and ≤3 generations behind).
`RecoveryToFinalMS` includes the remaining production interval, not just a
network recovery time.

Compare identical input hashes and link profiles on the same CPU affinity.
Collect wall time, user/system CPU and peak RSS of the complete test process
separately from codec-only benchmarks. The local source, link and validation
also use CPU/memory; do not attribute the whole process to the encoder.
For lossy video/JPEG, measure quality and final exact idle repair separately.

## Visible input feedback beside moving content

A separate deterministic interaction fixture renders terminal glyphs next to
a moving photographic preview. Twenty key presses (plus releases) are offered
at a fixed rate independent of transport credit. Each character becomes
visible only when the actual protocol input arrives at the source, the
fixture publishes that state, and the client displays it. The link remains
1 Mbps down / 256 kbps up after a 500 ms downstream stall.

```sh
GO_DESKTOP_INTERACTION=1 GO_DESKTOP_INTERACTION_JSON=/tmp/visible \
  CGO_ENABLED=0 go test ./protocol/session -run '^TestWeakLinkVisibleInteraction$' -count=1 -v
GO_DESKTOP_INTERACTION=1 GO_DESKTOP_INTERACTION_JSON=/tmp/visible \
  CGO_ENABLED=0 go test ./protocol/rdp/integration -run '^TestRDPWeakLinkVisibleInteraction$' -count=1 -v
```

The JSON records offered, source-applied, published, first recognizable
glyph, and first pixel-exact glyph timestamps independently, with full-frame
final equality and separate text/preview PSNR when the source generation
is known. Standard RDP may expose partial display updates; no source
generation or PSNR is inferred for an unmatched partial canvas. A good
whole-frame PSNR cannot substitute for visible text quality. This is a
repeatable protocol-level fixture, not a physical GUI capture, decoder GPU
benchmark or TCP packet-loss model.

`hybrid-jpeg` uses a mixed raster policy (exact PNG for cheap small UI
rectangles, JPEG for motion); `hybrid-low-latency` opts into a 120 ms picture
write-time objective. The `rfb-tight` and `rfb-jpeg` modes use the same standard Tight wire
encoding, with the latter opting into the standardized quality level (50).
Both verify visible glyphs and exact final idle repair. Compare latency,
bandwidth and image quality together instead of comparing unlike lossy/exact
byte counts.
