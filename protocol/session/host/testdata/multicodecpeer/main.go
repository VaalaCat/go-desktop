// Real direct Session stdio endpoint with prerecorded AV1 access units,
// separate config packet and native lease fixture. No hardware claim.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/VaalaCat/go-desktop/protocol/session"
	"github.com/VaalaCat/go-desktop/protocol/session/host/testdata/multicodecfixture"
	"github.com/VaalaCat/go-desktop/transport/stdio"
)

func main() {
	if len(os.Args) != 2 && len(os.Args) != 3 {
		panic("expected AV1 fixture")
	}
	data, e := os.ReadFile(os.Args[1])
	if e != nil {
		panic(e)
	}
	if len(os.Args) == 3 {
		region := os.Args[2] == "region"
		if !region && os.Args[2] != "hybrid" {
			panic("invalid visual mode")
		}
		src := multicodecfixture.NewHybridSource(region)
		conn, e := stdio.New(os.Stdin, os.Stdout)
		if e != nil {
			panic(e)
		}
		cfg := multicodecfixture.HybridConfig(data, region, func() { fmt.Fprintln(os.Stderr, "encoded packet") })
		if e = session.NewServer(src, cfg).ServeConn(context.Background(), conn); e != nil {
			fmt.Fprintln(os.Stderr, e)
		}
		return
	}
	src, e := multicodecfixture.NewSource()
	if e != nil {
		panic(e)
	}
	defer src.Surface.Close()
	conn, e := stdio.New(os.Stdin, os.Stdout)
	if e != nil {
		panic(e)
	}
	cfg := multicodecfixture.Config(data, func() { fmt.Fprintln(os.Stderr, "encoded packet") })
	if e = session.NewServer(src, cfg).ServeConn(context.Background(), conn); e != nil {
		fmt.Fprintln(os.Stderr, e)
	}
}
