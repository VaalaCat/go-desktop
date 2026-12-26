//go:build amd64 && !purego

package lossless

import (
	"github.com/VaalaCat/go-desktop/frame"
	"golang.org/x/sys/cpu"
	"image"
	"os"
	"testing"
)

// A GOAMD64=v1 executable under GODEBUG=cpu.all=off must take the optional-instruction fallback.
func TestOptionalCPUDispatchDisabled(t *testing.T) {
	if os.Getenv("GO_DESKTOP_TEST_CPU_FALLBACK") != "1" {
		t.Skip("requires forced optional CPU feature disable")
	}
	if cpu.X86.HasSSSE3 || cpu.X86.HasAVX2 || cpu.X86.HasBMI2 {
		t.Fatal("optional CPU flags still enabled")
	}
	b, _ := frame.New(65, 9, 0)
	if _, used := opaqueFlatNative(b, image.Rect(1, 1, 64, 8)); used {
		t.Fatal("AVX2 path selected")
	}
	if _, used := encodeANSLanesNative(make([]byte, 1027), make([]byte, 2054), new([256]ansEncoderSymbol), new([4]uint32)); used {
		t.Fatal("BMI2 path selected")
	}
}
