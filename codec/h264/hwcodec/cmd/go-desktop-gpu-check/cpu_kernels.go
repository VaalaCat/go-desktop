package main

import (
	"bytes"
	"context"
	"fmt"
	"math/rand"
	"runtime"
	"time"

	"github.com/VaalaCat/go-desktop/codec/lossless"
	"github.com/VaalaCat/go-desktop/internal/framestore"
)

type cpuKernelResult struct {
	Architecture, Status, Error          string
	RowWidth, Iterations                 int
	PortableRGBNS, NativeRGBNS           float64
	PortableGradientNS, NativeGradientNS float64
}

// Run the same exact reference oracle on every device as part of the
// synthetic GPU diagnostic; this requires neither a screen nor a GPU.
// Timings are local, in-cache row kernels, not capture or streaming FPS.
func runCPUKernels() (r cpuKernelResult, err error) {
	r.Architecture, r.Status = runtime.GOARCH, "not verified"
	defer func() {
		if err != nil {
			r.Status, r.Error = "failed", err.Error()
		}
	}()
	rng := rand.New(rand.NewSource(23))
	for _, width := range []int{1, 3, 4, 5, 15, 16, 17, 63, 64, 65, 1920, 3841} {
		for _, offset := range []int{0, 1, 7, 15, 63} {
			row, prev := make([]byte, width*4+offset+3), make([]byte, width*4+offset+3)
			rng.Read(row)
			rng.Read(prev)
			row, prev = row[offset:offset+width*4], prev[offset:offset+width*4]
			n := width * 3
			reference, observed := make([]byte, n+2), make([]byte, n+2)
			reference[n], observed[n] = 0x55, 0x55
			for _, algorithm := range []struct {
				name        string
				ref, native func([]byte)
			}{
				{"RGB", func(b []byte) { lossless.Pack24Portable(b, row, true) }, func(b []byte) { lossless.PackRGB24(b, row) }},
				{"BGR", func(b []byte) { lossless.Pack24Portable(b, row, false) }, func(b []byte) { lossless.PackBGR24(b, row) }},
				{"gradient", func(b []byte) { lossless.GradientRowPortable(b, row, prev, 1) }, func(b []byte) { lossless.GradientRGBRow(b, row, prev) }},
			} {
				algorithm.ref(reference[:n:n])
				algorithm.native(observed[:n:n])
				if !bytes.Equal(reference, observed) {
					return r, fmt.Errorf("%s kernel differs from portable reference: width=%d offset=%d", algorithm.name, width, offset)
				}
			}
		}
	}
	// Exercise the alpha-normalization SIMD through real immutable native
	// CPU publication, not a test-only exported kernel.
	for _, width := range []int{15, 16, 17, 63, 64, 65, 1921} {
		padded := make([]byte, width*4+3)
		rng.Read(padded)
		pixels := padded[3:]
		want := bytes.Clone(pixels)
		for i := 3; i < len(want); i += 4 {
			want[i] = 255
		}
		store := framestore.NewStore(width)
		if err = store.PublishOwnedBGRA(pixels, width, 1, time.Time{}); err != nil {
			store.Close()
			return r, err
		}
		snap, _, x := store.Snapshot(context.Background())
		store.Close()
		if x != nil {
			return r, x
		}
		if snap.Buffer == nil || !bytes.Equal(snap.Buffer.Pix, want) {
			return r, fmt.Errorf("alpha normalization mismatch: width=%d", width)
		}
	}
	r.RowWidth, r.Iterations = 1920, 2000
	row, prev, dst := make([]byte, 4*r.RowWidth), make([]byte, 4*r.RowWidth), make([]byte, 3*r.RowWidth)
	rng.Read(row)
	rng.Read(prev)
	measure := func(f func()) {
		// retained output is read to keep the workload observable
		for i := 0; i < r.Iterations; i++ {
			f()
		}
		runtime.KeepAlive(dst)
	}
	ns := func(f func()) float64 {
		begin := time.Now()
		measure(f)
		return float64(time.Since(begin)) / float64(r.Iterations)
	}
	r.PortableRGBNS = ns(func() { lossless.Pack24Portable(dst, row, true) })
	r.NativeRGBNS = ns(func() { lossless.PackRGB24(dst, row) })
	r.PortableGradientNS = ns(func() { lossless.GradientRowPortable(dst, row, prev, 1) })
	r.NativeGradientNS = ns(func() { lossless.GradientRGBRow(dst, row, prev) })
	r.Status = "PASS exact CPU row kernels (synthetic; not end-to-end)"
	return r, nil
}
