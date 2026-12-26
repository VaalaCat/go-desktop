//go:build !darwin

package main

import "fmt"

func runCaptureSurface(_ string, _ bool, r *nativeCaptureResult) error {
	r.Result = "not verified"
	return fmt.Errorf("native capture diagnostic currently only has a macOS candidate")
}
