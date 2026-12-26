# Exact keyframe reuse

From the repository root, run the cache tests and compare full encoding with
reusing a cached exact packet:

```sh
CGO_ENABLED=0 go test ./protocol/session -run '^TestExact.*Cache' \
  -bench '^BenchmarkExactKeyframeReuse$' -benchmem -benchtime=1s -count=2
```

The benchmark uses the same immutable, synthetic 1280×720 BGRA frame for
both paths and reuses caller-owned scratch. The cache-hit path copies the
packet into that scratch. The first peer still incurs the normal encoding
cost; this benchmark does not measure capture, network, per-client deltas,
or end-to-end throughput.

Historical reference timings on an AMD EPYC 9V74 with Go 1.27.4 and
`GOMAXPROCS=3` (rerun on your host for a current baseline):

| Path | Run 1 | Run 2 | Allocations/op |
|---|---:|---:|---:|
| Independent full encode | 5.58 ms | 8.46 ms | 21 / 20 |
| Shared exact cache hit | 25.8 µs | 39.2 µs | 0 / 0 |

The tests cover cache identity and limits, concurrent joins, and independent
peer streams. The two-peer test blocks one picture writer while the other
peer receives an exact frame and can still send input.
