//go:build !darwin

package nativerfbcheck

import "fmt"

func Run(_ string, r *Report) error {
	r.Result = "not verified"
	return fmt.Errorf("actual native RFB capture/encoder/decoder test currently requires macOS VideoToolbox")
}
