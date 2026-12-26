// Command go-desktop-native-video demonstrates the optional native-only RFB
// SurfaceSource→hardware encoder path over caller-owned stdin/stdout pipes.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
)

func main() {
	display := flag.String("display", "", "explicit selected display ID")
	serve := flag.Bool("serve-stdio", false, "serve read-only native video over trusted stdin/stdout pipes; no network listener")
	flag.Parse()
	if !*serve || *display == "" {
		fmt.Fprintln(os.Stderr, "usage: go-desktop-native-video --serve-stdio --display ID")
		os.Exit(2)
	}
	if e := serveNative(context.Background(), *display); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
