//go:build !linux

package session

// Per-stage CPU counters in the benchmark are available on Linux only.
func processCPU() int64 { return 0 }
