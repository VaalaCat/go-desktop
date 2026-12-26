//go:build linux

package session

import "golang.org/x/sys/unix"

// processCPU reports elapsed CPU time from all threads of this process,
// not a wall-clock duration. It is only used by explicit benchmarks.
func processCPU() int64 {
	var ts unix.Timespec
	if unix.ClockGettime(unix.CLOCK_PROCESS_CPUTIME_ID, &ts) != nil {
		return 0
	}
	return int64(ts.Sec)*1_000_000_000 + int64(ts.Nsec)
}
