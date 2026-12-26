//go:build !darwin

package main

import (
	"context"
	"fmt"
)

func serveNative(context.Context, string) error {
	return fmt.Errorf("native-only RFB hardware capture serve currently implemented on macOS VideoToolbox")
}
