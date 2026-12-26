package session

import (
	"bytes"
	"image"
	"runtime"
	"testing"

	"github.com/VaalaCat/go-desktop/frame"
)

func TestParallelEncoderOrderedWorkspaceOwnership(t *testing.T) {
	if runtime.GOMAXPROCS(0) < 2 {
		t.Skip("requires more than one worker")
	}
	old := frameCodecFixture(t, 1024, 768, 923)
	current := old.Clone()
	var damage []image.Rectangle
	for y := 0; y < 512; y += 256 {
		for x := 0; x < 1024; x += 256 {
			r := image.Rect(x, y, x+256, y+256)
			damage = append(damage, r)
			for row := r.Min.Y; row < r.Max.Y; row++ {
				b := current.Row(row, r.Min.X, r.Dx())
				for i := 0; i < len(b); i += 4 {
					if x == 0 {
						b[i], b[i+1], b[i+2] = 41, 41, 41
					} else if x == 256 {
						b[i], b[i+1], b[i+2] = byte(row), byte(i), byte(row/4)
					} else if x == 512 {
						b[i], b[i+1], b[i+2] = byte((i+row)&3)*63, byte(row&1)*255, 33
					} else {
						b[i] ^= 1
					}
				}
			}
		}
	}
	f := frame.PixelFrame{Buffer: current, Sequence: 2, DamageBase: 1, Damage: damage}
	serial := FrameEncoder{EnableGradient: true, EnablePalette: true, EnableFill: true, Workers: 1}
	parallel := serial
	parallel.Workers = 3
	want, err := serial.Encode(f, 1)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		got, err := parallel.Encode(f, 1)
		if err != nil || !bytes.Equal(want, got) {
			t.Fatalf("parallel packet changed order or workspace content: %v", err)
		}
	}
	d := FrameDecoder{EnableGradient: true, EnablePalette: true, EnableFill: true}
	applyFrameFixture(t, &d, encodeFrameFixture(t, serial, frame.PixelFrame{Buffer: old, Sequence: 1}, 0), old, 1)
	applyFrameFixture(t, &d, want, current, 2)
	// Packet limit rejection must unwind all in-flight workspace loans.
	parallel.MaxPayload = 80
	if _, err := parallel.Encode(f, 1); err == nil {
		t.Fatal("expected bounded packet failure")
	}
	parallel.MaxPayload = 0
	got, err := parallel.Encode(f, 1)
	if err != nil || !bytes.Equal(want, got) {
		t.Fatalf("workspace release after error failed: %v", err)
	}
}
