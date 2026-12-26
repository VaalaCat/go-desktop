# Fixed output viewports

From the repository root, benchmark scaling a synthetic 3840×2160 BGRA frame
into a 320×240 viewport (320×180 content with 30-pixel bars above and below):

```sh
CGO_ENABLED=0 go test ./frame -run '^$' -bench '^BenchmarkViewport4KTo320x240$' \
  -benchmem -benchtime=800ms -count=3
```

This measures conversion, not capture or end-to-end latency. The engine can
reuse the immutable output for an unchanged frame and share scaled frames
across views with identical mappings. To check scaling, RFB wire output and
input mapping, and Native Session digitizer behavior, run:

```sh
CGO_ENABLED=0 go test ./frame ./desktop/engine ./protocol/session \
  -run '^Test(ViewportRFBWire|ViewportFitAndRender|ScaledViewportNativeDigitizer)$' -count=1
```

Historical reference from three runs on an AMD EPYC 9V74 with Go 1.27.4 and
`GOMAXPROCS=3`: 0.57–0.71 ms/op, 311,344 B/op, 2 allocations/op. Rerun on
hardware comparable to your deployment for a current measurement.
