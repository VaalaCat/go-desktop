# Packed BGRA/RGBA conversion

`SwapRedBlue` uses SSSE3 on supported amd64, NEON on arm64, and a scalar
fallback. Go JS/WASM can opt into experimental SIMD128 with
`GOEXPERIMENT=simd`; the default WASM build does not require it. The paths
swap red and blue without allocating and preserve alpha unless explicitly
asked to make it opaque. There are no wire format changes.

From the repository root, run the byte-exact test and compare the selected
implementation (`native`) with the scalar implementation:

```sh
CGO_ENABLED=0 go test ./frame -run '^TestSwapRedBlueExactAndInPlace$' \
  -bench '^BenchmarkSwapRedBlue$' -benchmem -count=3
```

The test exercises randomized pixels, unaligned buffers, in-place conversion,
and tails. The benchmark uses preallocated buffers for a packed 1920×1080
frame (8,294,400 bytes). It measures only the conversion kernel.

Historical reference timings for the same frame size:

| Host | Scalar | Accelerated |
| --- | ---: | ---: |
| amd64 AMD EPYC 9V74 | 2.862 ms | 0.375 ms |
| JS/WASM in Node with experimental SIMD128 | 10.285 ms | 1.624 ms |

Rerun on the target host to measure current performance. These figures do
not measure video throughput or physical arm64 performance.
