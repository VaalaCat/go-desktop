# Exact predictive codec

Native Session's lossless encoder searches for reusable pixels before encoding
new ones. Copy and Anchor keep their existing wire formats. Temporal residuals
(`FeatureTemporalANS`, bit 33) and anchor spans (`FeatureAnchorSpans`, bit 34)
are sent only when negotiated. These modes do not add private encoding IDs to
RFB or RDP.

## Prediction paths

- **Motion copy.** Try a profitable single integer translation first, then
  refine large repairs or search a bounded set of local translations. The
  encoder samples non-flat rows, verifies each proposed copy against exact
  BGRA pixels, and encodes mismatched seams separately. Coarse tiles can
  contribute a verified interior copy; wide-range search is reserved for
  localized updates that exhaust ordinary damage refinement.
- **Anchor copy and spans.** Keep one immutable exact anchor. Search for exact
  rectangle copies at other positions using the existing Anchor format. The
  negotiated span mode can also assemble a rectangle from literal, solid,
  anchor, and previous-frame spans, with optional compression. A bounded
  sample index helps find reusable text-like pixels without searching the
  whole image for each span.
- **Temporal residual.** Subtract the acknowledged same-position reference
  from opaque pixels and apply a spatial filter to the modular RGB residual.
  Use zero-run/literal coding for sparse residuals or the three-plane ANS
  coder for general ones. The expanded residual is limited to 1 MiB and the
  decoder validates the entropy data before applying it. Full frames and
  exact region repairs do not depend on the previous picture.

Candidate verification, rectangle counts, and retained reference data are
bounded. If a prediction cannot be verified or does not save bytes, the
encoder can use the ordinary exact path.

## Verify and measure

From the repository root:

```sh
CGO_ENABLED=0 go test ./protocol/session \
  -run '^Test(PredictiveExactAndNegotiated|TemporalANSOverSessionAndOptOut)$' -count=1
CGO_ENABLED=0 go test ./protocol/session -run '^$' \
  -bench '^BenchmarkPredictiveUpdate1080p$' -benchtime=10x -count=3
```

The benchmark uses deterministic 1920×1080 opaque BGRA input, including scroll,
mixed motion, correlated color changes, and independent random noise. It
measures damage planning and encoding and checks exact decode outside the
timed loop. It does not measure capture, transport, rendering, or decode
latency. See the [benchmark guide](../../benchmarks/README.md) for comparison
methodology.
