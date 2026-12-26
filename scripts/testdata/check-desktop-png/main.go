// Command check-desktop-png verifies the image from the Session stdio smoke test.
package main

import (
	"fmt"
	"image"
	"image/png"
	"os"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: check-desktop-png FILE")
		os.Exit(2)
	}
	if err := checkPNG(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, "check-desktop-png:", err)
		os.Exit(1)
	}
	fmt.Println("PASS 1280x720 #284060")
}

func checkPNG(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	frame, err := png.Decode(file)
	if err != nil {
		return err
	}
	if size := frame.Bounds().Size(); size != image.Pt(1280, 720) {
		return fmt.Errorf("frame is %dx%d, want 1280x720", size.X, size.Y)
	}
	// Sample away from the default pointer location. Check all bits and opacity.
	r, g, b, a := frame.At(32, 32).RGBA()
	if r != 0x2828 || g != 0x4040 || b != 0x6060 || a != 0xffff {
		return fmt.Errorf("pixel (32,32) is RGBA16 (%04x,%04x,%04x,%04x), want (2828,4040,6060,ffff)", r, g, b, a)
	}
	return nil
}
