//go:build linux && !android

// Diagnostic example: one portal session over caller-owned trusted Session or RFB stdio.
// It opens no listener and cannot request persistent portal permission.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/VaalaCat/go-desktop/backend/wayland/portal"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/desktop/engine"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
	"github.com/VaalaCat/go-desktop/protocol/session"
	"github.com/VaalaCat/go-desktop/transport/stdio"
)

func run() error {
	trusted := flag.Bool("allow-trusted-stdio", false, "Allow unauthenticated protocol traffic only on this caller-owned protected byte stream")
	_ = flag.Bool("experimental-one-session", false, "Deprecated; no longer required")
	proto := flag.String("protocol", "rfb", "session (native) or rfb (VNC compatibility, default)")
	virtual := flag.Bool("virtual", false, "Request a compositor-created virtual source if advertised")
	cursor := flag.Bool("independent-cursor", false, "Require PipeWire cursor shape/position metadata; refuse embedded fallback")
	clip := flag.Bool("allow-clipboard", false, "Ask the user to share text and PNG clipboard")
	input := flag.Bool("allow-input", false, "Ask user to share pointer and keyboard as well as screen")
	flag.Parse()
	if *proto != "session" && *proto != "rfb" {
		return fmt.Errorf("unsupported protocol %q", *proto)
	}
	if !*trusted {
		return fmt.Errorf("explicit --allow-trusted-stdio is required; this diagnostic owns no authentication")
	}
	st, e := os.Stdout.Stat()
	if e != nil {
		return e
	}
	if st.Mode()&os.ModeCharDevice != 0 {
		return fmt.Errorf("stdout must be a protocol pipe, not terminal")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	p := portal.NewProvider(portal.Options{AllowInput: *input, AllowClipboard: *clip, RequireIndependentCursor: *cursor})
	d, e := engine.Open(ctx, p, desktop.Spec{Virtual: *virtual})
	if e != nil {
		return e
	}
	defer d.Close()
	v := d.Attach(*input || *clip)
	defer v.Close()
	conn, e := stdio.New(os.Stdin, os.Stdout)
	if e != nil {
		return e
	}
	if *proto == "session" {
		return session.NewServer(v, session.ServerConfig{TrustedStream: true, AllowInput: *input, AllowClipboard: *clip}).ServeConn(ctx, conn)
	}
	return rfb.NewServer(v, rfb.ServerConfig{Name: "go-desktop Wayland portal", AllowNone: true, AllowClipboard: *clip, ReadOnly: !*input, MaxViewers: 1}).ServeConn(ctx, conn)
}
func main() {
	if e := run(); e != nil {
		log.Fatal(e)
	}
}
