package main

import "testing"

func TestCPUKernelsLocalDiagnostic(t *testing.T) {
	r, err := runCPUKernels()
	if err != nil || r.Error != "" || r.RowWidth != 1920 || r.Iterations != 2000 || r.NativeRGBNS <= 0 || r.NativeGradientNS <= 0 {
		t.Fatalf("CPU diagnostic %+v %v", r, err)
	}
}
